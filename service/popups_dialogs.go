package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"connectrpc.com/connect"

	"vantaloom.dev/plugins/browser/cdp"
	browserv1 "vantaloom.dev/proto/gen/vantaloom/plugins/browser/v1"
)

// deriveTrustedOrigin extracts a canonical network origin (`scheme://host[:port]`) strictly from a
// trusted page/frame URL, rejecting empty, malformed, or non-network (`about:`, `data:`, `chrome:`, `file:`, `blob:`) URLs.
func deriveTrustedOrigin(rawURL string) (string, error) {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return "", errors.New("empty page URL")
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return "", fmt.Errorf("invalid page URL %q: %w", trimmed, err)
	}
	scheme := strings.ToLower(u.Scheme)
	if (scheme != "http" && scheme != "https") || u.Host == "" || u.Hostname() == "" {
		return "", fmt.Errorf("non-network or invalid origin for URL %q", trimmed)
	}
	return scheme + "://" + strings.ToLower(u.Host), nil
}

func (h *Handler) currentTrustedOrigin(ctx context.Context, br *cdp.Browser, ps *pageSession) (string, error) {
	ps.mu.Lock()
	sid := ps.sessionID
	trustedURL := ps.url
	ps.mu.Unlock()

	if br != nil && sid != "" {
		var treeRes struct {
			FrameTree struct {
				Frame struct {
					URL string `json:"url"`
				} `json:"frame"`
			} `json:"frameTree"`
		}
		if err := br.Call(ctx, sid, "Page.getFrameTree", nil, &treeRes); err == nil {
			if frameURL := strings.TrimSpace(treeRes.FrameTree.Frame.URL); frameURL != "" {
				trustedURL = frameURL
			}
		}
	}
	return deriveTrustedOrigin(trustedURL)
}

func siteOriginLabel(rawURL string, ps *pageSession) string {
	if rawURL == "" && ps != nil {
		ps.mu.Lock()
		rawURL = ps.url
		ps.mu.Unlock()
	}
	if u, err := url.Parse(strings.TrimSpace(rawURL)); err == nil && u.Host != "" {
		return strings.ToLower(u.Host)
	}
	return "网页"
}

func describePopupForAgent(it *browserv1.BrowserPopupItem) string {
	switch it.Kind {
	case browserv1.BrowserPopupKind_BROWSER_POPUP_KIND_DIALOG:
		return fmt.Sprintf("JavaScript %s dialog open: %q — answer it with vantaloom_browser_dialog", it.DialogType, clipRunes(it.Message, 200))
	case browserv1.BrowserPopupKind_BROWSER_POPUP_KIND_FILE_CHOOSER:
		return "a file chooser is open: only the user can pick files from their computer — ask them if you need it"
	case browserv1.BrowserPopupKind_BROWSER_POPUP_KIND_PERMISSION:
		return fmt.Sprintf("the page asks for %s permission: the user answers that", it.Permission)
	case browserv1.BrowserPopupKind_BROWSER_POPUP_KIND_SELECT:
		return "a dropdown menu is open for the user"
	case browserv1.BrowserPopupKind_BROWSER_POPUP_KIND_DATE_TIME:
		return fmt.Sprintf("a %s picker is open for the user", it.InputType)
	case browserv1.BrowserPopupKind_BROWSER_POPUP_KIND_COLOR:
		return "a color picker is open for the user"
	}
	return "something is waiting for the user"
}

func mapPermissionName(p string) string {
	switch p {
	case "notifications":
		return "notifications"
	case "geolocation":
		return "geolocation"
	case "camera":
		return "videoCapture"
	case "microphone":
		return "audioCapture"
	case "clipboard":
		return "clipboardReadWrite"
	default:
		return ""
	}
}

func (h *Handler) AnswerBrowserPopup(
	ctx context.Context,
	req *connect.Request[browserv1.AnswerBrowserPopupRequest],
) (*connect.Response[browserv1.AnswerBrowserPopupResponse], error) {
	ps, err := h.getPage(req.Msg.GetPageId())
	if err != nil {
		return nil, err
	}
	m := req.Msg
	popupID := strings.TrimSpace(m.GetPopupId())
	if popupID == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("popup_id is required"))
	}

	ps.mu.Lock()
	idx := slices.IndexFunc(ps.popups, func(p *pendingPopupState) bool { return p.item.Id == popupID })
	if idx < 0 {
		ps.mu.Unlock()
		return nil, connect.NewError(connect.CodeNotFound, fmt.Errorf("popup not found: %s", popupID))
	}
	target := *ps.popups[idx]
	target.item = clonePopupItem(target.item)
	sid := ps.sessionID
	bctxID := ps.browserContextID
	ps.mu.Unlock()

	h.mu.RLock()
	br := h.browser
	h.mu.RUnlock()

	switch target.item.Kind {
	case browserv1.BrowserPopupKind_BROWSER_POPUP_KIND_DIALOG:
		if br == nil || sid == "" {
			return nil, connect.NewError(connect.CodeFailedPrecondition, errors.New("page has no active browser session"))
		}
		params := map[string]any{"accept": m.GetAccept()}
		if target.item.DialogType == "prompt" {
			params["promptText"] = m.GetValue()
		}
		if err := br.Call(ctx, sid, "Page.handleJavaScriptDialog", params, nil); err != nil {
			return nil, toConnectError(err)
		}

	case browserv1.BrowserPopupKind_BROWSER_POPUP_KIND_SELECT:
		if br == nil || sid == "" {
			return nil, connect.NewError(connect.CodeFailedPrecondition, errors.New("page has no active browser session"))
		}
		indicesJSON, _ := json.Marshal(m.GetIndices())
		expr := fmt.Sprintf(
			"window.__vtlApplySelect(%s, %v, %d, %s)",
			jsQuote(target.selectToken),
			m.GetAccept(),
			m.GetIndex(),
			string(indicesJSON),
		)
		if err := h.evalIsolatedJSON(ctx, br, ps, expr, nil); err != nil {
			return nil, toConnectError(err)
		}

	case browserv1.BrowserPopupKind_BROWSER_POPUP_KIND_DATE_TIME,
		browserv1.BrowserPopupKind_BROWSER_POPUP_KIND_COLOR:
		if br == nil || sid == "" {
			return nil, connect.NewError(connect.CodeFailedPrecondition, errors.New("page has no active browser session"))
		}
		expr := fmt.Sprintf(
			"window.__vtlApplyInputPicker(%s, %v, %s)",
			jsQuote(target.selectToken),
			m.GetAccept(),
			jsQuote(m.GetValue()),
		)
		if err := h.evalIsolatedJSON(ctx, br, ps, expr, nil); err != nil {
			return nil, toConnectError(err)
		}

	case browserv1.BrowserPopupKind_BROWSER_POPUP_KIND_PERMISSION:
		if br == nil || sid == "" {
			return nil, connect.NewError(connect.CodeFailedPrecondition, errors.New("page has no active browser session"))
		}
		cdpPerm := mapPermissionName(target.item.Permission)
		if cdpPerm == "" {
			return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("unsupported permission: %s", target.item.Permission))
		}
		trustedOrigin, oErr := h.currentTrustedOrigin(ctx, br, ps)
		if oErr != nil {
			return nil, connect.NewError(connect.CodeInvalidArgument, oErr)
		}
		if target.trustedOrigin != "" && trustedOrigin != target.trustedOrigin {
			return nil, connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf("page origin changed from %s to %s", target.trustedOrigin, trustedOrigin))
		}
		setting := "denied"
		if m.GetAccept() {
			setting = "granted"
		}
		permParams := map[string]any{
			"permission": map[string]any{"name": cdpPerm},
			"setting":    setting,
			"origin":     trustedOrigin,
		}
		if bctxID != "" {
			permParams["browserContextId"] = bctxID
		}
		if err := br.Call(ctx, "", "Browser.setPermission", permParams, nil); err != nil {
			return nil, toConnectError(err)
		}
		expr := fmt.Sprintf("window.__vtlResolvePerm(%s, %v)", jsQuote(target.permToken), m.GetAccept())
		if err := h.evalIsolatedJSON(ctx, br, ps, expr, nil); err != nil {
			return nil, toConnectError(err)
		}

	case browserv1.BrowserPopupKind_BROWSER_POPUP_KIND_FILE_CHOOSER:
		if br == nil || sid == "" {
			return nil, connect.NewError(connect.CodeFailedPrecondition, errors.New("page has no active browser session"))
		}
		if m.GetAccept() && len(m.GetFiles()) > 0 {
			if target.backendNodeID == 0 {
				return nil, connect.NewError(connect.CodeFailedPrecondition, errors.New("file chooser has no backend node"))
			}
			uploadDir, paths, wErr := h.writeUploadedFiles(m.GetFiles())
			if wErr != nil {
				return nil, toConnectError(wErr)
			}
			if err := br.Call(ctx, sid, "DOM.setFileInputFiles", map[string]any{
				"files":         paths,
				"backendNodeId": target.backendNodeID,
			}, nil); err != nil {
				_ = os.RemoveAll(uploadDir)
				return nil, toConnectError(err)
			}
			ps.trackTempUploadDir(uploadDir)
		}

	default:
		return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("unsupported popup kind: %v", target.item.Kind))
	}

	ps.mu.Lock()
	rmIdx := slices.IndexFunc(ps.popups, func(p *pendingPopupState) bool { return p.item.Id == popupID })
	if rmIdx >= 0 {
		ps.popups = slices.Delete(ps.popups, rmIdx, rmIdx+1)
		ps.revision++
	}
	info := ps.cloneProtoLocked()
	ps.mu.Unlock()

	h.broadcast(&browserv1.StreamBrowserEventsResponse{
		Kind: browserv1.BrowserEventKind_BROWSER_EVENT_KIND_PAGE_UPDATED,
		Page: info,
	})

	if br != nil {
		go func() {
			sCtx, cancel := context.WithTimeout(h.rootCtx, 2*time.Second)
			defer cancel()
			time.Sleep(40 * time.Millisecond)
			h.captureCrispKeyframe(sCtx, br, ps)
		}()
	}

	return connect.NewResponse(&browserv1.AnswerBrowserPopupResponse{Page: info}), nil
}

func (h *Handler) onFileChooserOpened(br *cdp.Browser, ps *pageSession, multiple bool, backendNodeID int64) {
	accept := ""
	if backendNodeID != 0 {
		ctx, cancel := context.WithTimeout(h.rootCtx, 2*time.Second)
		ps.mu.Lock()
		sid := ps.sessionID
		ps.mu.Unlock()
		var descRes struct {
			Node struct {
				Attributes []string `json:"attributes"`
			} `json:"node"`
		}
		if sid != "" && br.Call(ctx, sid, "DOM.describeNode", map[string]any{"backendNodeId": backendNodeID}, &descRes) == nil {
			for i := 0; i+1 < len(descRes.Node.Attributes); i += 2 {
				if strings.EqualFold(descRes.Node.Attributes[i], "accept") {
					accept = descRes.Node.Attributes[i+1]
					break
				}
			}
		}
		cancel()
	}

	origin := siteOriginLabel("", ps)
	ps.mu.Lock()
	ps.popupSeq++
	popID := fmt.Sprintf("pop-%d", ps.popupSeq)
	item := &browserv1.BrowserPopupItem{
		Id:       popID,
		Kind:     browserv1.BrowserPopupKind_BROWSER_POPUP_KIND_FILE_CHOOSER,
		Origin:   origin,
		Multiple: multiple,
		Accept:   accept,
	}
	ps.popups = append(ps.popups, &pendingPopupState{
		item:          item,
		backendNodeID: backendNodeID,
	})
	ps.revision++
	info := ps.cloneProtoLocked()
	ps.mu.Unlock()

	h.broadcast(&browserv1.StreamBrowserEventsResponse{
		Kind: browserv1.BrowserEventKind_BROWSER_EVENT_KIND_PAGE_UPDATED,
		Page: info,
	})
}

func (h *Handler) writeUploadedFiles(files []*browserv1.BrowserUploadFile) (string, []string, error) {
	seq := h.uploadSeq.Add(1)
	dir := filepath.Join(h.dataDir, "browser", "uploads", fmt.Sprintf("up-%d-%d", time.Now().UnixNano(), seq))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", nil, err
	}
	paths := make([]string, 0, len(files))
	for i, f := range files {
		base := filepath.Base(strings.TrimSpace(f.GetName()))
		if base == "" || base == "." || base == ".." {
			base = fmt.Sprintf("upload-%d.bin", i+1)
		}
		dst := filepath.Join(dir, base)
		if err := os.WriteFile(dst, f.GetData(), 0o600); err != nil {
			_ = os.RemoveAll(dir)
			return "", nil, err
		}
		paths = append(paths, dst)
	}
	return dir, paths, nil
}

func (h *Handler) onDownloadBegin(sessionID string, guid string, fileName string) {
	h.mu.Lock()
	ps := h.bySessionID[sessionID]
	pageID := ""
	convID := ""
	if ps != nil {
		ps.mu.Lock()
		pageID = ps.id
		convID = ps.conversationID
		ps.mu.Unlock()
	}
	if fileName == "" {
		fileName = "download"
	}
	dlDir := defaultDownloadDir(h.dataDir)
	if st, _ := h.stores.settings.Get(); strings.TrimSpace(st.DownloadDir) != "" {
		dlDir = strings.TrimSpace(st.DownloadDir)
	}
	info := &browserv1.BrowserDownloadInfo{
		Id:             guid,
		PageId:         pageID,
		ConversationId: convID,
		NodeId:         "local",
		FileName:       fileName,
		Status:         browserv1.BrowserDownloadStatus_BROWSER_DOWNLOAD_STATUS_PROGRESS,
		Path:           filepath.Join(dlDir, fileName),
	}
	if _, exists := h.downloads[guid]; !exists {
		h.downloadOrder = append([]string{guid}, h.downloadOrder...)
	}
	h.downloads[guid] = &downloadEntry{info: info}
	cp := info.CloneVT()
	h.mu.Unlock()

	h.broadcast(&browserv1.StreamBrowserEventsResponse{
		Kind:     browserv1.BrowserEventKind_BROWSER_EVENT_KIND_DOWNLOAD_UPDATED,
		Download: cp,
	})
}

func (h *Handler) onDownloadProgress(guid string, received, total uint64, state string, filePath string) {
	h.mu.Lock()
	dl, ok := h.downloads[guid]
	if !ok {
		h.mu.Unlock()
		return
	}
	dl.info.ReceivedBytes = received
	if total > 0 {
		dl.info.TotalBytes = total
	}
	if filePath != "" {
		dl.info.Path = filePath
	}
	switch state {
	case "completed":
		dl.info.Status = browserv1.BrowserDownloadStatus_BROWSER_DOWNLOAD_STATUS_DONE
		if dl.info.TotalBytes == 0 {
			dl.info.TotalBytes = received
		}
	case "canceled":
		dl.info.Status = browserv1.BrowserDownloadStatus_BROWSER_DOWNLOAD_STATUS_CANCELED
	default:
		dl.info.Status = browserv1.BrowserDownloadStatus_BROWSER_DOWNLOAD_STATUS_PROGRESS
	}
	cp := dl.info.CloneVT()
	h.mu.Unlock()

	h.broadcast(&browserv1.StreamBrowserEventsResponse{
		Kind:     browserv1.BrowserEventKind_BROWSER_EVENT_KIND_DOWNLOAD_UPDATED,
		Download: cp,
	})
}

func (h *Handler) CancelBrowserDownload(
	ctx context.Context,
	req *connect.Request[browserv1.CancelBrowserDownloadRequest],
) (*connect.Response[browserv1.CancelBrowserDownloadResponse], error) {
	dlID := strings.TrimSpace(req.Msg.GetDownloadId())
	if dlID == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("download_id is required"))
	}

	h.mu.RLock()
	dl := h.downloads[dlID]
	var convID string
	var inProgress bool
	if dl != nil {
		convID = dl.info.ConversationId
		inProgress = dl.info.Status == browserv1.BrowserDownloadStatus_BROWSER_DOWNLOAD_STATUS_PROGRESS
	}
	br := h.browser
	h.mu.RUnlock()
	owner := h.browsingOwner(ctx, convID)
	h.mu.RLock()
	bctxID := h.isolatedCtxByCv[owner]
	h.mu.RUnlock()

	if dl == nil {
		return nil, connect.NewError(connect.CodeNotFound, fmt.Errorf("download not found: %s", dlID))
	}

	if br != nil && inProgress {
		params := map[string]any{"guid": dlID}
		if bctxID != "" {
			params["browserContextId"] = bctxID
		}
		if err := br.Call(ctx, "", "Browser.cancelDownload", params, nil); err != nil {
			return nil, toConnectError(err)
		}
	}

	h.mu.Lock()
	var out *browserv1.BrowserDownloadInfo
	if cur := h.downloads[dlID]; cur != nil {
		if cur.info.Status == browserv1.BrowserDownloadStatus_BROWSER_DOWNLOAD_STATUS_PROGRESS {
			cur.info.Status = browserv1.BrowserDownloadStatus_BROWSER_DOWNLOAD_STATUS_CANCELED
		}
		out = cur.info.CloneVT()
	}
	h.mu.Unlock()

	if out != nil {
		h.broadcast(&browserv1.StreamBrowserEventsResponse{
			Kind:     browserv1.BrowserEventKind_BROWSER_EVENT_KIND_DOWNLOAD_UPDATED,
			Download: out,
		})
	}
	return connect.NewResponse(&browserv1.CancelBrowserDownloadResponse{Download: out}), nil
}

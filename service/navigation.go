package service

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"connectrpc.com/connect"

	"vantaloom.dev/plugins/browser/cdp"
	browserv1 "vantaloom.dev/proto/gen/vantaloom/plugins/browser/v1"
)

var forbiddenDebugPrefixes = []string{
	"chrome://crash",
	"chrome://inducebrowsercrashforrealz",
	"chrome://kill",
	"chrome://hang",
	"chrome://shorthang",
	"chrome://gpucrash",
	"chrome://memory-exhaust",
	"about:crash",
	"about:inducebrowsercrashforrealz",
}

func validateNavigationURL(rawURL string) (string, error) {
	u := strings.TrimSpace(rawURL)
	if u == "" {
		return "", connect.NewError(connect.CodeInvalidArgument, errors.New("url is required"))
	}
	lower := strings.ToLower(u)
	for _, prefix := range forbiddenDebugPrefixes {
		if lower == prefix ||
			strings.HasPrefix(lower, prefix+"/") ||
			strings.HasPrefix(lower, prefix+"?") ||
			strings.HasPrefix(lower, prefix+"#") {
			return "", connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("forbidden browser debug URL: %s", u))
		}
	}
	return u, nil
}

func (h *Handler) ensurePageTargetAndNavigate(ctx context.Context, ps *pageSession, targetURL string) error {
	cleanURL, err := validateNavigationURL(targetURL)
	if err != nil {
		return err
	}

	br, err := h.ensureBrowserRunning(ctx)
	if err != nil {
		return err
	}

	ps.mu.Lock()
	hasSession := ps.sessionID != "" && !ps.crashed
	prof := ps.profile
	convID := ps.conversationID
	ps.mu.Unlock()

	if !hasSession {
		bctxID := ""
		if prof == browserv1.BrowserProfileMode_BROWSER_PROFILE_MODE_ISOLATED {
			// A sub-agent browses with its caller's data (browsing_owner.go).
			bctxID, err = h.ensureIsolatedContext(ctx, br, h.browsingOwner(ctx, convID))
			if err != nil {
				return err
			}
		}
		createParams := map[string]any{
			"url":       "about:blank",
			"newWindow": true,
		}
		if bctxID != "" {
			createParams["browserContextId"] = bctxID
		}
		var targetRes struct {
			TargetID string `json:"targetId"`
		}
		h.createTargetMu.Lock()
		createErr := br.Call(ctx, "", "Target.createTarget", createParams, &targetRes)
		if createErr == nil && targetRes.TargetID != "" {
			h.mu.Lock()
			h.byTargetID[targetRes.TargetID] = ps
			h.mu.Unlock()
		}
		h.createTargetMu.Unlock()
		if createErr != nil {
			return createErr
		}
		ps.mu.Lock()
		ps.browserContextID = bctxID
		ps.startedBlank = true
		ps.mu.Unlock()

		if err := h.attachAndSetupTarget(ctx, br, ps, targetRes.TargetID, cleanURL); err != nil {
			h.mu.Lock()
			delete(h.byTargetID, targetRes.TargetID)
			h.mu.Unlock()
			cCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			_ = br.Call(cCtx, "", "Target.closeTarget", map[string]any{"targetId": targetRes.TargetID}, nil)
			cancel()
			return err
		}
		return nil
	}

	return h.navigateTargetURL(ctx, br, ps, cleanURL)
}

func (h *Handler) NavigateBrowserPage(
	ctx context.Context,
	req *connect.Request[browserv1.NavigateBrowserPageRequest],
) (*connect.Response[browserv1.NavigateBrowserPageResponse], error) {
	ps, err := h.getPage(req.Msg.GetPageId())
	if err != nil {
		return nil, err
	}

	switch req.Msg.GetOp() {
	case browserv1.BrowserNavigateOp_BROWSER_NAVIGATE_OP_URL:
		u, vErr := validateNavigationURL(req.Msg.GetUrl())
		if vErr != nil {
			return nil, toConnectError(vErr)
		}
		if err := h.ensurePageTargetAndNavigate(ctx, ps, u); err != nil {
			return nil, toConnectError(err)
		}

	case browserv1.BrowserNavigateOp_BROWSER_NAVIGATE_OP_RELOAD:
		ps.mu.Lock()
		curURL := ps.url
		crashed := ps.crashed || ps.sessionID == ""
		sid := ps.sessionID
		ps.mu.Unlock()
		if curURL == "" && sid == "" {
			break
		}
		if crashed {
			if err := h.ensurePageTargetAndNavigate(ctx, ps, curURL); err != nil {
				return nil, toConnectError(err)
			}
		} else {
			br, bErr := h.ensureBrowserRunning(ctx)
			if bErr != nil {
				return nil, toConnectError(bErr)
			}
			ps.mu.Lock()
			ps.loading = true
			ps.progress = 0.15
			ps.popups = nil
			ps.revision++
			info := ps.cloneProtoLocked()
			ps.mu.Unlock()
			h.startLoadingProgressTicker(ps)
			h.broadcast(&browserv1.StreamBrowserEventsResponse{
				Kind: browserv1.BrowserEventKind_BROWSER_EVENT_KIND_PAGE_UPDATED,
				Page: info,
			})
			if err := br.Call(ctx, sid, "Page.reload", map[string]any{}, nil); err != nil {
				h.finishPageLoading(br, ps)
				return nil, toConnectError(err)
			}
		}

	case browserv1.BrowserNavigateOp_BROWSER_NAVIGATE_OP_BACK, browserv1.BrowserNavigateOp_BROWSER_NAVIGATE_OP_FORWARD:
		br, bErr := h.ensureBrowserRunning(ctx)
		if bErr != nil {
			return nil, toConnectError(bErr)
		}
		ps.mu.Lock()
		sid := ps.sessionID
		startedBlank := ps.startedBlank
		ps.mu.Unlock()
		if sid == "" {
			return nil, connect.NewError(connect.CodeFailedPrecondition, errors.New("page has no active browser session"))
		}
		var hist struct {
			CurrentIndex int `json:"currentIndex"`
			Entries      []struct {
				ID  int    `json:"id"`
				URL string `json:"url"`
			} `json:"entries"`
		}
		if err := br.Call(ctx, sid, "Page.getNavigationHistory", nil, &hist); err != nil {
			return nil, toConnectError(err)
		}
		minIdx := 0
		if startedBlank && len(hist.Entries) > 0 && hist.Entries[0].URL == "about:blank" {
			minIdx = 1
		}
		targetIdx := hist.CurrentIndex - 1
		if req.Msg.GetOp() == browserv1.BrowserNavigateOp_BROWSER_NAVIGATE_OP_FORWARD {
			targetIdx = hist.CurrentIndex + 1
		}
		if targetIdx >= minIdx && targetIdx < len(hist.Entries) {
			if err := br.Call(ctx, sid, "Page.navigateToHistoryEntry", map[string]any{
				"entryId": hist.Entries[targetIdx].ID,
			}, nil); err != nil {
				return nil, toConnectError(err)
			}
			h.refreshNavState(ctx, br, ps)
		}

	case browserv1.BrowserNavigateOp_BROWSER_NAVIGATE_OP_STOP:
		h.stopLoadingProgressTicker(ps)
		ps.mu.Lock()
		sid := ps.sessionID
		ps.loading = false
		ps.progress = 1
		ps.revision++
		info := ps.cloneProtoLocked()
		ps.mu.Unlock()

		h.mu.RLock()
		br := h.browser
		h.mu.RUnlock()
		if br != nil && sid != "" {
			if err := br.Call(ctx, sid, "Page.stopLoading", nil, nil); err != nil {
				return nil, toConnectError(err)
			}
		}
		h.broadcast(&browserv1.StreamBrowserEventsResponse{
			Kind: browserv1.BrowserEventKind_BROWSER_EVENT_KIND_PAGE_UPDATED,
			Page: info,
		})

	default:
		return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("unsupported navigate op: %v", req.Msg.GetOp()))
	}

	ps.mu.Lock()
	info := ps.cloneProtoLocked()
	ps.mu.Unlock()
	return connect.NewResponse(&browserv1.NavigateBrowserPageResponse{Page: info}), nil
}

func (h *Handler) navigateTargetURL(ctx context.Context, br *cdp.Browser, ps *pageSession, targetURL string) error {
	cleanURL, err := validateNavigationURL(targetURL)
	if err != nil {
		return err
	}

	ps.mu.Lock()
	sid := ps.sessionID
	ps.url = cleanURL
	if cleanURL != "about:blank" {
		ps.startedBlank = false
	}
	ps.security = classifyURLSecurity(cleanURL)
	ps.loading = true
	ps.progress = 0.12
	ps.crashed = false
	ps.crashReason = browserv1.BrowserCrashKind_BROWSER_CRASH_KIND_UNSPECIFIED
	ps.popups = nil
	ps.isolatedCtxID = 0
	if ps.loadCapTimer != nil {
		ps.loadCapTimer.Stop()
	}
	ps.loadCapTimer = time.AfterFunc(15*time.Second, func() {
		h.finishPageLoading(br, ps)
	})
	ps.revision++
	info := ps.cloneProtoLocked()
	ps.mu.Unlock()

	h.startLoadingProgressTicker(ps)
	h.broadcast(&browserv1.StreamBrowserEventsResponse{
		Kind: browserv1.BrowserEventKind_BROWSER_EVENT_KIND_PAGE_UPDATED,
		Page: info,
	})

	h.syncScreencast(ctx, br, ps)
	if err := br.Call(ctx, sid, "Page.navigate", map[string]any{"url": cleanURL}, nil); err != nil {
		h.finishPageLoading(br, ps)
		return err
	}
	h.refreshNavState(ctx, br, ps)
	return nil
}

func (h *Handler) finishPageLoading(br *cdp.Browser, ps *pageSession) {
	h.stopLoadingProgressTicker(ps)
	ps.mu.Lock()
	if ps.loadCapTimer != nil {
		ps.loadCapTimer.Stop()
		ps.loadCapTimer = nil
	}
	wasLoading := ps.loading
	ps.loading = false
	ps.progress = 1
	var info *browserv1.BrowserPageInfo
	if wasLoading {
		ps.revision++
		info = ps.cloneProtoLocked()
	}
	prof := ps.profile
	convID := ps.conversationID
	bctxID := ps.browserContextID
	ps.mu.Unlock()

	if info != nil {
		h.broadcast(&browserv1.StreamBrowserEventsResponse{
			Kind: browserv1.BrowserEventKind_BROWSER_EVENT_KIND_PAGE_UPDATED,
			Page: info,
		})
	}
	if br != nil {
		go func() {
			ctx, cancel := context.WithTimeout(h.rootCtx, 3*time.Second)
			defer cancel()
			h.refreshNavState(ctx, br, ps)
			h.captureCrispKeyframe(ctx, br, ps)
			if prof == browserv1.BrowserProfileMode_BROWSER_PROFILE_MODE_ISOLATED && bctxID != "" && strings.TrimSpace(convID) != "" {
				_ = h.persistIsolatedCookies(ctx, br, h.browsingOwner(ctx, convID), bctxID)
			}
		}()
	}
}

func (h *Handler) startLoadingProgressTicker(ps *pageSession) {
	ps.mu.Lock()
	if ps.progStopCh != nil {
		close(ps.progStopCh)
		ps.progStopCh = nil
	}
	stopCh := make(chan struct{})
	ps.progStopCh = stopCh
	ps.mu.Unlock()

	go func() {
		tk := time.NewTicker(120 * time.Millisecond)
		defer tk.Stop()
		for {
			select {
			case <-stopCh:
				return
			case <-h.rootCtx.Done():
				return
			case <-tk.C:
				ps.mu.Lock()
				if !ps.loading {
					ps.mu.Unlock()
					return
				}
				if ps.progress < 0.85 {
					ps.progress = math.Min(0.85, ps.progress+0.11)
					ps.revision++
					info := ps.cloneProtoLocked()
					ps.mu.Unlock()
					h.broadcast(&browserv1.StreamBrowserEventsResponse{
						Kind: browserv1.BrowserEventKind_BROWSER_EVENT_KIND_PAGE_UPDATED,
						Page: info,
					})
				} else {
					ps.mu.Unlock()
				}
			}
		}
	}()
}

func (h *Handler) stopLoadingProgressTicker(ps *pageSession) {
	ps.mu.Lock()
	if ps.progStopCh != nil {
		close(ps.progStopCh)
		ps.progStopCh = nil
	}
	ps.mu.Unlock()
}

func (h *Handler) refreshNavState(ctx context.Context, br *cdp.Browser, ps *pageSession) {
	ps.mu.Lock()
	sid := ps.sessionID
	startedBlank := ps.startedBlank
	ps.mu.Unlock()
	if sid == "" || br == nil {
		return
	}

	var hist struct {
		CurrentIndex int `json:"currentIndex"`
		Entries      []struct {
			ID    int    `json:"id"`
			URL   string `json:"url"`
			Title string `json:"title"`
		} `json:"entries"`
	}
	if err := br.Call(ctx, sid, "Page.getNavigationHistory", nil, &hist); err != nil {
		return
	}

	minIdx := 0
	if len(hist.Entries) > 0 && hist.Entries[0].URL == "about:blank" {
		minIdx = 1
	}

	var curURL, curTitle string
	if hist.CurrentIndex >= 0 && hist.CurrentIndex < len(hist.Entries) {
		curURL = hist.Entries[hist.CurrentIndex].URL
		curTitle = hist.Entries[hist.CurrentIndex].Title
	}
	if curURL == "about:blank" && startedBlank && hist.CurrentIndex == 0 {
		curURL = ""
		curTitle = ""
	}

	ps.mu.Lock()
	changed := false
	if curURL != "" && ps.url != curURL {
		ps.url = curURL
		ps.security = classifyURLSecurity(curURL)
		changed = true
	}
	if curTitle != "" && ps.title != curTitle {
		ps.title = curTitle
		changed = true
	}
	canBack := hist.CurrentIndex > minIdx
	canFwd := hist.CurrentIndex >= 0 && hist.CurrentIndex < len(hist.Entries)-1
	if ps.canGoBack != canBack || ps.canGoForward != canFwd {
		ps.canGoBack = canBack
		ps.canGoForward = canFwd
		changed = true
	}
	var info *browserv1.BrowserPageInfo
	if changed {
		ps.revision++
		info = ps.cloneProtoLocked()
	}
	fav := ps.favicon
	ps.mu.Unlock()

	if info != nil {
		h.broadcast(&browserv1.StreamBrowserEventsResponse{
			Kind: browserv1.BrowserEventKind_BROWSER_EVENT_KIND_PAGE_UPDATED,
			Page: info,
		})
	}
	if curURL != "" && !strings.HasPrefix(curURL, "about:") && curTitle != "" {
		h.recordHistory(curURL, curTitle, fav)
	}
}

func (h *Handler) recordHistory(rawURL, title, favicon string) {
	nowMs := time.Now().UnixMilli()
	next, _, err := h.stores.history.Update(0, func(cur persistedHistoryFile) (persistedHistoryFile, error) {
		filtered := make([]persistedHistoryEntry, 0, len(cur.Entries)+1)
		filtered = append(filtered, persistedHistoryEntry{
			URL:             rawURL,
			Title:           title,
			Favicon:         favicon,
			VisitedAtUnixMs: nowMs,
		})
		for _, item := range cur.Entries {
			if item.URL != rawURL {
				filtered = append(filtered, item)
			}
			if len(filtered) >= 100 {
				break
			}
		}
		return persistedHistoryFile{Entries: filtered}, nil
	})
	if err == nil {
		h.broadcast(&browserv1.StreamBrowserEventsResponse{
			Kind:    browserv1.BrowserEventKind_BROWSER_EVENT_KIND_HISTORY_UPDATED,
			History: protoHistoryEntries(next.Entries),
		})
	}
}

func (h *Handler) ClearBrowserHistory(
	_ context.Context,
	_ *connect.Request[browserv1.ClearBrowserHistoryRequest],
) (*connect.Response[browserv1.ClearBrowserHistoryResponse], error) {
	_, _, err := h.stores.history.Update(0, func(_ persistedHistoryFile) (persistedHistoryFile, error) {
		return persistedHistoryFile{Entries: []persistedHistoryEntry{}}, nil
	})
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	h.broadcast(&browserv1.StreamBrowserEventsResponse{
		Kind:     browserv1.BrowserEventKind_BROWSER_EVENT_KIND_SNAPSHOT,
		Snapshot: h.buildSnapshotResponse(),
	})
	return connect.NewResponse(&browserv1.ClearBrowserHistoryResponse{Cleared: true}), nil
}

package service

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"vantaloom.dev/plugins/browser/cdp"
	browserv1 "vantaloom.dev/proto/gen/vantaloom/plugins/browser/v1"
)

func (h *Handler) handleCDPEvent(br *cdp.Browser, ev cdp.Event) {
	switch ev.Method {
	case "Target.targetCreated":
		var p struct {
			TargetInfo struct {
				TargetID         string `json:"targetId"`
				Type             string `json:"type"`
				URL              string `json:"url"`
				OpenerID         string `json:"openerId"`
				OpenerFrameID    string `json:"openerFrameId"`
				BrowserContextID string `json:"browserContextId"`
			} `json:"targetInfo"`
		}
		if json.Unmarshal(ev.Params, &p) == nil && p.TargetInfo.Type == "page" {
			go h.adoptPopupTarget(
				br,
				p.TargetInfo.TargetID,
				p.TargetInfo.OpenerID,
				p.TargetInfo.OpenerFrameID,
				p.TargetInfo.URL,
				p.TargetInfo.BrowserContextID,
			)
		}
		return

	case "Target.targetDestroyed":
		var p struct {
			TargetID string `json:"targetId"`
		}
		if json.Unmarshal(ev.Params, &p) == nil && p.TargetID != "" {
			h.onTargetDestroyed(p.TargetID)
		}
		return

	case "Target.targetInfoChanged":
		var p struct {
			TargetInfo struct {
				TargetID string `json:"targetId"`
				Type     string `json:"type"`
				URL      string `json:"url"`
				Title    string `json:"title"`
			} `json:"targetInfo"`
		}
		if json.Unmarshal(ev.Params, &p) == nil && p.TargetInfo.Type == "page" && p.TargetInfo.URL != "" && p.TargetInfo.URL != "about:blank" {
			h.mu.RLock()
			ps := h.byTargetID[p.TargetInfo.TargetID]
			h.mu.RUnlock()
			if ps != nil {
				ps.mu.Lock()
				changed := false
				if ps.url != p.TargetInfo.URL {
					ps.url = p.TargetInfo.URL
					ps.startedBlank = false
					ps.security = classifyURLSecurity(p.TargetInfo.URL)
					changed = true
				}
				if p.TargetInfo.Title != "" && ps.title == "" {
					ps.title = p.TargetInfo.Title
					changed = true
				}
				var info *browserv1.BrowserPageInfo
				if changed {
					ps.revision++
					info = ps.cloneProtoLocked()
				}
				ps.mu.Unlock()
				if info != nil {
					h.broadcast(&browserv1.StreamBrowserEventsResponse{
						Kind: browserv1.BrowserEventKind_BROWSER_EVENT_KIND_PAGE_UPDATED,
						Page: info,
					})
				}
			}
		}
		return

	case "Browser.downloadWillBegin":
		var p struct {
			FrameID           string `json:"frameId"`
			GUID              string `json:"guid"`
			URL               string `json:"url"`
			SuggestedFilename string `json:"suggestedFilename"`
		}
		if json.Unmarshal(ev.Params, &p) == nil && p.GUID != "" {
			h.onDownloadBegin(ev.SessionID, p.GUID, p.SuggestedFilename)
		}
		return

	case "Browser.downloadProgress":
		var p struct {
			GUID          string  `json:"guid"`
			TotalBytes    float64 `json:"totalBytes"`
			ReceivedBytes float64 `json:"receivedBytes"`
			State         string  `json:"state"`
			FilePath      string  `json:"filePath"`
		}
		if json.Unmarshal(ev.Params, &p) == nil && p.GUID != "" {
			h.onDownloadProgress(p.GUID, uint64(p.ReceivedBytes), uint64(p.TotalBytes), p.State, p.FilePath)
		}
		return
	}

	if ev.SessionID == "" {
		return
	}

	h.mu.RLock()
	ps := h.bySessionID[ev.SessionID]
	h.mu.RUnlock()
	if ps == nil {
		return
	}

	switch ev.Method {
	case "Page.screencastFrame":
		var p struct {
			Data      string `json:"data"`
			SessionID int64  `json:"sessionId"`
		}
		if json.Unmarshal(ev.Params, &p) == nil && p.Data != "" {
			br.SendNoWait(ev.SessionID, "Page.screencastFrameAck", map[string]any{"sessionId": p.SessionID})
			ps.enqueueScreencastFrame(p.Data)
		}

	case "Runtime.executionContextCreated":
		var p struct {
			Context struct {
				ID      int64  `json:"id"`
				Name    string `json:"name"`
				AuxData struct {
					FrameID string `json:"frameId"`
				} `json:"auxData"`
			} `json:"context"`
		}
		if json.Unmarshal(ev.Params, &p) == nil && p.Context.Name == cdp.IsolatedWorldName {
			frameID := p.Context.AuxData.FrameID
			ps.mu.Lock()
			if frameID == "" || (ps.mainFrameID != "" && frameID == ps.mainFrameID) {
				ps.isolatedCtxID = p.Context.ID
			} else if frameID != "" {
				if ps.mainFrameID == "" {
					ps.isolatedCtxID = p.Context.ID
				} else {
					if ps.frameWorlds == nil {
						ps.frameWorlds = map[string]int64{}
					}
					ps.frameWorlds[frameID] = p.Context.ID
				}
			}
			ps.mu.Unlock()
		}

	case "Runtime.executionContextDestroyed":
		var p struct {
			ExecutionContextID int64 `json:"executionContextId"`
		}
		if json.Unmarshal(ev.Params, &p) == nil && p.ExecutionContextID != 0 {
			ps.mu.Lock()
			if ps.isolatedCtxID == p.ExecutionContextID {
				ps.isolatedCtxID = 0
			}
			for fid, cid := range ps.frameWorlds {
				if cid == p.ExecutionContextID {
					delete(ps.frameWorlds, fid)
				}
			}
			ps.mu.Unlock()
		}

	case "Runtime.executionContextsCleared":
		ps.mu.Lock()
		ps.isolatedCtxID = 0
		ps.frameWorlds = nil
		ps.mu.Unlock()

	case "Runtime.bindingCalled":
		var p struct {
			Name    string `json:"name"`
			Payload string `json:"payload"`
		}
		if json.Unmarshal(ev.Params, &p) == nil && p.Name == cdp.BindingName {
			h.onIsolatedBindingPayload(ps, p.Payload)
		}

	case "Page.frameStartedLoading":
		var p struct {
			FrameID string `json:"frameId"`
		}
		if json.Unmarshal(ev.Params, &p) == nil {
			ps.mu.Lock()
			isMain := ps.mainFrameID == "" || p.FrameID == ps.mainFrameID
			if isMain && !ps.loading && ps.url != "" {
				ps.loading = true
				ps.progress = 0.15
				ps.revision++
				info := ps.cloneProtoLocked()
				ps.mu.Unlock()
				h.startLoadingProgressTicker(ps)
				h.broadcast(&browserv1.StreamBrowserEventsResponse{
					Kind: browserv1.BrowserEventKind_BROWSER_EVENT_KIND_PAGE_UPDATED,
					Page: info,
				})
			} else {
				ps.mu.Unlock()
			}
		}

	case "Page.windowOpen":
		var p struct {
			URL string `json:"url"`
		}
		if json.Unmarshal(ev.Params, &p) == nil {
			h.recordWindowOpen(ps.id, strings.TrimSpace(p.URL))
		}

	case "Page.frameNavigated":
		var p struct {
			Frame struct {
				ID       string `json:"id"`
				ParentID string `json:"parentId"`
				URL      string `json:"url"`
			} `json:"frame"`
		}
		if json.Unmarshal(ev.Params, &p) == nil && p.Frame.ParentID == "" {
			ps.mu.Lock()
			ps.mainFrameID = p.Frame.ID
			ps.isolatedCtxID = 0
			ps.frameWorlds = nil
			ps.docGen++
			if p.Frame.URL != "" && (p.Frame.URL != "about:blank" || !ps.startedBlank) {
				ps.url = p.Frame.URL
				if p.Frame.URL != "about:blank" {
					ps.startedBlank = false
				}
				ps.security = classifyURLSecurity(p.Frame.URL)
			}
			needCast := ps.visible && !ps.screencasting && !ps.crashed
			ps.mu.Unlock()
			go func() {
				ctx, cancel := context.WithTimeout(h.rootCtx, 3*time.Second)
				defer cancel()
				if needCast {
					h.syncScreencast(ctx, br, ps)
				}
				h.refreshNavState(ctx, br, ps)
			}()
		}

	case "Page.navigatedWithinDocument":
		go func() {
			ctx, cancel := context.WithTimeout(h.rootCtx, 3*time.Second)
			defer cancel()
			h.refreshNavState(ctx, br, ps)
		}()

	case "Page.domContentEventFired":
		ps.mu.Lock()
		if ps.loading && ps.progress < 0.88 {
			ps.progress = 0.88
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
		go func() {
			ctx, cancel := context.WithTimeout(h.rootCtx, 3*time.Second)
			defer cancel()
			h.refreshNavState(ctx, br, ps)
			h.captureCrispKeyframe(ctx, br, ps)
		}()

	case "Page.loadEventFired":
		h.finishPageLoading(br, ps)

	case "Page.frameStoppedLoading":
		var p struct {
			FrameID string `json:"frameId"`
		}
		if json.Unmarshal(ev.Params, &p) == nil {
			ps.mu.Lock()
			isMain := ps.mainFrameID != "" && p.FrameID == ps.mainFrameID
			ps.mu.Unlock()
			if isMain {
				h.finishPageLoading(br, ps)
			}
		}

	case "Page.javascriptDialogOpening":
		var p struct {
			URL           string `json:"url"`
			Message       string `json:"message"`
			Type          string `json:"type"`
			DefaultPrompt string `json:"defaultPrompt"`
		}
		if json.Unmarshal(ev.Params, &p) == nil {
			origin := siteOriginLabel(p.URL, ps)
			ps.mu.Lock()
			ps.popupSeq++
			item := &browserv1.BrowserPopupItem{
				Id:           fmt.Sprintf("pop-%d", ps.popupSeq),
				Kind:         browserv1.BrowserPopupKind_BROWSER_POPUP_KIND_DIALOG,
				Origin:       origin,
				DialogType:   p.Type,
				Message:      p.Message,
				DefaultValue: p.DefaultPrompt,
			}
			ps.popups = append(ps.popups, &pendingPopupState{item: item})
			ps.revision++
			info := ps.cloneProtoLocked()
			ps.mu.Unlock()
			h.broadcast(&browserv1.StreamBrowserEventsResponse{
				Kind: browserv1.BrowserEventKind_BROWSER_EVENT_KIND_PAGE_UPDATED,
				Page: info,
			})
		}

	case "Page.fileChooserOpened":
		var p struct {
			FrameID       string `json:"frameId"`
			Mode          string `json:"mode"`
			BackendNodeID int64  `json:"backendNodeId"`
		}
		if json.Unmarshal(ev.Params, &p) == nil {
			go h.onFileChooserOpened(br, ps, p.Mode == "selectMultiple", p.BackendNodeID)
		}

	case "Inspector.targetCrashed":
		h.onTargetCrashed(ps)

	case "Runtime.consoleAPICalled":
		var p struct {
			Type string `json:"type"`
			Args []struct {
				Type        string          `json:"type"`
				Value       json.RawMessage `json:"value"`
				Description string          `json:"description"`
			} `json:"args"`
			ExecutionContextID int64 `json:"executionContextId"`
			StackTrace         *struct {
				CallFrames []struct {
					URL        string `json:"url"`
					LineNumber int    `json:"lineNumber"`
				} `json:"callFrames"`
			} `json:"stackTrace"`
		}
		if json.Unmarshal(ev.Params, &p) == nil {
			ps.mu.Lock()
			own := p.ExecutionContextID != 0 && p.ExecutionContextID == ps.isolatedCtxID
			if !own {
				parts := make([]string, 0, len(p.Args))
				for _, a := range p.Args {
					var s string
					if len(a.Value) > 0 && json.Unmarshal(a.Value, &s) == nil {
						parts = append(parts, s)
					} else if len(a.Value) > 0 {
						parts = append(parts, string(a.Value))
					} else {
						parts = append(parts, a.Description)
					}
				}
				where := ""
				if p.StackTrace != nil && len(p.StackTrace.CallFrames) > 0 {
					cf := p.StackTrace.CallFrames[0]
					where = fmt.Sprintf("%s:%d", cf.URL, cf.LineNumber+1)
				}
				ps.appendConsoleLocked(consoleEntry{at: time.Now(), level: p.Type, text: strings.Join(parts, " "), where: where})
			}
			ps.mu.Unlock()
		}

	case "Runtime.exceptionThrown":
		var p struct {
			ExceptionDetails struct {
				Text       string `json:"text"`
				URL        string `json:"url"`
				LineNumber int    `json:"lineNumber"`
				Exception  *struct {
					Description string `json:"description"`
				} `json:"exception"`
			} `json:"exceptionDetails"`
		}
		if json.Unmarshal(ev.Params, &p) == nil {
			d := p.ExceptionDetails
			text := d.Text
			if d.Exception != nil && d.Exception.Description != "" {
				text = d.Exception.Description
			}
			where := ""
			if d.URL != "" {
				where = fmt.Sprintf("%s:%d", d.URL, d.LineNumber+1)
			}
			ps.mu.Lock()
			ps.appendConsoleLocked(consoleEntry{at: time.Now(), level: "uncaught", text: text, where: where})
			ps.mu.Unlock()
		}
	}
}

package service

import (
	"context"
	"log"
	"slices"
	"strings"
	"time"

	"vantaloom.dev/plugins/browser/cdp"
	browserv1 "vantaloom.dev/proto/gen/vantaloom/plugins/browser/v1"
)

func (h *Handler) onTargetDestroyed(targetID string) {
	if targetID == "" {
		return
	}
	h.mu.Lock()
	ps := h.byTargetID[targetID]
	if ps == nil {
		h.mu.Unlock()
		return
	}
	ps.mu.Lock()
	if ps.crashed {
		ps.mu.Unlock()
		h.mu.Unlock()
		return
	}
	pageID := ps.id
	sid := ps.sessionID
	ps.mu.Unlock()

	delete(h.pages, pageID)
	h.pageOrder = slices.DeleteFunc(h.pageOrder, func(id string) bool { return id == pageID })
	delete(h.byTargetID, targetID)
	if sid != "" {
		delete(h.bySessionID, sid)
	}
	h.scheduleIdleShutdownIfEmptyLocked()
	h.mu.Unlock()

	ps.stopTimersAndResources(h)
	h.removePersistedLease(pageID)
	h.agentForgetPage(pageID)

	h.broadcast(&browserv1.StreamBrowserEventsResponse{
		Kind:         browserv1.BrowserEventKind_BROWSER_EVENT_KIND_PAGE_CLOSED,
		ClosedPageId: pageID,
	})
}

func (h *Handler) recordWindowOpen(openerPageID string, rawURL string) {
	now := time.Now()
	h.mu.Lock()
	kept := h.recentWinOpens[:0]
	for _, item := range h.recentWinOpens {
		if now.Sub(item.at) < 6*time.Second {
			kept = append(kept, item)
		}
	}
	var patchedInfo *browserv1.BrowserPageInfo
	if rawURL != "" && rawURL != "about:blank" {
		for i := len(h.pageOrder) - 1; i >= 0; i-- {
			cand := h.pages[h.pageOrder[i]]
			if cand == nil {
				continue
			}
			cand.mu.Lock()
			if cand.openerID == openerPageID && cand.url == "" && cand.loading {
				cand.url = rawURL
				cand.startedBlank = false
				cand.security = classifyURLSecurity(rawURL)
				cand.revision++
				patchedInfo = cand.cloneProtoLocked()
				cand.mu.Unlock()
				break
			}
			cand.mu.Unlock()
		}
	}
	if patchedInfo == nil {
		kept = append(kept, pendingWindowOpen{openerPageID: openerPageID, url: rawURL, at: now})
	}
	h.recentWinOpens = kept
	h.mu.Unlock()

	if patchedInfo != nil {
		h.broadcast(&browserv1.StreamBrowserEventsResponse{
			Kind: browserv1.BrowserEventKind_BROWSER_EVENT_KIND_PAGE_UPDATED,
			Page: patchedInfo,
		})
	}
}

func parentMatchesTargetContext(cand *pageSession, targetBrowserCtxID string, isKnownIsolatedCtx bool) bool {
	if cand == nil {
		return false
	}
	cand.mu.Lock()
	defer cand.mu.Unlock()
	if cand.crashed {
		return false
	}
	if isKnownIsolatedCtx {
		return cand.browserContextID == targetBrowserCtxID
	}
	return cand.browserContextID == ""
}

func (h *Handler) adoptPopupTarget(
	br *cdp.Browser,
	targetID string,
	openerTargetID string,
	openerFrameID string,
	targetURL string,
	browserCtxID string,
) {
	h.createTargetMu.RLock()
	h.mu.Lock()
	if _, ignored := h.ignoredTargets[targetID]; ignored {
		h.mu.Unlock()
		h.createTargetMu.RUnlock()
		return
	}
	if _, already := h.byTargetID[targetID]; already {
		h.mu.Unlock()
		h.createTargetMu.RUnlock()
		return
	}

	isKnownIsolatedCtx := false
	if browserCtxID != "" {
		for _, ctxID := range h.isolatedCtxByCv {
			if ctxID == browserCtxID {
				isKnownIsolatedCtx = true
				break
			}
		}
	}

	now := time.Now()
	var parent *pageSession
	winOpenURL := ""

	if openerTargetID != "" {
		if cand := h.byTargetID[openerTargetID]; parentMatchesTargetContext(cand, browserCtxID, isKnownIsolatedCtx) {
			parent = cand
		}
	}
	if parent == nil && openerFrameID != "" {
		for _, id := range h.pageOrder {
			if cand := h.pages[id]; parentMatchesTargetContext(cand, browserCtxID, isKnownIsolatedCtx) {
				cand.mu.Lock()
				match := cand.mainFrameID == openerFrameID
				cand.mu.Unlock()
				if match {
					parent = cand
					break
				}
			}
		}
	}
	for i := len(h.recentWinOpens) - 1; i >= 0; i-- {
		wo := h.recentWinOpens[i]
		if now.Sub(wo.at) > 6*time.Second || (parent != nil && wo.openerPageID != parent.id) {
			continue
		}
		if targetURL != "" && targetURL != "about:blank" && wo.url != "" && wo.url != targetURL {
			continue
		}
		cand := h.pages[wo.openerPageID]
		if parent == nil && !parentMatchesTargetContext(cand, browserCtxID, isKnownIsolatedCtx) {
			continue
		}
		if parent == nil {
			parent = cand
		}
		winOpenURL = wo.url
		h.recentWinOpens = append(h.recentWinOpens[:i], h.recentWinOpens[i+1:]...)
		break
	}
	if parent == nil && isKnownIsolatedCtx {
		if h.lastInputPageID != "" {
			if cand := h.pages[h.lastInputPageID]; parentMatchesTargetContext(cand, browserCtxID, true) {
				parent = cand
			}
		}
		if parent == nil {
			for i := len(h.pageOrder) - 1; i >= 0; i-- {
				if cand := h.pages[h.pageOrder[i]]; parentMatchesTargetContext(cand, browserCtxID, true) {
					parent = cand
					break
				}
			}
		}
	}
	if parent == nil && h.lastInputPageID != "" && now.Sub(h.lastInputAt) < 8*time.Second {
		if cand := h.pages[h.lastInputPageID]; parentMatchesTargetContext(cand, browserCtxID, isKnownIsolatedCtx) {
			parent = cand
		}
	}
	if parent == nil {
		h.mu.Unlock()
		h.createTargetMu.RUnlock()
		return
	}

	parent.mu.Lock()
	convID, parentID, prof, inheritedCtxID := parent.conversationID, parent.id, parent.profile, parent.browserContextID
	vw, vh, vdpr := parent.viewportWidth, parent.viewportHeight, parent.viewportDPR
	// A window opened from a page the agent holds is the agent's too (same browsing data, same lease).
	agentConv, agentName := "", ""
	if parent.agentConv != "" && !parent.agentReleased && parent.control != browserv1.BrowserControlOwner_BROWSER_CONTROL_OWNER_IDLE {
		agentConv, agentName = parent.agentConv, parent.agentName
	}
	parent.mu.Unlock()

	initURL := strings.TrimSpace(targetURL)
	if initURL == "about:blank" {
		initURL = ""
	}
	if initURL == "" && winOpenURL != "" && winOpenURL != "about:blank" {
		initURL = winOpenURL
	}

	newID := h.nextPageIDLocked("page-pop")
	ps := &pageSession{
		id:               newID,
		conversationID:   convID,
		openerID:         parentID,
		profile:          prof,
		browserContextID: inheritedCtxID,
		url:              initURL,
		loading:          true,
		progress:         0.2,
		security:         classifyURLSecurity(initURL),
		zoom:             1,
		control:          browserv1.BrowserControlOwner_BROWSER_CONTROL_OWNER_IDLE,
		viewportWidth:    vw,
		viewportHeight:   vh,
		viewportDPR:      vdpr,
		visible:          true,
		startedBlank:     initURL == "",
		revision:         1,
	}
	if agentConv != "" {
		ps.agentConv = agentConv
		ps.agentName = agentName
		ps.control = browserv1.BrowserControlOwner_BROWSER_CONTROL_OWNER_AGENT
	}
	h.pages[newID] = ps
	h.pageOrder = append(h.pageOrder, newID)
	h.byTargetID[targetID] = ps
	h.cancelIdleShutdownLocked()
	ps.mu.Lock()
	openedInfo := ps.cloneProtoLocked()
	ps.mu.Unlock()
	h.mu.Unlock()
	h.createTargetMu.RUnlock()

	// Broadcast PAGE_OPENED immediately before attachAndSetupTarget so navigation/title PAGE_UPDATED
	// events fired during attachment never arrive ahead of PAGE_OPENED on the frontend stream.
	h.broadcast(&browserv1.StreamBrowserEventsResponse{
		Kind:        browserv1.BrowserEventKind_BROWSER_EVENT_KIND_PAGE_OPENED,
		Page:        openedInfo,
		ActivateTab: true,
	})

	ctx, cancel := context.WithTimeout(h.rootCtx, 8*time.Second)
	defer cancel()
	if err := h.attachAndSetupTarget(ctx, br, ps, targetID, ""); err != nil {
		log.Printf("[browser] window opened by page %s could not be set up: %v", parentID, err)
		ps.stopTimersAndResources(h)
		ps.mu.Lock()
		sid := ps.sessionID
		ps.mu.Unlock()
		h.mu.Lock()
		delete(h.pages, newID)
		h.pageOrder = slices.DeleteFunc(h.pageOrder, func(id string) bool { return id == newID })
		delete(h.byTargetID, targetID)
		if sid != "" {
			delete(h.bySessionID, sid)
		}
		h.scheduleIdleShutdownIfEmptyLocked()
		h.mu.Unlock()
		h.removePersistedLease(newID)
		h.agentForgetPage(newID)
		_ = br.Call(ctx, "", "Target.closeTarget", map[string]any{"targetId": targetID}, nil)
		h.broadcast(&browserv1.StreamBrowserEventsResponse{
			Kind:         browserv1.BrowserEventKind_BROWSER_EVENT_KIND_PAGE_CLOSED,
			ClosedPageId: newID,
		})
		return
	}

	ps.mu.Lock()
	ps.revision++
	readyInfo := ps.cloneProtoLocked()
	ps.mu.Unlock()
	if agentConv != "" {
		h.savePersistedLease(ps)
	}
	h.broadcast(&browserv1.StreamBrowserEventsResponse{
		Kind: browserv1.BrowserEventKind_BROWSER_EVENT_KIND_PAGE_UPDATED,
		Page: readyInfo,
	})
}

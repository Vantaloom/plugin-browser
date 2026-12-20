package service

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"connectrpc.com/connect"

	"vantaloom.dev/plugins/browser/cdp"
	browserv1 "vantaloom.dev/proto/gen/vantaloom/plugins/browser/v1"
)

func (h *Handler) savePersistedLease(ps *pageSession) {
	ps.mu.Lock()
	rec := persistedLease{
		PageID:         ps.id,
		ConversationID: ps.conversationID,
		AgentName:      ps.agentName,
		URL:            ps.url,
		Title:          ps.title,
	}
	switch ps.control {
	case browserv1.BrowserControlOwner_BROWSER_CONTROL_OWNER_AGENT:
		rec.Control = "agent"
	case browserv1.BrowserControlOwner_BROWSER_CONTROL_OWNER_HUMAN:
		rec.Control = "human"
	default:
		ps.mu.Unlock()
		h.removePersistedLease(ps.id)
		return
	}
	ps.mu.Unlock()

	_, _, _ = h.stores.leases.Update(0, func(cur persistedLeasesFile) (persistedLeasesFile, error) {
		idx := slices.IndexFunc(cur.Leases, func(x persistedLease) bool { return x.PageID == rec.PageID })
		if idx >= 0 {
			cur.Leases[idx] = rec
		} else {
			cur.Leases = append(cur.Leases, rec)
		}
		return cur, nil
	})
}

func (h *Handler) removePersistedLease(pageID string) {
	_, _, _ = h.stores.leases.Update(0, func(cur persistedLeasesFile) (persistedLeasesFile, error) {
		cur.Leases = slices.DeleteFunc(cur.Leases, func(x persistedLease) bool { return x.PageID == pageID })
		return cur, nil
	})
}

// emitAgentNotice shows the user what happened (workbench record) and keeps agentText for the conversation's agent:
// it reads it with the result of its next browser tool call (agent_notices.go).
func (h *Handler) emitAgentNotice(convID, subject, body, agentText string) {
	if strings.TrimSpace(convID) == "" {
		return
	}
	h.queueAgentNotice(convID, agentText)
	h.broadcast(&browserv1.StreamBrowserEventsResponse{
		Kind: browserv1.BrowserEventKind_BROWSER_EVENT_KIND_AGENT_NOTICE,
		AgentNotice: &browserv1.BrowserAgentNotice{
			ConversationId: convID,
			Subject:        subject,
			Body:           body,
		},
	})
}

func (h *Handler) onTargetCrashed(ps *pageSession) {
	ps.stopTimersAndResources(h)
	ps.mu.Lock()
	wasHeld := ps.control != browserv1.BrowserControlOwner_BROWSER_CONTROL_OWNER_IDLE
	convID := ps.conversationID
	curURL := ps.url
	curTitle := ps.title
	sid := ps.sessionID
	ps.loading = false
	ps.progress = 1
	ps.crashed = true
	ps.docGen++
	ps.crashReason = browserv1.BrowserCrashKind_BROWSER_CRASH_KIND_PAGE
	ps.control = browserv1.BrowserControlOwner_BROWSER_CONTROL_OWNER_IDLE
	ps.agentName = ""
	ps.popups = nil
	ps.screencasting = false
	ps.sessionID = ""
	ps.revision++
	info := ps.cloneProtoLocked()
	ps.mu.Unlock()

	if sid != "" {
		h.mu.Lock()
		delete(h.bySessionID, sid)
		h.mu.Unlock()
	}
	h.removePersistedLease(ps.id)

	h.broadcast(&browserv1.StreamBrowserEventsResponse{
		Kind: browserv1.BrowserEventKind_BROWSER_EVENT_KIND_PAGE_UPDATED,
		Page: info,
	})
	if wasHeld {
		h.emitAgentNotice(
			convID,
			"你接管着的网页崩溃了",
			fmt.Sprintf("你接管着的网页崩溃了（渲染进程退出）：\n%s\n\n这个网页已经不归你了。要接着用就重新打开它。", curURL),
			fmt.Sprintf("Page %s (%s) crashed (its renderer exited); you no longer control it. Recover it with vantaloom_browser_navigate(page_id=%q, action=\"reload\") or open a new page.", ps.id, pageLabel(curTitle, curURL), ps.id),
		)
	}
}

func (h *Handler) onBrowserProcessExited(exited *cdp.Browser) {
	h.mu.Lock()
	if h.browser != exited {
		h.mu.Unlock()
		return
	}
	h.browser = nil
	h.isolatedCtxByCv = make(map[string]string)
	h.bySessionID = make(map[string]*pageSession)
	h.byTargetID = make(map[string]*pageSession)
	h.ignoredTargets = make(map[string]struct{})
	h.recentWinOpens = nil

	pagesSnap := make([]*pageSession, 0, len(h.pageOrder))
	for _, id := range h.pageOrder {
		if ps := h.pages[id]; ps != nil {
			pagesSnap = append(pagesSnap, ps)
		}
	}
	h.mu.Unlock()

	var updatedPages []*browserv1.BrowserPageInfo
	var notices []struct{ convID, pageID, title, url string }
	for _, ps := range pagesSnap {
		ps.stopTimersAndResources(h)
		ps.mu.Lock()
		if ps.url != "" && !ps.crashed {
			if ps.control != browserv1.BrowserControlOwner_BROWSER_CONTROL_OWNER_IDLE {
				notices = append(notices, struct{ convID, pageID, title, url string }{ps.conversationID, ps.id, ps.title, ps.url})
			}
			ps.loading = false
			ps.progress = 1
			ps.crashed = true
			ps.docGen++
			ps.crashReason = browserv1.BrowserCrashKind_BROWSER_CRASH_KIND_BROWSER
			ps.control = browserv1.BrowserControlOwner_BROWSER_CONTROL_OWNER_IDLE
			ps.agentName = ""
			ps.popups = nil
			ps.sessionID = ""
			ps.targetID = ""
			ps.screencasting = false
			ps.revision++
			updatedPages = append(updatedPages, ps.cloneProtoLocked())
		}
		ps.mu.Unlock()
	}

	for _, info := range updatedPages {
		h.removePersistedLease(info.Id)
		h.broadcast(&browserv1.StreamBrowserEventsResponse{
			Kind: browserv1.BrowserEventKind_BROWSER_EVENT_KIND_PAGE_UPDATED,
			Page: info,
		})
	}
	for _, n := range notices {
		h.emitAgentNotice(
			n.convID,
			"浏览器进程已退出",
			fmt.Sprintf("你接管着的网页所在浏览器进程意外退出：\n%s\n%s\n\n重新载入或重新打开即可恢复。", n.title, n.url),
			fmt.Sprintf("The browser exited unexpectedly; your page %s (%s) is dead. Recover it with vantaloom_browser_navigate(page_id=%q, action=\"reload\") (the browser restarts) or open a new page.", n.pageID, pageLabel(n.title, n.url), n.pageID),
		)
	}
}

func (h *Handler) UpdateBrowserLease(
	_ context.Context,
	req *connect.Request[browserv1.UpdateBrowserLeaseRequest],
) (*connect.Response[browserv1.UpdateBrowserLeaseResponse], error) {
	ps, err := h.getPage(req.Msg.GetPageId())
	if err != nil {
		return nil, err
	}

	var sendReleaseNotice, wakeHandback bool
	var convID, pageTitle, pageURL string

	ps.mu.Lock()
	switch req.Msg.GetOp() {
	case browserv1.BrowserLeaseOp_BROWSER_LEASE_OP_ACQUIRE_AGENT:
		ps.control = browserv1.BrowserControlOwner_BROWSER_CONTROL_OWNER_AGENT
		name := strings.TrimSpace(req.Msg.GetAgentName())
		if name == "" {
			name = "Agent"
		}
		ps.agentName = name
		ps.revision++

	case browserv1.BrowserLeaseOp_BROWSER_LEASE_OP_TAKE_OVER:
		if ps.control == browserv1.BrowserControlOwner_BROWSER_CONTROL_OWNER_AGENT {
			ps.control = browserv1.BrowserControlOwner_BROWSER_CONTROL_OWNER_HUMAN
			ps.revision++
		}

	case browserv1.BrowserLeaseOp_BROWSER_LEASE_OP_HAND_BACK:
		if ps.control == browserv1.BrowserControlOwner_BROWSER_CONTROL_OWNER_HUMAN {
			ps.control = browserv1.BrowserControlOwner_BROWSER_CONTROL_OWNER_AGENT
			ps.revision++
			if ps.agentAwaitHandback {
				ps.agentAwaitHandback = false
				wakeHandback = ps.agentConv != ""
				convID, pageTitle, pageURL = ps.agentConv, ps.title, ps.url
			}
		}

	case browserv1.BrowserLeaseOp_BROWSER_LEASE_OP_RELEASE:
		if ps.control != browserv1.BrowserControlOwner_BROWSER_CONTROL_OWNER_IDLE {
			sendReleaseNotice = true
			convID = ps.conversationID
			pageTitle = ps.title
			if pageTitle == "" {
				pageTitle = ps.url
			}
			pageURL = ps.url
			ps.control = browserv1.BrowserControlOwner_BROWSER_CONTROL_OWNER_IDLE
			ps.agentName = ""
			ps.agentReleased = ps.agentConv != ""
			ps.agentAwaitHandback = false
			ps.revision++
		}
	}
	info := ps.cloneProtoLocked()
	ps.mu.Unlock()

	h.savePersistedLease(ps)
	h.broadcast(&browserv1.StreamBrowserEventsResponse{
		Kind: browserv1.BrowserEventKind_BROWSER_EVENT_KIND_PAGE_UPDATED,
		Page: info,
	})
	if sendReleaseNotice {
		h.emitAgentNotice(
			convID,
			fmt.Sprintf("用户收回了网页「%s」", pageTitle),
			fmt.Sprintf("用户取消了你对这个网页的接管：\n%s\n%s\n\n之后对它的操作都会失败。还要用网页就重新开一个，或者先问用户。", pageTitle, pageURL),
			fmt.Sprintf("The user took page %s (%s) back from you; you can no longer control it. Open a new page with vantaloom_browser_open if you still need one, or ask the user.", ps.id, pageLabel(pageTitle, pageURL)),
		)
	}
	if wakeHandback {
		go h.wakeAgent(convID, "浏览器", fmt.Sprintf("The user handed page %s (%s) back to you; you can continue with it.", ps.id, pageLabel(pageTitle, pageURL)))
	}
	return connect.NewResponse(&browserv1.UpdateBrowserLeaseResponse{Page: info}), nil
}

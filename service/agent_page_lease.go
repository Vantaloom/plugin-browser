package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"connectrpc.com/connect"

	commonv1 "vantaloom.dev/proto/gen/vantaloom/common/v1"
	browserv1 "vantaloom.dev/proto/gen/vantaloom/plugins/browser/v1"
	conversationsv1 "vantaloom.dev/proto/gen/vantaloom/plugins/conversations/v1"
)

// Which pages an agent may drive and when (spec L19 §3, §6): a conversation's agent drives only the pages it opened
// (in that conversation's isolated browsing data) and the windows those pages opened; a page it was made to give up
// it can't take back; while the user operates the page a call waits for the hand-back (up to agentHumanWait).

type agentRef struct {
	pageID  string
	gen     uint64
	frameID string
	backend int64
	role    string
	name    string
}

type pageRefTable struct {
	gen       uint64
	byBackend map[int64]string
}

type agentState struct {
	mu       sync.Mutex
	refSeq   uint64
	refs     map[string]agentRef      // "e12" -> element
	pageRefs map[string]*pageRefTable // page id -> refs of its current document
	lastPage map[string]string        // conversation -> the page its agent used last
	names    map[string]string        // conversation -> agent display name
	seq      uint64                   // overlay action ids
}

func newAgentState() agentState {
	return agentState{
		refs:     map[string]agentRef{},
		pageRefs: map[string]*pageRefTable{},
		lastPage: map[string]string{},
		names:    map[string]string{},
	}
}

// agentRefFor returns the ref of an element of the page's current document, assigning a new one on first sight.
func (h *Handler) agentRefFor(pageID string, gen uint64, frameID string, backend int64, role, name string) string {
	if backend == 0 {
		return ""
	}
	h.agent.mu.Lock()
	defer h.agent.mu.Unlock()
	tbl := h.agent.pageRefs[pageID]
	if tbl == nil || tbl.gen != gen {
		tbl = &pageRefTable{gen: gen, byBackend: map[int64]string{}}
		h.agent.pageRefs[pageID] = tbl
	}
	if ref, ok := tbl.byBackend[backend]; ok {
		cur := h.agent.refs[ref]
		cur.frameID, cur.role, cur.name = frameID, role, name
		h.agent.refs[ref] = cur
		return ref
	}
	h.agent.refSeq++
	ref := fmt.Sprintf("e%d", h.agent.refSeq)
	tbl.byBackend[backend] = ref
	h.agent.refs[ref] = agentRef{pageID: pageID, gen: gen, frameID: frameID, backend: backend, role: role, name: name}
	return ref
}

func (h *Handler) agentForgetPage(pageID string) {
	h.agent.mu.Lock()
	defer h.agent.mu.Unlock()
	delete(h.agent.pageRefs, pageID)
	for ref, r := range h.agent.refs {
		if r.pageID == pageID {
			delete(h.agent.refs, ref)
		}
	}
	for conv, id := range h.agent.lastPage {
		if id == pageID {
			delete(h.agent.lastPage, conv)
		}
	}
}

func (h *Handler) setAgentLastPage(convID, pageID string) {
	h.agent.mu.Lock()
	h.agent.lastPage[convID] = pageID
	h.agent.mu.Unlock()
}

// agentNameFor is the conversation's agent name shown on the page ("<name> 正在操作"); empty when unknown
// (the page then says "Agent").
func (h *Handler) agentNameFor(ctx context.Context, convID string) string {
	routeCtx, targetNode := h.conversationCallerRoute(ctx)
	cacheKey := browserConvCacheKey(targetNode, convID)
	h.agent.mu.Lock()
	name, ok := h.agent.names[cacheKey]
	h.agent.mu.Unlock()
	if ok || h.convClient == nil {
		return name
	}
	cCtx, cancel := context.WithTimeout(routeCtx, 3*time.Second)
	defer cancel()
	res, err := h.convClient.GetConversation(cCtx, connect.NewRequest(&conversationsv1.GetConversationRequest{
		Target:         &commonv1.NodeTarget{NodeId: targetNode},
		ConversationId: convID,
	}))
	if err != nil {
		return ""
	}
	name = strings.TrimSpace(res.Msg.GetConversation().GetRuntimeName())
	h.agent.mu.Lock()
	h.agent.names[cacheKey] = name
	h.agent.mu.Unlock()
	return name
}

// agentToolError is an error the agent can act on (its text goes back as the tool result).
type agentToolError struct{ msg string }

func (e *agentToolError) Error() string { return e.msg }

func agentErr(format string, args ...any) error {
	return &agentToolError{msg: fmt.Sprintf(format, args...)}
}

var errAgentPaused = errors.New("paused")

// agentPage resolves the page a call is about: the explicit page_id, else the conversation's last used page.
func (h *Handler) agentPage(convID, pageID string) (*pageSession, error) {
	pageID = strings.TrimSpace(pageID)
	if pageID == "" {
		h.agent.mu.Lock()
		pageID = h.agent.lastPage[convID]
		h.agent.mu.Unlock()
		if pageID == "" {
			return nil, agentErr("No browser page yet: open one with vantaloom_browser_open.")
		}
	}
	h.mu.RLock()
	ps := h.pages[pageID]
	h.mu.RUnlock()
	if ps == nil {
		return nil, agentErr("Unknown page_id %q: it was closed or belonged to an earlier run. List your pages with vantaloom_browser_pages.", pageID)
	}
	ps.mu.Lock()
	owner := ps.agentConv
	ps.mu.Unlock()
	if owner != convID {
		return nil, agentErr("Page %s is not one of your pages (you can only use pages you opened in this conversation). List yours with vantaloom_browser_pages or open one with vantaloom_browser_open.", pageID)
	}
	return ps, nil
}

const agentHumanWait = 45 * time.Second

// agentAcquire serializes the agent's calls on the page and waits until the agent may act on it.
// allowCrashed lets navigate(reload) through on a crashed page (it recovers it).
func (h *Handler) agentAcquire(ctx context.Context, ps *pageSession, allowCrashed bool) (release func(), waited time.Duration, err error) {
	ps.mu.Lock()
	if ps.agentOpSem == nil {
		ps.agentOpSem = make(chan struct{}, 1)
	}
	sem := ps.agentOpSem
	ps.mu.Unlock()
	select {
	case sem <- struct{}{}:
	case <-ctx.Done():
		return nil, 0, ctx.Err()
	}
	waited, err = h.agentAwaitControl(ctx, ps, allowCrashed)
	if err != nil {
		<-sem
		return nil, waited, err
	}
	endBusy := h.agentBusyBegin(ps)
	return func() {
		endBusy()
		<-sem
	}, waited, nil
}

// agentAwaitControl returns once the page is the agent's to drive; while the user operates it, it waits (up to
// agentHumanWait in total) for the hand-back.
func (h *Handler) agentAwaitControl(ctx context.Context, ps *pageSession, allowCrashed bool) (time.Duration, error) {
	start := time.Now()
	for {
		ps.mu.Lock()
		control, crashed, released := ps.control, ps.crashed, ps.agentReleased
		reason := ps.crashReason
		id, title, url := ps.id, ps.title, ps.url
		if control == browserv1.BrowserControlOwner_BROWSER_CONTROL_OWNER_HUMAN && time.Since(start) >= agentHumanWait {
			ps.agentAwaitHandback = true
		}
		ps.mu.Unlock()
		switch {
		case released:
			return time.Since(start), agentErr("Page %s (%s) was taken back by the user (or you let it go); you can't control it any more. Open a new page with vantaloom_browser_open, or ask the user.", id, pageLabel(title, url))
		case crashed && !allowCrashed:
			what := "its renderer crashed"
			if reason == browserv1.BrowserCrashKind_BROWSER_CRASH_KIND_BROWSER {
				what = "the whole browser exited"
			}
			return time.Since(start), agentErr("Page %s is dead (%s). Recover it with vantaloom_browser_navigate(page_id=%q, action=\"reload\") or open a new page.", id, what, id)
		case crashed:
			return time.Since(start), nil
		case control == browserv1.BrowserControlOwner_BROWSER_CONTROL_OWNER_AGENT:
			return time.Since(start), nil
		case control == browserv1.BrowserControlOwner_BROWSER_CONTROL_OWNER_HUMAN:
			if time.Since(start) >= agentHumanWait {
				return time.Since(start), errAgentPaused
			}
		default:
			return time.Since(start), agentErr("Page %s is no longer under your control. Open a new page with vantaloom_browser_open.", id)
		}
		select {
		case <-ctx.Done():
			return time.Since(start), ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func pausedMessage(ps *pageSession) string {
	ps.mu.Lock()
	id, title, url := ps.id, ps.title, ps.url
	ps.mu.Unlock()
	return fmt.Sprintf("Paused: the user took over page %s (%s) and is operating it themselves; nothing was done. "+
		"Do not retry in a loop. Either wait for the hand-back with vantaloom_browser_wait(page_id=%q, handed_back=true), "+
		"do other work, or end your turn — you will be notified when the user hands the page back.", id, pageLabel(title, url), id)
}

const agentBusyLinger = 1200 * time.Millisecond

// agentBusyBegin marks the page as being driven right now (the frame breathes, the pill says "正在操作"); the mark
// lingers a moment after the last call so quick successive calls don't flicker.
func (h *Handler) agentBusyBegin(ps *pageSession) func() {
	ps.mu.Lock()
	if ps.agentBusyTimer != nil && ps.agentBusyTimer.Stop() {
		ps.agentBusyTimer = nil // reuse the lingering count
	} else {
		ps.agentBusyTimer = nil
		ps.agentBusy++
	}
	var info *browserv1.BrowserPageInfo
	if ps.agentBusy == 1 {
		ps.revision++
		info = ps.cloneProtoLocked()
	}
	ps.mu.Unlock()
	if info != nil {
		h.broadcast(&browserv1.StreamBrowserEventsResponse{Kind: browserv1.BrowserEventKind_BROWSER_EVENT_KIND_PAGE_UPDATED, Page: info})
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			ps.mu.Lock()
			defer ps.mu.Unlock()
			if ps.agentBusy > 1 {
				ps.agentBusy--
				return
			}
			ps.agentBusyTimer = time.AfterFunc(agentBusyLinger, func() {
				ps.mu.Lock()
				if ps.agentBusy > 0 {
					ps.agentBusy--
				}
				var info *browserv1.BrowserPageInfo
				if ps.agentBusy == 0 {
					ps.revision++
					info = ps.cloneProtoLocked()
				}
				ps.mu.Unlock()
				if info != nil {
					h.broadcast(&browserv1.StreamBrowserEventsResponse{Kind: browserv1.BrowserEventKind_BROWSER_EVENT_KIND_PAGE_UPDATED, Page: info})
				}
			})
		})
	}
}

// agentOpenPage opens a page for the conversation's agent: its isolated browsing data, the agent holds it, and the
// workbench opens a tab for it and switches to it.
func (h *Handler) agentOpenPage(ctx context.Context, convID, agentName, targetURL string) (*pageSession, error) {
	h.mu.Lock()
	pageID := h.nextPageIDLocked("page")
	ps := &pageSession{
		id:             pageID,
		conversationID: convID,
		profile:        browserv1.BrowserProfileMode_BROWSER_PROFILE_MODE_ISOLATED,
		url:            targetURL,
		loading:        true,
		security:       classifyURLSecurity(targetURL),
		zoom:           1,
		control:        browserv1.BrowserControlOwner_BROWSER_CONTROL_OWNER_AGENT,
		agentName:      agentName,
		agentConv:      convID,
		viewportWidth:  1280,
		viewportHeight: 800,
		viewportDPR:    1,
		visible:        false,
		startedBlank:   true,
		revision:       1,
	}
	h.pages[pageID] = ps
	h.pageOrder = append(h.pageOrder, pageID)
	h.cancelIdleShutdownLocked()
	ps.mu.Lock()
	info := ps.cloneProtoLocked()
	ps.mu.Unlock()
	h.mu.Unlock()

	h.broadcast(&browserv1.StreamBrowserEventsResponse{
		Kind:        browserv1.BrowserEventKind_BROWSER_EVENT_KIND_PAGE_OPENED,
		Page:        info,
		ActivateTab: true,
	})
	h.savePersistedLease(ps)

	if err := h.ensurePageTargetAndNavigate(ctx, ps, targetURL); err != nil {
		ps.stopTimersAndResources(h)
		ps.mu.Lock()
		sid, tid := ps.sessionID, ps.targetID
		ps.mu.Unlock()
		h.mu.Lock()
		delete(h.pages, pageID)
		h.pageOrder = slices.DeleteFunc(h.pageOrder, func(id string) bool { return id == pageID })
		if sid != "" {
			delete(h.bySessionID, sid)
		}
		if tid != "" {
			delete(h.byTargetID, tid)
		}
		h.scheduleIdleShutdownIfEmptyLocked()
		h.mu.Unlock()
		h.removePersistedLease(pageID)
		h.broadcast(&browserv1.StreamBrowserEventsResponse{Kind: browserv1.BrowserEventKind_BROWSER_EVENT_KIND_PAGE_CLOSED, ClosedPageId: pageID})
		return nil, err
	}
	h.setAgentLastPage(convID, pageID)
	return ps, nil
}

// agentRetake gives a recovered (reloaded after a crash) page back to its agent.
func (h *Handler) agentRetake(ps *pageSession, agentName string) {
	ps.mu.Lock()
	if ps.agentReleased || ps.control == browserv1.BrowserControlOwner_BROWSER_CONTROL_OWNER_AGENT {
		ps.mu.Unlock()
		return
	}
	ps.control = browserv1.BrowserControlOwner_BROWSER_CONTROL_OWNER_AGENT
	ps.agentName = agentName
	ps.revision++
	info := ps.cloneProtoLocked()
	ps.mu.Unlock()
	h.savePersistedLease(ps)
	h.broadcast(&browserv1.StreamBrowserEventsResponse{Kind: browserv1.BrowserEventKind_BROWSER_EVENT_KIND_PAGE_UPDATED, Page: info})
}

// agentLetGo is the agent's own release (close with keep_open): the page becomes an ordinary page of the user's.
func (h *Handler) agentLetGo(ps *pageSession) {
	ps.mu.Lock()
	ps.control = browserv1.BrowserControlOwner_BROWSER_CONTROL_OWNER_IDLE
	ps.agentName = ""
	ps.agentReleased = true
	ps.revision++
	info := ps.cloneProtoLocked()
	ps.mu.Unlock()
	h.removePersistedLease(ps.id)
	h.broadcast(&browserv1.StreamBrowserEventsResponse{Kind: browserv1.BrowserEventKind_BROWSER_EVENT_KIND_PAGE_UPDATED, Page: info})
}

// agentWaitLoaded waits for the page to finish loading (bounded); it returns early on a dialog or crash.
func (h *Handler) agentWaitLoaded(ctx context.Context, ps *pageSession, max time.Duration) {
	deadline := time.Now().Add(max)
	for time.Now().Before(deadline) {
		ps.mu.Lock()
		loading, crashed := ps.loading, ps.crashed
		dialog := hasDialogLocked(ps)
		ps.mu.Unlock()
		if !loading || crashed || dialog {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(80 * time.Millisecond):
		}
	}
}

func hasDialogLocked(ps *pageSession) bool {
	for _, p := range ps.popups {
		if p.item.Kind == browserv1.BrowserPopupKind_BROWSER_POPUP_KIND_DIALOG {
			return true
		}
	}
	return false
}

// agentConvPages lists the conversation's agent pages in opening order.
func (h *Handler) agentConvPages(convID string) []*pageSession {
	h.mu.RLock()
	defer h.mu.RUnlock()
	var out []*pageSession
	for _, id := range h.pageOrder {
		ps := h.pages[id]
		if ps == nil {
			continue
		}
		ps.mu.Lock()
		mine := ps.agentConv == convID
		ps.mu.Unlock()
		if mine {
			out = append(out, ps)
		}
	}
	return out
}

package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"connectrpc.com/connect"

	"vantaloom.dev/plugins/browser/cdp"
	browserv1 "vantaloom.dev/proto/gen/vantaloom/plugins/browser/v1"
)

type pendingPopupState struct {
	item          *browserv1.BrowserPopupItem
	selectToken   string
	permToken     string
	trustedOrigin string
	backendNodeID int64
}

type pageSession struct {
	mu sync.Mutex

	id               string
	conversationID   string
	openerID         string
	profile          browserv1.BrowserProfileMode
	browserContextID string
	targetID         string
	sessionID        string
	mainFrameID      string
	isolatedCtxID    int64
	frameWorlds      map[string]int64
	startedBlank     bool

	url          string
	title        string
	favicon      string
	loading      bool
	progress     float64
	canGoBack    bool
	canGoForward bool
	security     browserv1.BrowserSecurityLevel
	zoom         float64
	control      browserv1.BrowserControlOwner
	agentName    string
	crashed      bool
	crashReason  browserv1.BrowserCrashKind
	revision     uint64

	viewportWidth  uint32
	viewportHeight uint32
	viewportDPR    float64
	visible        bool
	screencasting  bool
	// What the page is rendered with (device_metrics.go): metrics now, prevMetrics before the last change (frames
	// already in flight then still carry it); metricsAt = when metrics was last applied, metricsReassertAt = when an
	// unexpected frame size last made us apply it again.
	metrics           deviceMetrics
	prevMetrics       deviceMetrics
	metricsAt         time.Time
	metricsReassertAt time.Time
	//Digest of the last screencast frame sent (screencast.go drops an identical one).
	lastFrameHash      uint64
	lastFrameSent      bool
	totalSourceFrames  uint64
	totalDroppedFrames uint64
	lastAckRttMs       uint32

	popups   []*pendingPopupState
	popupSeq uint64
	frameSeq atomic.Uint64
	flow     frameFlow
	// Adaptive picture (adaptive_capture.go): the controller, the rung the screencast streams at, and the share of
	// device pixels of the current and previous stream (frames of both may be on their way). captureMu: one
	// screencast (re)start at a time.
	adapt               adaptiveCapture
	captureLevel        int
	captureScale        float64
	prevCaptureScale    float64
	captureMu           sync.Mutex
	settleRestart       bool // the stream was restarted at rung 0 because the page settled; its first frame is the rest
	inputs              inputPump
	settleTimer         *time.Timer
	loadCapTimer        *time.Timer
	progStopCh          chan struct{}
	screencastCh        chan rawScreencastFrame
	screencastClosed    bool
	screencastCloseOnce *sync.Once
	tempUploadDirs      []string
	inspectSem          chan struct{}
	worldMu             sync.Mutex

	// Agent browser tools (agent_*.go).
	// docGen counts the main frame's documents: a new document (navigation, reload, crash) expires the agent's refs.
	docGen uint64
	// agentConv is the conversation whose agent opened this page (or the agent page it was opened from); "" = not an
	// agent page. agentReleased: the user took it back (or the agent let it go with keep_open) — the agent can't retake it.
	agentConv     string
	agentReleased bool
	// agentBusy counts agent tool calls running on the page (lingers briefly after the last one, see agent_page_lease.go).
	agentBusy      int
	agentBusyTimer *time.Timer
	// agentOpSem runs the agent's calls on one page one at a time, in arrival order (created lazily, capacity 1).
	agentOpSem chan struct{}
	// agentAwaitHandback: a call gave up waiting while the user had control; handing back wakes the agent.
	agentAwaitHandback bool
	// Diff baseline of the agent's accessibility snapshots (line key -> line) for document axDiffGen.
	axDiffBase map[string]string
	axDiffGen  uint64
	// Recent console messages and uncaught exceptions (vantaloom_browser_console).
	console []consoleEntry
}

func (p *pageSession) initConcurrencyGuards() {
	if p.inspectSem == nil {
		p.inspectSem = make(chan struct{}, 2)
	}
}

func (p *pageSession) trackTempUploadDir(dir string) {
	if dir == "" {
		return
	}
	p.mu.Lock()
	p.tempUploadDirs = append(p.tempUploadDirs, dir)
	p.mu.Unlock()
}

func (p *pageSession) cleanupTempUploads() {
	p.mu.Lock()
	dirs := p.tempUploadDirs
	p.tempUploadDirs = nil
	p.mu.Unlock()
	for _, d := range dirs {
		_ = os.RemoveAll(d)
	}
}

func (p *pageSession) stopTimersAndResources(h *Handler) {
	h.stopLoadingProgressTicker(p)
	p.mu.Lock()
	if p.settleTimer != nil {
		p.settleTimer.Stop()
		p.settleTimer = nil
	}
	if p.loadCapTimer != nil {
		p.loadCapTimer.Stop()
		p.loadCapTimer = nil
	}
	p.closeScreencastLocked()
	dirs := p.tempUploadDirs
	p.tempUploadDirs = nil
	p.mu.Unlock()
	for _, d := range dirs {
		_ = os.RemoveAll(d)
	}
}

func (p *pageSession) cloneProtoLocked() *browserv1.BrowserPageInfo {
	pops := make([]*browserv1.BrowserPopupItem, 0, len(p.popups))
	for _, pp := range p.popups {
		pops = append(pops, clonePopupItem(pp.item))
	}
	return &browserv1.BrowserPageInfo{
		Id:             p.id,
		NodeId:         "local",
		ConversationId: p.conversationID,
		Url:            p.url,
		Title:          p.title,
		Favicon:        p.favicon,
		Loading:        p.loading,
		Progress:       p.progress,
		CanGoBack:      p.canGoBack,
		CanGoForward:   p.canGoForward,
		Security:       p.security,
		Zoom:           p.zoom,
		Control:        p.control,
		AgentName:      p.agentName,
		Profile:        p.profile,
		Crashed:        p.crashed,
		CrashReason:    p.crashReason,
		OpenerId:       p.openerID,
		Popups:         pops,
		Revision:       p.revision,
		AgentBusy:      p.agentBusy > 0 && p.control == browserv1.BrowserControlOwner_BROWSER_CONTROL_OWNER_AGENT,
	}
}

func clonePopupItem(in *browserv1.BrowserPopupItem) *browserv1.BrowserPopupItem {
	if in == nil {
		return nil
	}
	return in.CloneVT()
}

func (h *Handler) getPage(pageID string) (*pageSession, error) {
	h.mu.RLock()
	ps := h.pages[pageID]
	h.mu.RUnlock()
	if ps == nil {
		return nil, connect.NewError(connect.CodeNotFound, fmt.Errorf("page not found: %s", pageID))
	}
	return ps, nil
}

func isTargetAlreadyGoneErr(err error) bool {
	if err == nil {
		return false
	}
	var rpcErr *cdp.RPCError
	if errors.As(err, &rpcErr) {
		msg := strings.ToLower(rpcErr.Message)
		if strings.Contains(msg, "no target with given id") ||
			strings.Contains(msg, "target not found") ||
			strings.Contains(msg, "session with given id not found") {
			return true
		}
	}
	return false
}

func (h *Handler) OpenBrowserPage(
	ctx context.Context,
	req *connect.Request[browserv1.OpenBrowserPageRequest],
) (*connect.Response[browserv1.OpenBrowserPageResponse], error) {
	msg := req.Msg
	prof := msg.GetProfile()
	if prof == browserv1.BrowserProfileMode_BROWSER_PROFILE_MODE_UNSPECIFIED {
		prof = browserv1.BrowserProfileMode_BROWSER_PROFILE_MODE_PERSONAL
	}
	convID := strings.TrimSpace(msg.GetConversationId())
	if prof == browserv1.BrowserProfileMode_BROWSER_PROFILE_MODE_ISOLATED && convID == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("conversation_id is required for isolated profile"))
	}

	initURL := strings.TrimSpace(msg.GetUrl())
	if initURL != "" {
		validated, err := validateNavigationURL(initURL)
		if err != nil {
			return nil, toConnectError(err)
		}
		initURL = validated
	}

	vw, vh, vdpr := uint32(800), uint32(600), 1.0
	if vp := msg.GetViewport(); vp != nil {
		if vp.GetWidth() > 0 {
			vw = vp.GetWidth()
		}
		if vp.GetHeight() > 0 {
			vh = vp.GetHeight()
		}
		if vp.GetDpr() > 0 {
			vdpr = vp.GetDpr()
		}
	}
	if _, err := newDeviceMetrics(vw, vh, vdpr); err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, err)
	}

	h.mu.Lock()
	pageID := strings.TrimSpace(msg.GetClientPageId())
	if pageID == "" {
		pageID = h.nextPageIDLocked("page")
	}
	if existing, ok := h.pages[pageID]; ok {
		existing.mu.Lock()
		info := existing.cloneProtoLocked()
		existing.mu.Unlock()
		h.mu.Unlock()
		return connect.NewResponse(&browserv1.OpenBrowserPageResponse{Page: info}), nil
	}

	ps := &pageSession{
		id:             pageID,
		conversationID: convID,
		openerID:       msg.GetOpenerId(),
		profile:        prof,
		url:            initURL,
		loading:        initURL != "",
		progress:       0,
		security:       classifyURLSecurity(initURL),
		zoom:           1,
		control:        browserv1.BrowserControlOwner_BROWSER_CONTROL_OWNER_IDLE,
		viewportWidth:  vw,
		viewportHeight: vh,
		viewportDPR:    vdpr,
		visible:        true,
		startedBlank:   true,
		revision:       1,
	}
	if msg.GetViewport() != nil {
		ps.visible = msg.GetVisible()
	}
	h.pages[pageID] = ps
	h.pageOrder = append(h.pageOrder, pageID)
	h.cancelIdleShutdownLocked()
	ps.mu.Lock()
	info := ps.cloneProtoLocked()
	ps.mu.Unlock()
	h.mu.Unlock()

	h.broadcast(&browserv1.StreamBrowserEventsResponse{
		Kind: browserv1.BrowserEventKind_BROWSER_EVENT_KIND_PAGE_OPENED,
		Page: info,
	})

	if initURL != "" {
		if err := h.ensurePageTargetAndNavigate(ctx, ps, initURL); err != nil {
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
			h.broadcast(&browserv1.StreamBrowserEventsResponse{
				Kind:         browserv1.BrowserEventKind_BROWSER_EVENT_KIND_PAGE_CLOSED,
				ClosedPageId: pageID,
			})
			return nil, toConnectError(err)
		}
		ps.mu.Lock()
		info = ps.cloneProtoLocked()
		ps.mu.Unlock()
	}
	return connect.NewResponse(&browserv1.OpenBrowserPageResponse{Page: info}), nil
}

func (h *Handler) CloseBrowserPage(
	ctx context.Context,
	req *connect.Request[browserv1.CloseBrowserPageRequest],
) (*connect.Response[browserv1.CloseBrowserPageResponse], error) {
	pageID := req.Msg.GetPageId()
	h.mu.Lock()
	ps, ok := h.pages[pageID]
	if !ok {
		h.mu.Unlock()
		return connect.NewResponse(&browserv1.CloseBrowserPageResponse{Closed: true}), nil
	}
	ps.mu.Lock()
	if !req.Msg.GetForce() &&
		(ps.control == browserv1.BrowserControlOwner_BROWSER_CONTROL_OWNER_AGENT ||
			ps.control == browserv1.BrowserControlOwner_BROWSER_CONTROL_OWNER_HUMAN) {
		agent := ps.agentName
		if agent == "" {
			agent = "Agent"
		}
		ps.mu.Unlock()
		h.mu.Unlock()
		return nil, connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf("%s 正在接管该网页，请先取消接管再关闭", agent))
	}
	sid, tid := ps.sessionID, ps.targetID
	ps.mu.Unlock()

	delete(h.pages, pageID)
	h.pageOrder = slices.DeleteFunc(h.pageOrder, func(id string) bool { return id == pageID })
	if sid != "" {
		delete(h.bySessionID, sid)
	}
	if tid != "" {
		delete(h.byTargetID, tid)
	}
	br := h.browser
	h.scheduleIdleShutdownIfEmptyLocked()
	h.mu.Unlock()

	ps.stopTimersAndResources(h)
	h.removePersistedLease(pageID)
	h.agentForgetPage(pageID)

	var closeErr error
	if br != nil && tid != "" {
		if err := br.Call(ctx, "", "Target.closeTarget", map[string]any{"targetId": tid}, nil); err != nil && !isTargetAlreadyGoneErr(err) {
			closeErr = err
		}
	}

	h.broadcast(&browserv1.StreamBrowserEventsResponse{
		Kind:         browserv1.BrowserEventKind_BROWSER_EVENT_KIND_PAGE_CLOSED,
		ClosedPageId: pageID,
	})
	if closeErr != nil {
		return nil, toConnectError(closeErr)
	}
	return connect.NewResponse(&browserv1.CloseBrowserPageResponse{Closed: true}), nil
}

func pageNodeTag(nodeID string) string {
	n := strings.ToLower(strings.TrimSpace(nodeID))
	if n == "" || n == "local" {
		return ""
	}
	trimmed := strings.TrimPrefix(n, "node-")
	var buf [6]byte
	k := 0
	for i := 0; i < len(trimmed) && k < len(buf); i++ {
		ch := trimmed[i]
		if (ch >= '0' && ch <= '9') || (ch >= 'a' && ch <= 'z') {
			buf[k] = ch
			k++
		}
	}
	if k == 0 {
		return ""
	}
	return string(buf[:k])
}

func (h *Handler) nextPageIDLocked(prefix string) string {
	h.pageSeq++
	if tag := pageNodeTag(h.env.EffectiveNodeID()); tag != "" {
		return fmt.Sprintf("%s-%s-%d", prefix, tag, h.pageSeq)
	}
	return fmt.Sprintf("%s-%d", prefix, h.pageSeq)
}

package service

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"connectrpc.com/connect"

	"vantaloom.dev/plugins/browser/cdp"
	"vantaloom.dev/plugins/browser/locator"
	commonv1 "vantaloom.dev/proto/gen/vantaloom/common/v1"
	"vantaloom.dev/proto/gen/vantaloom/harness/v1/harnessv1connect"
	"vantaloom.dev/proto/gen/vantaloom/plugins/acp_host/v1/acp_hostv1connect"
	browserv1 "vantaloom.dev/proto/gen/vantaloom/plugins/browser/v1"
	"vantaloom.dev/proto/gen/vantaloom/plugins/browser/v1/browserv1connect"
	"vantaloom.dev/proto/gen/vantaloom/plugins/conversations/v1/conversationsv1connect"
	dlv1 "vantaloom.dev/proto/gen/vantaloom/plugins/downloads/v1"
	"vantaloom.dev/proto/gen/vantaloom/plugins/downloads/v1/downloadsv1connect"
	npv1 "vantaloom.dev/proto/gen/vantaloom/plugins/network_proxy/v1"
	"vantaloom.dev/proto/gen/vantaloom/plugins/network_proxy/v1/network_proxyv1connect"
	"vantaloom.dev/sdk/go/convlife"
	"vantaloom.dev/sdk/go/plugin"
)

// Options configures the BrowserService handler.
type Options struct {
	Env              plugin.RuntimeEnv
	DataDir          string
	IdleShutdownTime time.Duration
}

type downloadEntry struct {
	info *browserv1.BrowserDownloadInfo
}

type pendingWindowOpen struct {
	openerPageID string
	url          string
	at           time.Time
}

// Handler implements `browserv1connect.BrowserServiceHandler`.
type Handler struct {
	browserv1connect.UnimplementedBrowserServiceHandler

	rootCtx      context.Context
	rootCancel   context.CancelFunc
	env          plugin.RuntimeEnv
	releaseLease func()
	dataDir      string
	idleDur      time.Duration
	stores       *persistentStores

	mu              sync.RWMutex
	launchMu        sync.Mutex
	browser         *cdp.Browser
	resolvedKernel  *locator.ResolvedKernel
	kernelInfo      *browserv1.BrowserKernelInfo
	dlCancel        context.CancelFunc
	idleTimer       *time.Timer
	isolatedCtxByCv map[string]string // conversationId -> browserContextId
	browsingOwners  sync.Map          // conversationId -> the conversation whose browsing data it uses (browsing_owner.go)

	pages           map[string]*pageSession
	pageOrder       []string
	bySessionID     map[string]*pageSession
	byTargetID      map[string]*pageSession
	createTargetMu  sync.RWMutex
	ignoredTargets  map[string]struct{}
	recentWinOpens  []pendingWindowOpen
	lastInputPageID string
	lastInputAt     time.Time
	pageSeq         uint64
	shareSeq        uint64
	uploadSeq       atomic.Uint64

	downloads     map[string]*downloadEntry // guid -> entry
	downloadOrder []string

	subMu   sync.RWMutex
	nextSub uint64
	subs    map[uint64]chan *browserv1.StreamBrowserEventsResponse
	revSeq  atomic.Uint64

	globalInspectSem chan struct{}
	activeP0Inputs   atomic.Int64
	lastP0InputNs    atomic.Int64
	// pinFullPicture keeps every page's picture at rung 0 (tests compare against it).
	pinFullPicture atomic.Bool

	// Agent browser tools (agent_*.go).
	acpHost    acp_hostv1connect.AcpHostServiceClient            // nil without the kernel (tests)
	convClient conversationsv1connect.ConversationsServiceClient // nil without the kernel (tests)
	// harness: the approval gate (CheckActionGrant) for what the agent needs the user's consent for (H5); nil in tests.
	harness      harnessv1connect.HarnessServiceClient
	downloadsCli downloadsv1connect.DownloadsServiceClient
	proxyCli     network_proxyv1connect.NetworkProxyServiceClient
	agent        agentState
}

// NewHandler creates a BrowserService handler rooted at `opts.DataDir`.
func NewHandler(parentCtx context.Context, opts Options) (*Handler, error) {
	if opts.IdleShutdownTime <= 0 {
		opts.IdleShutdownTime = 5 * time.Minute
	}
	stores, err := openStores(opts.DataDir)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(parentCtx)
	h := &Handler{
		rootCtx:          ctx,
		rootCancel:       cancel,
		env:              opts.Env,
		dataDir:          opts.DataDir,
		idleDur:          opts.IdleShutdownTime,
		stores:           stores,
		kernelInfo:       &browserv1.BrowserKernelInfo{Phase: browserv1.BrowserKernelPhase_BROWSER_KERNEL_PHASE_UNKNOWN},
		isolatedCtxByCv:  make(map[string]string),
		pages:            make(map[string]*pageSession),
		bySessionID:      make(map[string]*pageSession),
		byTargetID:       make(map[string]*pageSession),
		ignoredTargets:   make(map[string]struct{}),
		downloads:        make(map[string]*downloadEntry),
		subs:             make(map[uint64]chan *browserv1.StreamBrowserEventsResponse),
		globalInspectSem: make(chan struct{}, 2),
		agent:            newAgentState(),
	}
	if opts.Env.KernelURL != "" {
		h.acpHost = acp_hostv1connect.NewAcpHostServiceClient(opts.Env.CapabilityClient("acp-host"), opts.Env.KernelURL)
		h.convClient = conversationsv1connect.NewConversationsServiceClient(opts.Env.CapabilityClient("conversations"), opts.Env.KernelURL)
		h.harness = harnessv1connect.NewHarnessServiceClient(opts.Env.CapabilityClient("harness"), opts.Env.KernelURL)
		h.downloadsCli = downloadsv1connect.NewDownloadsServiceClient(opts.Env.CapabilityClient("downloads.manager"), opts.Env.KernelURL)
		h.proxyCli = network_proxyv1connect.NewNetworkProxyServiceClient(opts.Env.CapabilityClient("network.proxy"), opts.Env.KernelURL)
	}
	h.noticeLeftoverLeases()
	if h.convClient != nil {
		// A deleted conversation's browsing data goes with it (conversation_forget.go).
		go convlife.Follow(ctx, "browser", h.convClient, h.dropDeletedConversations, h.forgetConversation)
	}

	stInit, _ := stores.settings.Get()
	go func() {
		pCtx, pCancel := context.WithTimeout(ctx, 12*time.Second)
		defer pCancel()
		if rk, dErr := locator.Discover(pCtx, opts.DataDir, strings.TrimSpace(stInit.CustomExecutablePath)); dErr == nil && rk != nil {
			h.mu.Lock()
			if h.kernelInfo.Phase == browserv1.BrowserKernelPhase_BROWSER_KERNEL_PHASE_UNKNOWN {
				h.resolvedKernel = rk
				h.kernelInfo = &browserv1.BrowserKernelInfo{
					Phase:   browserv1.BrowserKernelPhase_BROWSER_KERNEL_PHASE_READY,
					Product: rk.Product,
					Version: rk.Version,
					Source:  rk.Source,
				}
				ki := cloneKernelInfo(h.kernelInfo)
				h.mu.Unlock()
				h.broadcast(&browserv1.StreamBrowserEventsResponse{
					Kind:   browserv1.BrowserEventKind_BROWSER_EVENT_KIND_KERNEL_UPDATED,
					Kernel: ki,
				})
				return
			}
			h.mu.Unlock()
		} else if dErr != nil {
			var mErr *locator.MissingLibsError
			if errors.As(dErr, &mErr) {
				h.setKernelState(&browserv1.BrowserKernelInfo{
					Phase:            browserv1.BrowserKernelPhase_BROWSER_KERNEL_PHASE_MISSING_LIBS,
					MissingLibraries: mErr.Libraries,
					InstallCommand:   mErr.Command,
				})
			}
		}
	}()

	return h, nil
}

// Close shuts down any running Chromium process, cleans up page workers/temp files, and releases subscribers.
func (h *Handler) Close() {
	h.rootCancel()
	h.mu.Lock()
	if h.releaseLease != nil {
		h.releaseLease()
		h.releaseLease = nil
	}
	if h.dlCancel != nil {
		h.dlCancel()
		h.dlCancel = nil
	}
	if h.idleTimer != nil {
		h.idleTimer.Stop()
		h.idleTimer = nil
	}
	pagesSnap := make([]*pageSession, 0, len(h.pages))
	for _, ps := range h.pages {
		pagesSnap = append(pagesSnap, ps)
	}
	br := h.browser
	h.browser = nil
	h.mu.Unlock()

	for _, ps := range pagesSnap {
		ps.stopTimersAndResources(h)
	}
	if br != nil {
		_ = br.Close()
	}

	h.subMu.Lock()
	for id, ch := range h.subs {
		delete(h.subs, id)
		close(ch)
	}
	h.subMu.Unlock()
}

// BrowserPID returns the active headless Chromium root PID (0 when sleeping/stopped).
func (h *Handler) BrowserPID() int {
	h.mu.RLock()
	br := h.browser
	h.mu.RUnlock()
	if br == nil {
		return 0
	}
	return br.PID()
}

func toConnectError(err error) error {
	if err == nil {
		return nil
	}
	var cErr *connect.Error
	if errors.As(err, &cErr) {
		return err
	}
	if errors.Is(err, context.Canceled) {
		return connect.NewError(connect.CodeCanceled, err)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return connect.NewError(connect.CodeDeadlineExceeded, err)
	}
	return connect.NewError(connect.CodeInternal, err)
}

func cloneKernelInfo(in *browserv1.BrowserKernelInfo) *browserv1.BrowserKernelInfo {
	if in == nil {
		return &browserv1.BrowserKernelInfo{Phase: browserv1.BrowserKernelPhase_BROWSER_KERNEL_PHASE_UNKNOWN}
	}
	return in.CloneVT()
}

func (h *Handler) setKernelState(next *browserv1.BrowserKernelInfo) {
	h.mu.Lock()
	h.kernelInfo = cloneKernelInfo(next)
	ki := cloneKernelInfo(h.kernelInfo)
	h.mu.Unlock()
	h.broadcast(&browserv1.StreamBrowserEventsResponse{
		Kind:   browserv1.BrowserEventKind_BROWSER_EVENT_KIND_KERNEL_UPDATED,
		Kernel: ki,
	})
}

func (h *Handler) cancelIdleShutdownLocked() {
	if len(h.pages) > 0 && h.releaseLease == nil {
		h.releaseLease = h.env.AcquireLease("browser.active-pages")
	}
	if h.idleTimer != nil {
		h.idleTimer.Stop()
		h.idleTimer = nil
	}
}

func (h *Handler) scheduleIdleShutdownIfEmptyLocked() {
	if len(h.pages) == 0 && h.releaseLease != nil {
		h.releaseLease()
		h.releaseLease = nil
	}
	if len(h.pages) > 0 || h.browser == nil {
		return
	}
	if h.idleTimer != nil {
		h.idleTimer.Stop()
	}
	h.idleTimer = time.AfterFunc(h.idleDur, func() {
		h.mu.Lock()
		if len(h.pages) > 0 || h.browser == nil {
			h.mu.Unlock()
			return
		}
		br := h.browser
		h.browser = nil
		h.isolatedCtxByCv = make(map[string]string)
		h.bySessionID = make(map[string]*pageSession)
		h.byTargetID = make(map[string]*pageSession)
		h.ignoredTargets = make(map[string]struct{})
		h.recentWinOpens = nil
		h.mu.Unlock()
		_ = br.Close()
	})
}

func (h *Handler) reportKernelError(err error) error {
	var mErr *locator.MissingLibsError
	if errors.As(err, &mErr) {
		h.setKernelState(&browserv1.BrowserKernelInfo{
			Phase:            browserv1.BrowserKernelPhase_BROWSER_KERNEL_PHASE_MISSING_LIBS,
			MissingLibraries: mErr.Libraries,
			InstallCommand:   mErr.Command,
		})
		return mErr
	}
	msg := err.Error()
	if errors.Is(err, context.Canceled) {
		msg = "下载取消了"
	}
	h.setKernelState(&browserv1.BrowserKernelInfo{
		Phase:        browserv1.BrowserKernelPhase_BROWSER_KERNEL_PHASE_FAILED,
		ErrorMessage: msg,
	})
	return err
}

func (h *Handler) ensureKernelResolved(ctx context.Context, customPath string) (*locator.ResolvedKernel, error) {
	h.mu.RLock()
	existing := h.resolvedKernel
	h.mu.RUnlock()
	if existing != nil && customPath == "" {
		if _, err := os.Stat(existing.Executable); err == nil {
			return existing, nil
		}
	}

	rk, err := locator.Discover(ctx, h.dataDir, customPath)
	if err != nil {
		return nil, h.reportKernelError(err)
	}
	if rk != nil {
		h.mu.Lock()
		h.resolvedKernel = rk
		h.mu.Unlock()
		h.setKernelState(&browserv1.BrowserKernelInfo{
			Phase:   browserv1.BrowserKernelPhase_BROWSER_KERNEL_PHASE_READY,
			Product: rk.Product,
			Version: rk.Version,
			Source:  rk.Source,
		})
		return rk, nil
	}

	dlCtx, dlCancel := context.WithCancel(h.rootCtx)
	h.mu.Lock()
	if h.dlCancel != nil {
		h.dlCancel()
	}
	h.dlCancel = dlCancel
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		h.dlCancel = nil
		h.mu.Unlock()
		dlCancel()
	}()

	dlOpts, cleanupDl := h.buildCfTDownloadOptions(dlCtx)
	defer cleanupDl()
	dlKernel, err := locator.DownloadChromeForTestingWithOptions(dlCtx, h.dataDir, dlOpts, func(prog locator.DownloadProgress) {
		h.setKernelState(&browserv1.BrowserKernelInfo{
			Phase:          browserv1.BrowserKernelPhase_BROWSER_KERNEL_PHASE_DOWNLOADING,
			Product:        prog.Product,
			Version:        prog.Version,
			Source:         browserv1.BrowserKernelSource_BROWSER_KERNEL_SOURCE_DOWNLOADED,
			ReceivedBytes:  prog.ReceivedBytes,
			TotalBytes:     prog.TotalBytes,
			BytesPerSecond: prog.BytesPerSecond,
			DownloadSource: prog.SourceLabel,
		})
	})
	if err != nil {
		return nil, h.reportKernelError(err)
	}

	h.mu.Lock()
	h.resolvedKernel = dlKernel
	h.mu.Unlock()
	h.setKernelState(&browserv1.BrowserKernelInfo{
		Phase:   browserv1.BrowserKernelPhase_BROWSER_KERNEL_PHASE_READY,
		Product: dlKernel.Product,
		Version: dlKernel.Version,
		Source:  dlKernel.Source,
	})
	return dlKernel, nil
}

func (h *Handler) buildCfTDownloadOptions(ctx context.Context) (locator.DownloadOptions, func()) {
	var opts locator.DownloadOptions
	cleanup := func() {}
	if h.proxyCli != nil {
		pCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		res, err := h.proxyCli.ResolveLocalProxyEndpoint(pCtx, connect.NewRequest(&npv1.ResolveLocalProxyEndpointRequest{
			Target:  &commonv1.NodeTarget{NodeId: h.env.EffectiveNodeID()},
			ProxyId: "default",
		}))
		cancel()
		if err == nil && !res.Msg.GetDirect() && strings.TrimSpace(res.Msg.GetHttpProxyUrl()) != "" {
			if pu, pErr := url.Parse(strings.TrimSpace(res.Msg.GetHttpProxyUrl())); pErr == nil && pu.Host != "" {
				tr := http.DefaultTransport.(*http.Transport).Clone()
				tr.Proxy = http.ProxyURL(pu)
				cli := &http.Client{Transport: tr, Timeout: 15 * time.Second}
				opts.MetadataClient = cli
				cleanup = cli.CloseIdleConnections
			}
		}
	}
	if h.downloadsCli != nil {
		opts.DownloadFile = func(dlCtx context.Context, urlStr, dstPath string, report func(rec, tot, speed uint64)) error {
			startRes, err := h.downloadsCli.StartDownload(dlCtx, connect.NewRequest(&dlv1.StartDownloadRequest{
				Meta:     &commonv1.CommandMeta{TargetNodeId: h.env.EffectiveNodeID()},
				Url:      urlStr,
				Filename: filepath.Base(dstPath),
				DestDir:  filepath.Dir(dstPath),
				ProxyId:  "default",
				Origin: &dlv1.DownloadCallerOrigin{
					CallerPluginId:   "builtin.browser-sessions",
					CallerPluginName: "浏览器会话",
					ArtifactKey:      "cft:" + urlStr,
				},
			}))
			if err != nil {
				return err
			}
			task := startRes.Msg.GetTask()
			if task == nil || task.Id == "" {
				return errors.New("downloads service returned empty task")
			}
			check := func(t *dlv1.DownloadTask) (bool, error) {
				if report != nil {
					report(uint64(max(int64(0), t.DownloadedBytes)), uint64(max(int64(0), t.TotalBytes)), uint64(max(int64(0), t.SpeedBytesPerSec)))
				}
				switch t.Status {
				case dlv1.DownloadTaskStatus_DOWNLOAD_TASK_STATUS_COMPLETED:
					dest := strings.TrimSpace(t.DestPath)
					if dest != "" && filepath.Clean(dest) != filepath.Clean(dstPath) {
						if rErr := os.Rename(dest, dstPath); rErr != nil {
							return true, rErr
						}
					}
					return true, nil
				case dlv1.DownloadTaskStatus_DOWNLOAD_TASK_STATUS_FAILED:
					return true, fmt.Errorf("Chrome for Testing download failed: %s", strings.TrimSpace(t.ErrorMessage))
				case dlv1.DownloadTaskStatus_DOWNLOAD_TASK_STATUS_CANCELLED:
					return true, errors.New("Chrome for Testing download cancelled")
				default:
					return false, nil
				}
			}
			if done, err := check(task); done {
				return err
			}
			stream, err := h.downloadsCli.WatchDownloads(dlCtx, connect.NewRequest(&dlv1.WatchDownloadsRequest{
				Target: &commonv1.NodeTarget{NodeId: h.env.EffectiveNodeID()},
			}))
			if err != nil {
				return err
			}
			defer stream.Close()
			for stream.Receive() {
				for _, t := range stream.Msg().GetTasks() {
					if t.GetId() != task.Id {
						continue
					}
					if done, err := check(t); done {
						return err
					}
				}
			}
			if sErr := stream.Err(); sErr != nil {
				return sErr
			}
			return errors.New("downloads stream closed before Chrome for Testing completed")
		}
	}
	return opts, cleanup
}

func (h *Handler) activeBrowserLocked() *cdp.Browser {
	if h.browser == nil {
		return nil
	}
	select {
	case <-h.browser.Closed():
		return nil
	default:
		return h.browser
	}
}

func (h *Handler) ensureBrowserRunning(ctx context.Context) (*cdp.Browser, error) {
	h.mu.RLock()
	if br := h.activeBrowserLocked(); br != nil {
		h.mu.RUnlock()
		return br, nil
	}
	h.mu.RUnlock()

	h.launchMu.Lock()
	defer h.launchMu.Unlock()

	h.mu.RLock()
	if br := h.activeBrowserLocked(); br != nil {
		h.mu.RUnlock()
		return br, nil
	}
	h.mu.RUnlock()

	stCfg, _ := h.stores.settings.Get()
	rk, err := h.ensureKernelResolved(ctx, strings.TrimSpace(stCfg.CustomExecutablePath))
	if err != nil {
		return nil, err
	}

	h.mu.RLock()
	alreadyReady := h.kernelInfo.GetPhase() == browserv1.BrowserKernelPhase_BROWSER_KERNEL_PHASE_READY
	h.mu.RUnlock()
	if !alreadyReady {
		h.setKernelState(&browserv1.BrowserKernelInfo{
			Phase:   browserv1.BrowserKernelPhase_BROWSER_KERNEL_PHASE_STARTING,
			Product: rk.Product,
			Version: rk.Version,
			Source:  rk.Source,
		})
	}

	dlDir := strings.TrimSpace(stCfg.DownloadDir)
	if dlDir == "" {
		dlDir = defaultDownloadDir(h.dataDir)
	}
	extraFlags := slices.Clone(stCfg.ExtraFlags)
	if loc := strings.TrimSpace(stCfg.Locale); loc != "" {
		extraFlags = append(extraFlags, "--lang="+loc)
	}
	br, err := cdp.Launch(ctx, cdp.LaunchOptions{
		Executable:  rk.Executable,
		UserDataDir: filepath.Join(h.dataDir, "browser", "profile"),
		DownloadDir: dlDir,
		ExtraFlags:  extraFlags,
	})
	if err != nil {
		return nil, h.reportKernelError(err)
	}

	var initTargets struct {
		TargetInfos []struct {
			TargetID string `json:"targetId"`
		} `json:"targetInfos"`
	}
	ignored := make(map[string]struct{})
	if br.Call(ctx, "", "Target.getTargets", nil, &initTargets) == nil {
		for _, ti := range initTargets.TargetInfos {
			if ti.TargetID != "" {
				ignored[ti.TargetID] = struct{}{}
			}
		}
	}

	h.mu.Lock()
	h.browser = br
	h.isolatedCtxByCv = make(map[string]string)
	h.ignoredTargets = ignored
	h.recentWinOpens = nil
	h.cancelIdleShutdownLocked()
	h.scheduleIdleShutdownIfEmptyLocked() // the page it was started for may not come about
	h.mu.Unlock()

	br.Subscribe(func(ev cdp.Event) { h.handleCDPEvent(br, ev) })
	h.setKernelState(&browserv1.BrowserKernelInfo{
		Phase:   browserv1.BrowserKernelPhase_BROWSER_KERNEL_PHASE_READY,
		Product: rk.Product,
		Version: rk.Version,
		Source:  rk.Source,
	})

	go func(watched *cdp.Browser) {
		<-watched.Closed()
		h.onBrowserProcessExited(watched)
	}(br)
	return br, nil
}

func (h *Handler) PrepareBrowserKernel(_ context.Context, req *connect.Request[browserv1.PrepareBrowserKernelRequest]) (*connect.Response[browserv1.PrepareBrowserKernelResponse], error) {
	custom := strings.TrimSpace(req.Msg.GetCustomExecutablePath())
	go func() {
		bgCtx, cancel := context.WithTimeout(h.rootCtx, 10*time.Minute)
		defer cancel()
		_, _ = h.ensureKernelResolved(bgCtx, custom)
	}()
	h.mu.RLock()
	ki := cloneKernelInfo(h.kernelInfo)
	h.mu.RUnlock()
	return connect.NewResponse(&browserv1.PrepareBrowserKernelResponse{Kernel: ki}), nil
}

func (h *Handler) CancelBrowserKernelDownload(_ context.Context, _ *connect.Request[browserv1.CancelBrowserKernelDownloadRequest]) (*connect.Response[browserv1.CancelBrowserKernelDownloadResponse], error) {
	h.mu.Lock()
	cancel := h.dlCancel
	h.dlCancel = nil
	h.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	h.setKernelState(&browserv1.BrowserKernelInfo{
		Phase:        browserv1.BrowserKernelPhase_BROWSER_KERNEL_PHASE_FAILED,
		ErrorMessage: "下载取消了",
	})
	h.mu.RLock()
	ki := cloneKernelInfo(h.kernelInfo)
	h.mu.RUnlock()
	return connect.NewResponse(&browserv1.CancelBrowserKernelDownloadResponse{Kernel: ki}), nil
}

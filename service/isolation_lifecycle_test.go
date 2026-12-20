package service

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"
	"golang.org/x/net/websocket"

	"vantaloom.dev/plugins/browser/cdp"
	browserv1 "vantaloom.dev/proto/gen/vantaloom/plugins/browser/v1"
)

type mockCDPRequest struct {
	ID        uint64          `json:"id"`
	SessionID string          `json:"sessionId,omitempty"`
	Method    string          `json:"method"`
	Params    json.RawMessage `json:"params,omitempty"`
}

type mockCDPServer struct {
	srv *httptest.Server
	br  *cdp.Browser
}

func startMockCDP(t *testing.T, onCall func(req mockCDPRequest) (any, *cdp.RPCError)) *mockCDPServer {
	t.Helper()
	srv := httptest.NewServer(websocket.Handler(func(ws *websocket.Conn) {
		for {
			var raw string
			if err := websocket.Message.Receive(ws, &raw); err != nil {
				return
			}
			var req mockCDPRequest
			if err := json.Unmarshal([]byte(raw), &req); err != nil || req.ID == 0 {
				continue
			}
			res, rpcErr := onCall(req)
			reply := map[string]any{"id": req.ID}
			if req.SessionID != "" {
				reply["sessionId"] = req.SessionID
			}
			if rpcErr != nil {
				reply["error"] = rpcErr
			} else if res != nil {
				reply["result"] = res
			} else {
				reply["result"] = map[string]any{}
			}
			enc, _ := json.Marshal(reply)
			_ = websocket.Message.Send(ws, string(enc))
		}
	}))
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")
	br, err := cdp.ConnectWS(wsURL)
	if err != nil {
		srv.Close()
		t.Fatalf("ConnectWS: %v", err)
	}
	t.Cleanup(func() {
		_ = br.Close()
		srv.Close()
	})
	return &mockCDPServer{srv: srv, br: br}
}

func newTestUnitHandler(t *testing.T, br *cdp.Browser) *Handler {
	t.Helper()
	dataDir := t.TempDir()
	stores, err := openStores(dataDir)
	if err != nil {
		t.Fatalf("openStores: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	h := &Handler{
		rootCtx:          ctx,
		rootCancel:       cancel,
		dataDir:          dataDir,
		idleDur:          time.Minute,
		stores:           stores,
		browser:          br,
		kernelInfo:       &browserv1.BrowserKernelInfo{Phase: browserv1.BrowserKernelPhase_BROWSER_KERNEL_PHASE_READY},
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
	t.Cleanup(func() { h.Close() })
	return h
}

func TestEmptyConversationIDRejectedWithInvalidArgument(t *testing.T) {
	mock := startMockCDP(t, func(req mockCDPRequest) (any, *cdp.RPCError) {
		t.Fatalf("unexpected CDP call %s for invalid empty conversation_id", req.Method)
		return nil, nil
	})
	h := newTestUnitHandler(t, mock.br)
	ctx := context.Background()

	for _, badConv := range []string{"", "   ", "\t\n"} {
		if _, err := h.ensureIsolatedContext(ctx, mock.br, badConv); connect.CodeOf(err) != connect.CodeInvalidArgument {
			t.Fatalf("ensureIsolatedContext(%q): expected CodeInvalidArgument, got %v", badConv, err)
		}
		_, err := h.OpenBrowserPage(ctx, connect.NewRequest(&browserv1.OpenBrowserPageRequest{
			ClientPageId:   "iso-empty",
			ConversationId: badConv,
			Profile:        browserv1.BrowserProfileMode_BROWSER_PROFILE_MODE_ISOLATED,
		}))
		if connect.CodeOf(err) != connect.CodeInvalidArgument {
			t.Fatalf("OpenBrowserPage(%q): expected CodeInvalidArgument, got %v", badConv, err)
		}
	}

	if _, err := os.Stat(filepath.Join(h.dataDir, "browser", "contexts", "default.json")); !os.IsNotExist(err) {
		t.Fatalf("shared default.json cookie jar must never be created")
	}
}

func TestScreencastWorkerExitAndTempUploadCleanup(t *testing.T) {
	mock := startMockCDP(t, func(req mockCDPRequest) (any, *cdp.RPCError) {
		return map[string]any{}, nil
	})
	h := newTestUnitHandler(t, mock.br)
	ctx := context.Background()

	startTrackedWorker := func(pageID string) (*pageSession, <-chan struct{}, string) {
		uploadDir, _, err := h.writeUploadedFiles([]*browserv1.BrowserUploadFile{
			{Name: "doc.txt", Data: []byte("temp-upload-payload")},
		})
		if err != nil {
			t.Fatalf("writeUploadedFiles: %v", err)
		}
		ps := &pageSession{
			id:             pageID,
			conversationID: "conv-1",
			targetID:       "tid-" + pageID,
			sessionID:      "sid-" + pageID,
			url:            "https://example.com",
			control:        browserv1.BrowserControlOwner_BROWSER_CONTROL_OWNER_IDLE,
		}
		ps.trackTempUploadDir(uploadDir)
		ch := make(chan rawScreencastFrame, 1)
		ps.screencastCh = ch
		ps.screencastCloseOnce = &sync.Once{}

		done := make(chan struct{})
		go func() {
			defer close(done)
			h.runPageScreencastWorker(ps, ch)
		}()

		h.mu.Lock()
		h.pages[pageID] = ps
		h.pageOrder = append(h.pageOrder, pageID)
		h.byTargetID[ps.targetID] = ps
		h.bySessionID[ps.sessionID] = ps
		h.mu.Unlock()
		return ps, done, uploadDir
	}

	psClose, doneClose, dirClose := startTrackedWorker("p-close")
	if _, err := h.CloseBrowserPage(ctx, connect.NewRequest(&browserv1.CloseBrowserPageRequest{PageId: "p-close"})); err != nil {
		t.Fatalf("CloseBrowserPage: %v", err)
	}
	select {
	case <-doneClose:
	case <-time.After(2 * time.Second):
		t.Fatalf("runPageScreencastWorker leaked after CloseBrowserPage")
	}
	psClose.closeScreencast()
	psClose.enqueueScreencastFrame("dGVzdA==")
	if _, err := os.Stat(dirClose); !os.IsNotExist(err) {
		t.Fatalf("expected temp upload dir removed on CloseBrowserPage")
	}

	psCrash, doneCrash, dirCrash := startTrackedWorker("p-crash")
	h.onTargetCrashed(psCrash)
	select {
	case <-doneCrash:
	case <-time.After(2 * time.Second):
		t.Fatalf("runPageScreencastWorker leaked after onTargetCrashed")
	}
	psCrash.closeScreencast()
	psCrash.enqueueScreencastFrame("dGVzdA==")
	if _, err := os.Stat(dirCrash); !os.IsNotExist(err) {
		t.Fatalf("expected temp upload dir removed on onTargetCrashed")
	}
}

func TestPopupAdoptionIsolationAndFailedAttachCleanup(t *testing.T) {
	mock := startMockCDP(t, func(req mockCDPRequest) (any, *cdp.RPCError) {
		if req.Method == "Target.attachToTarget" {
			return nil, &cdp.RPCError{Code: -32000, Message: "target crashed during attach"}
		}
		return map[string]any{}, nil
	})
	h := newTestUnitHandler(t, mock.br)

	convAPage := &pageSession{
		id:               "page-conv-a",
		conversationID:   "conv-a",
		profile:          browserv1.BrowserProfileMode_BROWSER_PROFILE_MODE_ISOLATED,
		browserContextID: "bctx-a",
		targetID:         "tid-a",
		sessionID:        "sid-a",
		url:              "https://a.example.com",
		control:          browserv1.BrowserControlOwner_BROWSER_CONTROL_OWNER_IDLE,
	}
	h.mu.Lock()
	h.isolatedCtxByCv["conv-a"] = "bctx-a"
	h.isolatedCtxByCv["conv-b"] = "bctx-b"
	h.pages[convAPage.id] = convAPage
	h.pageOrder = append(h.pageOrder, convAPage.id)
	h.byTargetID[convAPage.targetID] = convAPage
	h.bySessionID[convAPage.sessionID] = convAPage
	h.mu.Unlock()

	h.adoptPopupTarget(mock.br, "tid-unmatched-b", "", "", "https://b.example.com/pop", "bctx-b")
	h.adoptPopupTarget(mock.br, "tid-unmatched-personal", "", "", "https://p.example.com/pop", "")
	h.mu.RLock()
	if len(h.pages) != 1 || len(h.pageOrder) != 1 || len(h.byTargetID) != 1 {
		h.mu.RUnlock()
		t.Fatalf("cross-conversation popup hijack detected: pages=%d order=%d targets=%d", len(h.pages), len(h.pageOrder), len(h.byTargetID))
	}
	h.mu.RUnlock()

	h.adoptPopupTarget(mock.br, "tid-child-a", "tid-a", "", "https://a.example.com/child", "bctx-a")
	h.mu.RLock()
	_, inTargets := h.byTargetID["tid-child-a"]
	pageCount, orderCount := len(h.pages), len(h.pageOrder)
	h.mu.RUnlock()
	if inTargets || pageCount != 1 || orderCount != 1 {
		t.Fatalf("failed popup attach leaked zombie state: inTargets=%v pages=%d order=%d", inTargets, pageCount, orderCount)
	}
}

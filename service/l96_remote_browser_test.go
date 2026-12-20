package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"connectrpc.com/connect"

	harnessv1 "vantaloom.dev/proto/gen/vantaloom/harness/v1"
	"vantaloom.dev/proto/gen/vantaloom/harness/v1/harnessv1connect"
	browserv1 "vantaloom.dev/proto/gen/vantaloom/plugins/browser/v1"
	"vantaloom.dev/sdk/go/node"
	"vantaloom.dev/sdk/go/plugin"
)

func TestL96GlobalUniquePageIDsAndHomeNodeActionGrantRouting(t *testing.T) {
	hA, err := NewHandler(context.Background(), Options{
		Env:     plugin.RuntimeEnv{NodeID: "node-b50d49a1c2"},
		DataDir: t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer hA.Close()

	hB, err := NewHandler(context.Background(), Options{
		Env:     plugin.RuntimeEnv{NodeID: "node-77ff01ee99"},
		DataDir: t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer hB.Close()

	hA.mu.Lock()
	idA1 := hA.nextPageIDLocked("page")
	popA2 := hA.nextPageIDLocked("page-pop")
	hA.mu.Unlock()

	hB.mu.Lock()
	idB1 := hB.nextPageIDLocked("page")
	popB2 := hB.nextPageIDLocked("page-pop")
	hB.mu.Unlock()

	if idA1 != "page-b50d49-1" || popA2 != "page-pop-b50d49-2" {
		t.Fatalf("unexpected node A page IDs: %q, %q", idA1, popA2)
	}
	if idB1 != "page-77ff01-1" || popB2 != "page-pop-77ff01-2" {
		t.Fatalf("unexpected node B page IDs: %q, %q", idB1, popB2)
	}
	if idA1 == idB1 {
		t.Fatalf("page IDs collided across nodes: %q", idA1)
	}

	// Verify remote Stage 2 browser invocation routes CheckActionGrant back to caller_node_id (home node)
	// with target_node_id = remote browser node!
	var mu sync.Mutex
	var gotTargetHeader string
	var gotReq *harnessv1.CheckActionGrantRequest
	gate := &fakeGate{allow: false}
	mux := http.NewServeMux()
	path, h := harnessv1connect.NewHarnessServiceHandler(gate)
	mux.Handle(path, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotTargetHeader = r.Header.Get(node.HeaderTargetNode)
		mu.Unlock()
		h.ServeHTTP(w, r)
	}))
	srv := httptest.NewServer(mux)
	defer srv.Close()

	hB.harness = harnessv1connect.NewHarnessServiceClient(&http.Client{
		Transport: roundTripTargetHeader{base: http.DefaultTransport},
	}, srv.URL)

	// User-owned page on remote browser node-77ff01ee99:
	hB.pages[idB1] = &pageSession{
		id:             idB1,
		conversationID: "conv-home-1",
		title:          "Internal Dashboard",
		url:            "https://dash.internal/metrics",
		profile:        browserv1.BrowserProfileMode_BROWSER_PROFILE_MODE_ISOLATED,
		control:        browserv1.BrowserControlOwner_BROWSER_CONTROL_OWNER_IDLE,
	}
	hB.pageOrder = []string{idB1}

	toolsB := NewAgentTools(hB)
	res, err := toolsB.InvokeCapabilityTool(context.Background(), connect.NewRequest(&harnessv1.InvokeCapabilityToolRequest{
		ConversationId: "conv-home-1",
		CallerNodeId:   "node-b50d49a1c2",
		TargetNodeId:   "node-77ff01ee99",
		ModeId:         "approval",
		ToolName:       "vantaloom_browser_console",
		ArgumentsJson:  `{"page_id":"` + idB1 + `"}`,
	}))
	if err != nil {
		t.Fatal(err)
	}
	if !res.Msg.GetIsError() {
		t.Fatalf("expected user-page inspect to be declined when home gate denies, got: %s", res.Msg.GetContentText())
	}

	mu.Lock()
	hdr := gotTargetHeader
	mu.Unlock()
	gotReq = gate.last()
	if hdr != "node-b50d49a1c2" {
		t.Fatalf("expected CheckActionGrant routed to home node-b50d49a1c2, got header %q", hdr)
	}
	if gotReq == nil || gotReq.GetMeta().GetTargetNodeId() != "node-b50d49a1c2" || gotReq.GetTargetNodeId() != "node-77ff01ee99" {
		t.Fatalf("unexpected CheckActionGrant request: %+v", gotReq)
	}
}

type roundTripTargetHeader struct {
	base http.RoundTripper
}

func (r roundTripTargetHeader) RoundTrip(req *http.Request) (*http.Response, error) {
	if tNode := node.TargetNodeFrom(req.Context()); tNode != "" && tNode != node.LocalID {
		req = req.Clone(req.Context())
		req.Header.Set(node.HeaderTargetNode, tNode)
	}
	return r.base.RoundTrip(req)
}

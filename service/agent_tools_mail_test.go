package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"

	harnessv1 "vantaloom.dev/proto/gen/vantaloom/harness/v1"
	"vantaloom.dev/proto/gen/vantaloom/harness/v1/harnessv1connect"
	browserv1 "vantaloom.dev/proto/gen/vantaloom/plugins/browser/v1"
)

func waitNotice(t *testing.T, h *Handler, conv, want string) string {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		for _, n := range h.takeAgentNotices(conv) {
			if strings.Contains(n, want) {
				return n
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("no notice containing %q for %s", want, conv)
		}
		time.Sleep(30 * time.Millisecond)
	}
}

// fakeGate is the harness approval gate: it answers CheckActionGrant with `allow` and records what was asked.
type fakeGate struct {
	harnessv1connect.UnimplementedHarnessServiceHandler
	mu    sync.Mutex
	allow bool
	asked []*harnessv1.CheckActionGrantRequest
}

func (g *fakeGate) CheckActionGrant(_ context.Context, req *connect.Request[harnessv1.CheckActionGrantRequest]) (*connect.Response[harnessv1.CheckActionGrantResponse], error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.asked = append(g.asked, req.Msg)
	if !g.allow {
		return connect.NewResponse(&harnessv1.CheckActionGrantResponse{Allowed: false, Reason: "not now"}), nil
	}
	return connect.NewResponse(&harnessv1.CheckActionGrantResponse{Allowed: true}), nil
}

func (g *fakeGate) set(allow bool) {
	g.mu.Lock()
	g.allow = allow
	g.mu.Unlock()
}

func (g *fakeGate) last() *harnessv1.CheckActionGrantRequest {
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.asked) == 0 {
		return nil
	}
	return g.asked[len(g.asked)-1]
}

func withGate(t *testing.T, h *Handler) *fakeGate {
	t.Helper()
	gate := &fakeGate{}
	mux := http.NewServeMux()
	path, handler := harnessv1connect.NewHarnessServiceHandler(gate)
	mux.Handle(path, handler)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	h.harness = harnessv1connect.NewHarnessServiceClient(srv.Client(), srv.URL)
	return gate
}

// H5: the login request goes through the approval gate (with the turn's mode) and waits for the answer; a hand-back
// and a revoked share still reach the agent. Without the host (tests) a wake is kept as a notice.
func TestAgentLoginRequestGoesThroughTheApprovalGate(t *testing.T) {
	h := newTestUnitHandler(t, nil)
	gate := withGate(t, h)
	ps := &pageSession{id: "page-1", conversationID: "c1", agentConv: "c1", url: "https://github.com/x",
		profile: browserv1.BrowserProfileMode_BROWSER_PROFILE_MODE_ISOLATED, control: browserv1.BrowserControlOwner_BROWSER_CONTROL_OWNER_AGENT}
	h.pages["page-1"] = ps
	h.pageOrder = []string{"page-1"}
	h.setAgentLastPage("c1", "page-1")
	ctx := context.Background()

	text, isErr, err := h.agentRequestLogin(ctx, "c1", "acceptEdits", loginArgs{Site: "https://www.github.com/login", Reason: "read the private repo"})
	if err != nil || !isErr || !strings.Contains(text, "did not share their github.com login") || !strings.Contains(text, "not now") {
		t.Fatalf("declined: %v %v %s", err, isErr, text)
	}
	asked := gate.last()
	if asked.GetScopeKey() != grantScopeShareLogin || asked.GetModeId() != "acceptEdits" || !strings.Contains(asked.GetTitle(), "github.com") ||
		!strings.Contains(asked.GetDetail(), "read the private repo") || asked.GetRiskLevel() != harnessv1.CapabilityRiskLevel_CAPABILITY_RISK_LEVEL_EXTERNAL_NETWORK {
		t.Fatalf("grant asked: %+v", asked)
	}
	if cur, _ := h.stores.shares.Get(); len(cur.Shares) != 0 {
		t.Fatal("nothing is shared when the user declines")
	}

	gate.set(true)
	text, isErr, err = h.agentRequestLogin(ctx, "c1", "acceptEdits", loginArgs{Site: "github.com", Reason: "read the private repo"})
	if err != nil || isErr || !strings.Contains(text, "shared their github.com login") {
		t.Fatalf("allowed: %v %v %s", err, isErr, text)
	}
	if shared, _, _ := h.agentRequestLogin(ctx, "c1", "acceptEdits", loginArgs{Site: "github.com", Reason: "x"}); !strings.Contains(shared, "already shared") {
		t.Fatalf("after granting: %s", shared)
	}

	// C44: the user revokes the share → a notice.
	cur, _ := h.stores.shares.Get()
	if _, err := h.RevokeBrowserShare(ctx, connect.NewRequest(&browserv1.RevokeBrowserShareRequest{ShareId: cur.Shares[0].ID})); err != nil {
		t.Fatal(err)
	}
	waitNotice(t, h, "c1", "stopped sharing their github.com login")

	// C21: the agent gave up waiting while the user had the page; handing it back tells the agent.
	ps.mu.Lock()
	ps.control = browserv1.BrowserControlOwner_BROWSER_CONTROL_OWNER_HUMAN
	ps.agentAwaitHandback = true
	ps.mu.Unlock()
	if _, err := h.UpdateBrowserLease(ctx, connect.NewRequest(&browserv1.UpdateBrowserLeaseRequest{PageId: "page-1", Op: browserv1.BrowserLeaseOp_BROWSER_LEASE_OP_HAND_BACK})); err != nil {
		t.Fatal(err)
	}
	waitNotice(t, h, "c1", "handed page page-1")

	// C23: the user takes it back for good.
	if _, err := h.UpdateBrowserLease(ctx, connect.NewRequest(&browserv1.UpdateBrowserLeaseRequest{PageId: "page-1", Op: browserv1.BrowserLeaseOp_BROWSER_LEASE_OP_RELEASE})); err != nil {
		t.Fatal(err)
	}
	ps.mu.Lock()
	released := ps.agentReleased
	ps.mu.Unlock()
	if !released {
		t.Fatal("release must mark the page as no longer the agent's")
	}
}

// H5: a page the user opened in the conversation is the agent's only after the user agrees through the approval
// gate; declined, nothing touches it; taken back, the next use asks again. Pages lists it.
func TestAgentUsesTheUsersPageOnlyAfterTheApprovalGate(t *testing.T) {
	h := newTestUnitHandler(t, nil)
	gate := withGate(t, h)
	user := &pageSession{id: "page-u", conversationID: "c1", url: "https://mail.example.com/inbox", title: "Inbox",
		profile: browserv1.BrowserProfileMode_BROWSER_PROFILE_MODE_ISOLATED, control: browserv1.BrowserControlOwner_BROWSER_CONTROL_OWNER_IDLE}
	other := &pageSession{id: "page-o", conversationID: "c2", url: "https://other.example.com/"}
	h.pages["page-u"], h.pages["page-o"] = user, other
	h.pageOrder = []string{"page-u", "page-o"}
	ctx := context.Background()

	if list := h.agentPagesText("c1"); !strings.Contains(list, "page-u") || !strings.Contains(list, "asks the user first") || strings.Contains(list, "page-o") {
		t.Fatalf("pages: %s", list)
	}

	_, _, isErr := h.runAgentTool(ctx, "c1", "acceptEdits", "vantaloom_browser_console", []byte(`{"page_id":"page-u"}`))
	if !isErr {
		t.Fatal("declined: the call fails")
	}
	asked := gate.last()
	if asked.GetScopeKey() != grantScopeUserPage || asked.GetTitle() != "操作你打开的网页 · Inbox" || asked.GetDetail() != "https://mail.example.com/inbox" || asked.GetModeId() != "acceptEdits" {
		t.Fatalf("grant asked: %+v", asked)
	}
	user.mu.Lock()
	owner := user.agentConv
	user.mu.Unlock()
	if owner != "" {
		t.Fatal("a declined page stays the user's")
	}

	gate.set(true)
	text, _, isErr := h.runAgentTool(ctx, "c1", "acceptEdits", "vantaloom_browser_console", []byte(`{"page_id":"page-u"}`))
	if isErr {
		t.Fatalf("allowed: %s", text)
	}
	user.mu.Lock()
	owner, control := user.agentConv, user.control
	user.mu.Unlock()
	if owner != "c1" || control != browserv1.BrowserControlOwner_BROWSER_CONTROL_OWNER_AGENT {
		t.Fatalf("handed over: conv=%q control=%v", owner, control)
	}
	asks := len(gate.asked)
	_, _, _ = h.runAgentTool(ctx, "c1", "acceptEdits", "vantaloom_browser_console", []byte(`{"page_id":"page-u"}`))
	if len(gate.asked) != asks {
		t.Fatal("a page already handed over is not asked for again")
	}

	// Another conversation's page is not the user's page of this one: no ask, the usual refusal.
	_, _, isErr = h.runAgentTool(ctx, "c1", "acceptEdits", "vantaloom_browser_console", []byte(`{"page_id":"page-o"}`))
	if !isErr || len(gate.asked) != asks {
		t.Fatal("another conversation's page is refused without asking")
	}

	// Taken back: the next use asks again.
	if _, err := h.UpdateBrowserLease(ctx, connect.NewRequest(&browserv1.UpdateBrowserLeaseRequest{PageId: "page-u", Op: browserv1.BrowserLeaseOp_BROWSER_LEASE_OP_RELEASE})); err != nil {
		t.Fatal(err)
	}
	_, _, _ = h.runAgentTool(ctx, "c1", "acceptEdits", "vantaloom_browser_console", []byte(`{"page_id":"page-u"}`))
	if len(gate.asked) != asks+1 {
		t.Fatal("a page taken back asks again")
	}
}

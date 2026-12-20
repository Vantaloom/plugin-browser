package service

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	browserv1 "vantaloom.dev/proto/gen/vantaloom/plugins/browser/v1"
)

func TestAgentToolCatalogIsWellFormed(t *testing.T) {
	seen := map[string]bool{}
	for _, d := range agentToolDescriptors() {
		if !strings.HasPrefix(d.GetName(), "vantaloom_browser_") {
			t.Fatalf("tool %q must be in the vantaloom_browser_ family", d.GetName())
		}
		if seen[d.GetName()] {
			t.Fatalf("duplicate tool %q", d.GetName())
		}
		seen[d.GetName()] = true
		var schema map[string]any
		if err := json.Unmarshal([]byte(d.GetInputSchemaJson()), &schema); err != nil {
			t.Fatalf("%s: schema is not JSON: %v", d.GetName(), err)
		}
		if schema["type"] != "object" {
			t.Fatalf("%s: schema must be an object", d.GetName())
		}
		if d.GetOwnerPluginId() != agentToolsOwner || d.GetDescription() == "" {
			t.Fatalf("%s: owner / description missing", d.GetName())
		}
	}
	if len(seen) != 12 {
		t.Fatalf("expected the 12 tools of the spec, got %d", len(seen))
	}
}

func TestParseKeyCombo(t *testing.T) {
	cases := []struct {
		in        string
		key, code string
		mods      uint32
		text      string
	}{
		{"Enter", "Enter", "Enter", 0, ""},
		{"return", "Enter", "Enter", 0, ""},
		{"ctrl+a", "a", "KeyA", 2, ""},
		{"shift+Tab", "Tab", "Tab", 8, ""},
		{"a", "a", "KeyA", 0, "a"},
		{"shift+a", "a", "KeyA", 8, "A"},
		{"7", "7", "Digit7", 0, "7"},
		{"ArrowDown", "ArrowDown", "ArrowDown", 0, ""},
		{"F5", "F5", "F5", 0, ""},
		{"space", " ", "Space", 0, " "},
		{"ctrl++", "+", "", 2, ""},
	}
	for _, c := range cases {
		pk, err := parseKeyCombo(c.in)
		if err != nil {
			t.Fatalf("%q: %v", c.in, err)
		}
		if pk.key != c.key || pk.code != c.code || pk.modifiers != c.mods || pk.text != c.text {
			t.Fatalf("%q -> %+v", c.in, pk)
		}
	}
	if _, err := parseKeyCombo("hyper+x"); err == nil {
		t.Fatal("unknown modifier must fail")
	}
}

func TestNormalizeAgentURL(t *testing.T) {
	ok := map[string]string{
		"example.com":           "https://example.com",
		"https://a.b/c?d=1":     "https://a.b/c?d=1",
		"localhost:3000/x":      "http://localhost:3000/x",
		"127.0.0.1:8080":        "http://127.0.0.1:8080",
		"about:blank":           "about:blank",
		"http://user.dev/path ": "http://user.dev/path",
	}
	for in, want := range ok {
		got, err := normalizeAgentURL(in)
		if err != nil || got != want {
			t.Fatalf("%q -> %q, %v (want %q)", in, got, err, want)
		}
	}
	for _, bad := range []string{"file:///C:/secret.txt", "chrome://settings", "javascript:alert(1)", "how to bake bread", "", "data:text/html,hi"} {
		if _, err := normalizeAgentURL(bad); err == nil {
			t.Fatalf("%q must be refused", bad)
		}
	}
}

func TestNormalizeSite(t *testing.T) {
	for in, want := range map[string]string{
		"github.com":                 "github.com",
		"https://www.GitHub.com/x/y": "github.com",
		"gist.github.com:443":        "gist.github.com",
		"not a site":                 "",
		"localhost":                  "",
	} {
		if got := normalizeSite(in); got != want {
			t.Fatalf("%q -> %q want %q", in, got, want)
		}
	}
}

// A synthetic accessibility tree: main > [heading, list of 12 items (one "Needle"), form > textbox + button].
func syntheticAXTree() *axTree {
	str := func(s string) *axValue { b, _ := json.Marshal(s); return &axValue{Type: "string", Value: b} }
	nodes := []*axNode{
		{NodeID: "1", Role: str("RootWebArea"), Name: str("Demo"), ChildIDs: []string{"2"}, BackendDOMNodeID: 1},
		{NodeID: "2", Role: str("main"), ChildIDs: []string{"3", "4", "30"}, ParentID: "1", BackendDOMNodeID: 2},
		{NodeID: "3", Role: str("heading"), Name: str("Orders"), ParentID: "2", BackendDOMNodeID: 3, Properties: []axProperty{{Name: "level", Value: axValue{Value: json.RawMessage("2")}}}},
		{NodeID: "4", Role: str("list"), ParentID: "2", BackendDOMNodeID: 4},
	}
	list := nodes[3]
	for i := 0; i < 12; i++ {
		id := string(rune('a' + i))
		name := "Order"
		if i == 10 {
			name = "Needle order"
		}
		list.ChildIDs = append(list.ChildIDs, "li"+id)
		nodes = append(nodes,
			&axNode{NodeID: "li" + id, Role: str("listitem"), ParentID: "4", BackendDOMNodeID: int64(100 + i), ChildIDs: []string{"tx" + id}},
			&axNode{NodeID: "tx" + id, Role: str("StaticText"), Name: str(name), ParentID: "li" + id, BackendDOMNodeID: int64(200 + i)},
		)
	}
	nodes = append(nodes,
		&axNode{NodeID: "30", Role: str("generic"), ParentID: "2", ChildIDs: []string{"31", "32", "33"}, BackendDOMNodeID: 30},
		&axNode{NodeID: "31", Role: str("StaticText"), Name: str("Email"), ParentID: "30", BackendDOMNodeID: 31},
		&axNode{NodeID: "32", Role: str("textbox"), Name: str("Email"), Value: str("x@y.z"), ParentID: "30", BackendDOMNodeID: 32,
			Properties: []axProperty{{Name: "required", Value: axValue{Value: json.RawMessage("true")}}}},
		&axNode{NodeID: "33", Role: str("button"), Name: str("Save"), ParentID: "30", BackendDOMNodeID: 33, ChildIDs: []string{"34"},
			Properties: []axProperty{{Name: "disabled", Value: axValue{Value: json.RawMessage("true")}}}},
		&axNode{NodeID: "34", Role: str("StaticText"), Name: str("Save"), ParentID: "33", BackendDOMNodeID: 34},
	)
	t := &axTree{byID: map[string]*axNode{}, rootID: "1"}
	for _, n := range nodes {
		t.byID[n.NodeID] = n
		t.order = append(t.order, n.NodeID)
	}
	return t
}

func newRefOnlyHandler() *Handler {
	return &Handler{agent: newAgentState()}
}

func TestAXRenderElidesAndDedupes(t *testing.T) {
	h := newRefOnlyHandler()
	tree := syntheticAXTree()
	r := &axRenderer{h: h, pageID: "p1", gen: 1, elide: true, maxNodes: 400}
	out := renderLines(r.renderTrees([]*axTree{tree}))
	for _, want := range []string{
		`@e1 main`,
		`@e2 heading "Orders" [level=2]`,
		`listitem: "Order"`,
		`… 7 more listitem`,
		`textbox "Email" = "x@y.z" [required]`,
		`button "Save" [disabled]`,
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, `text "Email"`) || strings.Contains(out, `text "Save"`) {
		t.Fatalf("label / button text echoes must be dropped:\n%s", out)
	}
	// Same element, same ref on the next render of the same document; a new document gets new refs.
	again := renderLines((&axRenderer{h: h, pageID: "p1", gen: 1, elide: true, maxNodes: 400}).renderTrees([]*axTree{tree}))
	if !strings.Contains(again, `@e2 heading "Orders"`) {
		t.Fatalf("refs must be stable within a document:\n%s", again)
	}
	next := renderLines((&axRenderer{h: h, pageID: "p1", gen: 2, elide: true, maxNodes: 400}).renderTrees([]*axTree{tree}))
	if strings.Contains(next, `@e2 heading`) {
		t.Fatalf("a new document must get new refs:\n%s", next)
	}
	if ref, _ := h.lookupRef("@e2"); ref.gen != 1 {
		t.Fatalf("old ref must remember its document: %+v", ref)
	}
}

func TestAXQueryAndDiff(t *testing.T) {
	tree := syntheticAXTree()
	if m := runAXQuery([]*axTree{tree}, axQuery{role: "listitem", text: "needle"}); len(m) != 1 || m[0].id != "lik" {
		t.Fatalf("role+text must match in the subtree: %+v", m)
	}
	if m := runAXQuery([]*axTree{tree}, axQuery{role: "listitem"}); len(m) != 12 {
		t.Fatalf("query counts every match: %d", len(m))
	}
	if m := runAXQuery([]*axTree{tree}, axQuery{text: "needle"}); len(m) != 1 || m[0].id != "lik" {
		t.Fatalf("text alone finds the element showing the text: %+v", m)
	}
	if m := runAXQuery([]*axTree{tree}, axQuery{state: "disabled=true"}); len(m) != 1 || m[0].id != "33" {
		t.Fatalf("state filter: %+v", m)
	}
	if m := runAXQuery([]*axTree{tree}, axQuery{role: "main", text: "x@y.z"}); len(m) != 1 {
		t.Fatalf("subtree text includes values: %+v", m)
	}

	h := newRefOnlyHandler()
	full := (&axRenderer{h: h, pageID: "p", gen: 1, maxNodes: 4000}).renderTrees([]*axTree{tree})
	base := linesToBase(full)
	tree.byID["32"].Value.Value = json.RawMessage(`"new@y.z"`)
	delete(tree.byID, "lia")
	tree.byID["4"].ChildIDs = tree.byID["4"].ChildIDs[1:]
	cur := (&axRenderer{h: h, pageID: "p", gen: 1, maxNodes: 4000}).renderTrees([]*axTree{tree})
	added, removed, changed := diffLines(base, cur)
	if len(added) != 0 || len(removed) != 1 || len(changed) != 1 || !strings.Contains(changed[0], `"new@y.z"`) {
		t.Fatalf("diff: +%v -%v ~%v", added, removed, changed)
	}
}

func TestAgentNoticesSurviveRestart(t *testing.T) {
	h := newTestUnitHandler(t, nil)
	h.queueAgentNotice("c1", "first")
	h.queueAgentNotice("c1", "second")
	h.queueAgentNotice("c2", "other")
	if got := h.takeAgentNotices("c1"); len(got) != 2 || got[0] != "first" {
		t.Fatalf("notices: %v", got)
	}
	if got := h.takeAgentNotices("c1"); len(got) != 0 {
		t.Fatalf("notices are delivered once: %v", got)
	}
	// Leases left by a previous run become notices.
	_, _, _ = h.stores.leases.Update(0, func(cur persistedLeasesFile) (persistedLeasesFile, error) {
		cur.Leases = append(cur.Leases, persistedLease{PageID: "page-9", ConversationID: "c3", Control: "agent", Title: "Docs", URL: "https://d.example/"})
		return cur, nil
	})
	h.noticeLeftoverLeases()
	got := h.takeAgentNotices("c3")
	if len(got) != 1 || !strings.Contains(got[0], "restarted") || !strings.Contains(got[0], "page-9") {
		t.Fatalf("restart notice: %v", got)
	}
	if cur, _ := h.stores.leases.Get(); len(cur.Leases) != 0 {
		t.Fatalf("leftover leases must be cleared: %+v", cur.Leases)
	}
}

func TestAgentPageOwnershipAndControl(t *testing.T) {
	h := newTestUnitHandler(t, nil)
	ps := &pageSession{id: "page-1", conversationID: "c1", agentConv: "c1", control: browserv1.BrowserControlOwner_BROWSER_CONTROL_OWNER_AGENT}
	user := &pageSession{id: "page-2", conversationID: "c1", control: browserv1.BrowserControlOwner_BROWSER_CONTROL_OWNER_IDLE}
	h.pages["page-1"], h.pages["page-2"] = ps, user
	h.pageOrder = []string{"page-1", "page-2"}

	if _, err := h.agentPage("c1", ""); err == nil || !strings.Contains(err.Error(), "No browser page yet") {
		t.Fatalf("no last page: %v", err)
	}
	if _, err := h.agentPage("c1", "page-2"); err == nil || !strings.Contains(err.Error(), "not one of your pages") {
		t.Fatalf("the user's own page must not be reachable: %v", err)
	}
	if _, err := h.agentPage("c2", "page-1"); err == nil {
		t.Fatal("another conversation must not reach the page")
	}
	if got, err := h.agentPage("c1", "page-1"); err != nil || got != ps {
		t.Fatalf("own page: %v", err)
	}

	// The user operates the page: the agent waits, and goes on when it is handed back.
	ps.control = browserv1.BrowserControlOwner_BROWSER_CONTROL_OWNER_HUMAN
	go func() {
		time.Sleep(300 * time.Millisecond)
		ps.mu.Lock()
		ps.control = browserv1.BrowserControlOwner_BROWSER_CONTROL_OWNER_AGENT
		ps.mu.Unlock()
	}()
	waited, err := h.agentAwaitControl(context.Background(), ps, false)
	if err != nil || waited < 250*time.Millisecond {
		t.Fatalf("must wait for the hand-back: %v after %s", err, waited)
	}
	// Taken back for good.
	ps.mu.Lock()
	ps.agentReleased = true
	ps.control = browserv1.BrowserControlOwner_BROWSER_CONTROL_OWNER_IDLE
	ps.mu.Unlock()
	if _, err := h.agentAwaitControl(context.Background(), ps, false); err == nil || !strings.Contains(err.Error(), "taken back") {
		t.Fatalf("released: %v", err)
	}
	// Crashed: refused unless recovering.
	ps.mu.Lock()
	ps.agentReleased = false
	ps.crashed = true
	ps.mu.Unlock()
	if _, err := h.agentAwaitControl(context.Background(), ps, false); err == nil || !strings.Contains(err.Error(), "dead") {
		t.Fatalf("crashed: %v", err)
	}
	if _, err := h.agentAwaitControl(context.Background(), ps, true); err != nil {
		t.Fatalf("reload may recover a crashed page: %v", err)
	}
}

func TestAgentBusyLingersThenClears(t *testing.T) {
	h := newTestUnitHandler(t, nil)
	ps := &pageSession{id: "page-1", control: browserv1.BrowserControlOwner_BROWSER_CONTROL_OWNER_AGENT}
	end := h.agentBusyBegin(ps)
	ps.mu.Lock()
	busy := ps.cloneProtoLocked().GetAgentBusy()
	ps.mu.Unlock()
	if !busy {
		t.Fatal("busy while a call runs")
	}
	end()
	end2 := h.agentBusyBegin(ps) // a quick next call reuses the lingering mark
	end2()
	time.Sleep(agentBusyLinger + 300*time.Millisecond)
	ps.mu.Lock()
	defer ps.mu.Unlock()
	if ps.agentBusy != 0 || ps.cloneProtoLocked().GetAgentBusy() {
		t.Fatalf("busy must clear after the linger, count=%d", ps.agentBusy)
	}
}

// L19 U3: vantaloom_browser_wait is the agent's step in progress — the page is busy (「正在操作」) while it waits and
// goes back to held after it returns (also when the turn is stopped mid-wait).
func TestAgentWaitMarksThePageBusy(t *testing.T) {
	h := newTestUnitHandler(t, nil)
	ps := &pageSession{id: "page-1", control: browserv1.BrowserControlOwner_BROWSER_CONTROL_OWNER_AGENT}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := h.agentWait(ctx, ps, waitArgs{PageID: "page-1", TimeoutMs: 30000})
		done <- err
	}()
	deadline := time.Now().Add(2 * time.Second)
	for {
		ps.mu.Lock()
		busy := ps.cloneProtoLocked().GetAgentBusy()
		ps.mu.Unlock()
		if busy {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the page is not busy while the agent waits on it")
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel() // the user stops the turn mid-wait
	if err := <-done; err == nil {
		t.Fatal("a cancelled wait must return the cancellation")
	}
	time.Sleep(agentBusyLinger + 300*time.Millisecond)
	ps.mu.Lock()
	defer ps.mu.Unlock()
	if ps.cloneProtoLocked().GetAgentBusy() {
		t.Fatal("busy must clear after the wait returned")
	}
}

// L19 frame lag: after set_text the next action's cursor must not play over a frame from before the typing. The wait
// ends as soon as a newer frame went out, is bounded when none comes, and is skipped when nobody watches.
func TestAgentAwaitFreshFrame(t *testing.T) {
	h := newTestUnitHandler(t, nil)
	ps := &pageSession{id: "page-1"}

	start := time.Now()
	h.agentAwaitFreshFrame(context.Background(), ps, ps.frameSeq.Load())
	if time.Since(start) > 50*time.Millisecond {
		t.Fatal("nobody watching: must not wait")
	}

	h.subMu.Lock()
	if h.subs == nil {
		h.subs = map[uint64]chan *browserv1.StreamBrowserEventsResponse{}
	}
	h.subs[1] = make(chan *browserv1.StreamBrowserEventsResponse, 1)
	h.subMu.Unlock()

	seq := ps.frameSeq.Load()
	go func() {
		time.Sleep(60 * time.Millisecond)
		ps.frameSeq.Add(1)
	}()
	start = time.Now()
	h.agentAwaitFreshFrame(context.Background(), ps, seq)
	if d := time.Since(start); d < 50*time.Millisecond || d > agentFreshFrameWait-50*time.Millisecond {
		t.Fatalf("must return once the newer frame went out, took %s", d)
	}

	start = time.Now()
	h.agentAwaitFreshFrame(context.Background(), ps, ps.frameSeq.Load())
	if d := time.Since(start); d < agentFreshFrameWait-20*time.Millisecond || d > agentFreshFrameWait+200*time.Millisecond {
		t.Fatalf("no frame: must give up after %s, took %s", agentFreshFrameWait, d)
	}
}

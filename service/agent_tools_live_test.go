package service

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"

	"vantaloom.dev/plugins/browser/locator"
	harnessv1 "vantaloom.dev/proto/gen/vantaloom/harness/v1"
	browserv1 "vantaloom.dev/proto/gen/vantaloom/plugins/browser/v1"
)

// Live acceptance of the agent's browser tools (spec L19 §9) on a real headless Chromium against synthetic pages
// (never real sites). Skipped when this machine has no runnable Chromium.

const agentTestSite = `<!doctype html><html><head><meta charset="utf-8"><title>%s</title>
<style>body{font-family:sans-serif;margin:16px} #cover{position:fixed;inset:0;background:rgba(0,0,0,.3)} #abs{position:absolute;left:100px;top:420px;width:120px;height:40px}</style></head><body>%s</body></html>`

var agentTestPages = map[string][2]string{
	"/form": {"Form", `<h1>Sign up</h1>
<label>Email <input id="email" type="email"></label>
<label><input id="agree" type="checkbox"> Agree</label>
<label>Plan <select id="plan"><option>Free</option><option>Pro</option></select></label>
<button id="save" onclick="setTimeout(function(){document.getElementById('st').textContent='Saved!'; document.title='Saved:'+document.getElementById('email').value+':'+document.getElementById('agree').checked+':'+document.getElementById('plan').value}, 30)">Save</button>
<div role="status" id="st"></div>
<a href="/next">Next</a>
<button id="abs" onclick="document.title='AbsClicked'">Absolute</button>`},
	"/next":    {"Next", `<h1>Next page</h1><p>You made it.</p>`},
	"/confirm": {"Confirm", `<button onclick="document.getElementById('r').textContent = confirm('Delete it?') ? 'Deleted' : 'Kept'">Delete</button><p id="r">Waiting</p>`},
	"/cover":   {"Cover", `<button onclick="document.title='hit'">Hidden behind</button><div id="cover"></div>`},
	"/popup":   {"Popup", `<a href="/next" target="_blank">Open next in new tab</a>`},
	"/slow":    {"Slow", `<p id="s">Loading</p><script>setTimeout(function(){document.getElementById('s').textContent='Ready'}, 600)</script>`},
	"/console": {"Console", `<script>console.log('hello-console'); setTimeout(function(){ throw new Error('boom-uncaught') }, 10)</script><p>c</p>`},
	"/list":    {"List", `<ul>` + strings.Repeat(`<li>Item</li>`, 20) + `<li>Needle item</li></ul>`},
}

type agentToolsHarness struct {
	t      *testing.T
	h      *Handler
	tools  *AgentTools
	site   *httptest.Server
	events chan *browserv1.StreamBrowserEventsResponse
}

func startAgentToolsHarness(t *testing.T, dataDir string) *agentToolsHarness {
	t.Helper()
	if os.Getenv("CI") != "" {
		t.Skip("timing needs a real machine")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	t.Cleanup(cancel)
	sharedCache := filepath.Join(os.TempDir(), "vantaloom-cft-shared")
	rk, err := locator.Discover(ctx, sharedCache, "")
	if err == nil && rk == nil {
		rk, err = locator.DownloadChromeForTesting(ctx, sharedCache, nil)
	}
	if err != nil || rk == nil {
		t.Skipf("no runnable Chromium on this host (err=%v)", err)
	}
	t.Setenv("VTL_BROWSER_EXECUTABLE", rk.Executable)

	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, ok := agentTestPages[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprintf(w, agentTestSite, p[0], p[1])
	}))
	t.Cleanup(site.Close)

	h, err := NewHandler(context.Background(), Options{DataDir: dataDir, IdleShutdownTime: time.Minute})
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}
	t.Cleanup(h.Close)
	x := &agentToolsHarness{t: t, h: h, tools: NewAgentTools(h), site: site, events: make(chan *browserv1.StreamBrowserEventsResponse, 512)}
	// A workbench watching: subscribe like StreamBrowserEvents does (this also turns the cursor glide on).
	h.subMu.Lock()
	h.nextSub++
	h.subs[h.nextSub] = x.events
	h.subMu.Unlock()
	return x
}

func (x *agentToolsHarness) call(conv, tool string, args any) *harnessv1.InvokeCapabilityToolResponse {
	x.t.Helper()
	raw, _ := json.Marshal(args)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	res, err := x.tools.InvokeCapabilityTool(ctx, connect.NewRequest(&harnessv1.InvokeCapabilityToolRequest{
		ConversationId: conv, ToolName: tool, ArgumentsJson: string(raw),
	}))
	if err != nil {
		x.t.Fatalf("%s: rpc error %v", tool, err)
	}
	return res.Msg
}

func (x *agentToolsHarness) ok(conv, tool string, args any) string {
	x.t.Helper()
	res := x.call(conv, tool, args)
	if res.GetIsError() {
		x.t.Fatalf("%s(%v) failed:\n%s", tool, args, res.GetContentText())
	}
	return res.GetContentText()
}

func (x *agentToolsHarness) fail(conv, tool string, args any, want string) string {
	x.t.Helper()
	res := x.call(conv, tool, args)
	if !res.GetIsError() || !strings.Contains(res.GetContentText(), want) {
		x.t.Fatalf("%s(%v): want an error containing %q, got (isError=%v):\n%s", tool, args, want, res.GetIsError(), res.GetContentText())
	}
	return res.GetContentText()
}

func refIn(t *testing.T, text, role, name string) string {
	t.Helper()
	re := regexp.MustCompile(`@(e\d+) ` + regexp.QuoteMeta(role) + ` "` + regexp.QuoteMeta(name) + `"`)
	m := re.FindStringSubmatch(text)
	if m == nil {
		t.Fatalf("no %s %q with a ref in:\n%s", role, name, text)
	}
	return "@" + m[1]
}

func mustContain(t *testing.T, text string, wants ...string) {
	t.Helper()
	for _, w := range wants {
		if !strings.Contains(text, w) {
			t.Fatalf("missing %q in:\n%s", w, text)
		}
	}
}

func (x *agentToolsHarness) pageOf(id string) *pageSession {
	x.h.mu.RLock()
	defer x.h.mu.RUnlock()
	return x.h.pages[id]
}

func pageIDIn(t *testing.T, text string) string {
	t.Helper()
	m := regexp.MustCompile(`Opened page (page-\d+)`).FindStringSubmatch(text)
	if m == nil {
		t.Fatalf("no page id in:\n%s", text)
	}
	return m[1]
}

// drainOverlay collects the agent overlay actions broadcast so far.
func (x *agentToolsHarness) drainOverlay() (types []string, opened []*browserv1.StreamBrowserEventsResponse) {
	for {
		select {
		case ev := <-x.events:
			switch ev.GetKind() {
			case browserv1.BrowserEventKind_BROWSER_EVENT_KIND_PAGE_EPHEMERAL:
				if a := ev.GetEphemeral().GetAgentAction(); ev.GetEphemeral().GetEventType() == "agent" && a != nil {
					types = append(types, a.GetActionType()+":"+a.GetLabel())
				}
			case browserv1.BrowserEventKind_BROWSER_EVENT_KIND_PAGE_OPENED:
				opened = append(opened, ev)
			}
		default:
			return
		}
	}
}

func TestAgentBrowserToolsLive(t *testing.T) {
	dataDir := t.TempDir()
	x := startAgentToolsHarness(t, dataDir)
	const conv = "conv-agent-A"
	base := x.site.URL

	// C1: open → own page, lease, tab opened and activated, compact tree.
	opened := x.ok(conv, "vantaloom_browser_open", map[string]any{"url": base + "/form"})
	pageID := pageIDIn(t, opened)
	mustContain(t, opened, `heading "Sign up"`, `button "Save"`, `link "Next"`, "screenshot: not needed")
	email := refIn(t, opened, "textbox", "Email")
	_, openedEvents := x.drainOverlay()
	if len(openedEvents) == 0 || !openedEvents[0].GetActivateTab() || openedEvents[0].GetPage().GetControl() != browserv1.BrowserControlOwner_BROWSER_CONTROL_OWNER_AGENT {
		t.Fatalf("open must broadcast PAGE_OPENED with activate_tab and the agent's lease, got %+v", openedEvents)
	}
	ps := x.pageOf(pageID)
	if ps.profile != browserv1.BrowserProfileMode_BROWSER_PROFILE_MODE_ISOLATED || ps.agentConv != conv {
		t.Fatalf("agent page must use the conversation's isolated data, got profile=%v conv=%q", ps.profile, ps.agentConv)
	}

	// C4 / R1: inspecting again keeps refs of the same document.
	again := x.ok(conv, "vantaloom_browser_inspect", map[string]any{})
	if got := refIn(t, again, "textbox", "Email"); got != email {
		t.Fatalf("ref changed within one document: %s -> %s", email, got)
	}
	query := x.ok(conv, "vantaloom_browser_inspect", map[string]any{"role": "button", "name": "save"})
	mustContain(t, query, `button "Save"`, "matches: 1")

	// C5 / C15 / C16: steps fill the form and save; the overlay shows move / click / type / select; live text reported.
	agree := refIn(t, again, "checkbox", "Agree")
	plan := refIn(t, again, "combobox", "Plan")
	save := refIn(t, again, "button", "Save")
	x.drainOverlay()
	acted := x.ok(conv, "vantaloom_browser_act", map[string]any{"steps": []map[string]any{
		{"reference": email, "operation": "set_text", "text": "a@b.c"},
		{"reference": agree, "operation": "press"},
		{"reference": plan, "operation": "select", "text": "pro"},
		{"reference": save, "operation": "press"},
	}})
	mustContain(t, acted, `value is now "a@b.c"`, `selected "Pro"`, `live text: "Saved!"`)
	overlay, _ := x.drainOverlay()
	joined := strings.Join(overlay, ",")
	for _, want := range []string{"type:a@b.c", "click:Agree", "select:Pro", "move:Save", "click:Save"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("overlay events %v miss %q", overlay, want)
		}
	}
	waitTitle(t, ps, "Saved:a@b.c:true:Pro")

	// diff: only what changed since the last full inspect.
	diff := x.ok(conv, "vantaloom_browser_inspect", map[string]any{"diff": true})
	mustContain(t, diff, "Changes since your last inspect", "Saved!")

	// C48: a coordinate click lands where the cursor is shown.
	clicked := x.ok(conv, "vantaloom_browser_input", map[string]any{"actions": []map[string]any{{"action": "click", "coordinate": []float64{160, 440}}}})
	mustContain(t, clicked, "click at (160, 440)", "button#abs")
	waitTitle(t, ps, "AbsClicked")

	// C47: screenshot pixels = viewport CSS pixels; a region comes at 2x.
	shot := x.call(conv, "vantaloom_browser_screenshot", map[string]any{})
	if shot.GetIsError() || len(shot.GetImages()) != 1 || shot.GetImages()[0].GetWidth() != 1280 {
		t.Fatalf("screenshot: %v %s %+v", shot.GetIsError(), shot.GetContentText(), shot.GetImages())
	}
	region := x.call(conv, "vantaloom_browser_screenshot", map[string]any{"region": []float64{100, 420, 220, 460}})
	if region.GetIsError() || region.GetImages()[0].GetWidth() != 240 || region.GetImages()[0].GetHeight() != 80 {
		t.Fatalf("region screenshot: %s %+v", region.GetContentText(), region.GetImages())
	}

	// C7 / C8 / R2: a press that navigates stops the steps; old refs are stale afterwards.
	next := refIn(t, again, "link", "Next")
	nav := x.ok(conv, "vantaloom_browser_act", map[string]any{"steps": []map[string]any{
		{"reference": next, "operation": "press"},
		{"reference": save, "operation": "press"},
	}})
	mustContain(t, nav, "navigated to", "2. press "+save+": skipped (the document changed")
	x.fail(conv, "vantaloom_browser_act", map[string]any{"reference": email, "operation": "focus"}, "stale reference")

	// C11 / C12: a click that opens confirm() doesn't hang; other calls are blocked until the dialog is answered.
	conf := x.ok(conv, "vantaloom_browser_navigate", map[string]any{"url": base + "/confirm"})
	del := refIn(t, conf, "button", "Delete")
	dlg := x.ok(conv, "vantaloom_browser_act", map[string]any{"reference": del, "operation": "press"})
	mustContain(t, dlg, `JavaScript confirm dialog open: "Delete it?"`)
	x.fail(conv, "vantaloom_browser_inspect", map[string]any{}, "Blocked: a JavaScript confirm dialog is open")
	x.ok(conv, "vantaloom_browser_dialog", map[string]any{"accept": true})
	after := x.ok(conv, "vantaloom_browser_inspect", map[string]any{"text": "Deleted"})
	mustContain(t, after, "matches: 1")

	// C17: something covers the button.
	cov := x.ok(conv, "vantaloom_browser_navigate", map[string]any{"url": base + "/cover"})
	hidden := refIn(t, cov, "button", "Hidden behind")
	x.fail(conv, "vantaloom_browser_act", map[string]any{"reference": hidden, "operation": "press"}, "is covered by div#cover")

	// C10 / U7: a window opened from the agent's page is the agent's too.
	pop := x.ok(conv, "vantaloom_browser_navigate", map[string]any{"url": base + "/popup"})
	link := refIn(t, pop, "link", "Open next in new tab")
	opening := x.ok(conv, "vantaloom_browser_act", map[string]any{"reference": link, "operation": "press"})
	mustContain(t, opening, "opened a new page page-pop-")
	popID := regexp.MustCompile(`opened a new page (page-pop-\d+)`).FindStringSubmatch(opening)[1]
	if pp := x.pageOf(popID); pp == nil || pp.agentConv != conv || pp.control != browserv1.BrowserControlOwner_BROWSER_CONTROL_OWNER_AGENT {
		t.Fatalf("popup page must belong to the agent: %+v", pp)
	}
	pages := x.ok(conv, "vantaloom_browser_pages", map[string]any{})
	mustContain(t, pages, pageID, popID, "Your pages (2)")

	// C45: wait returns when the text shows up, not at the timeout.
	x.ok(conv, "vantaloom_browser_navigate", map[string]any{"page_id": pageID, "url": base + "/slow"})
	start := time.Now()
	waited := x.ok(conv, "vantaloom_browser_wait", map[string]any{"page_id": pageID, "text": "Ready", "timeout_ms": 10000})
	mustContain(t, waited, "Condition met")
	if time.Since(start) > 5*time.Second {
		t.Fatalf("wait took %s", time.Since(start))
	}

	// console: messages and uncaught errors.
	x.ok(conv, "vantaloom_browser_navigate", map[string]any{"page_id": pageID, "url": base + "/console"})
	time.Sleep(200 * time.Millisecond)
	cons := x.ok(conv, "vantaloom_browser_console", map[string]any{"page_id": pageID})
	mustContain(t, cons, "hello-console", "boom-uncaught")

	// Elision and query by text.
	list := x.ok(conv, "vantaloom_browser_navigate", map[string]any{"page_id": pageID, "url": base + "/list"})
	mustContain(t, list, "more listitem")
	needle := x.ok(conv, "vantaloom_browser_inspect", map[string]any{"page_id": pageID, "role": "listitem", "text": "needle"})
	mustContain(t, needle, "Needle item", "matches: 1")

	// C36 / C35: another conversation can't see or use these pages.
	x.fail("conv-agent-B", "vantaloom_browser_inspect", map[string]any{"page_id": pageID}, "not one of your pages")
	mustContain(t, x.ok("conv-agent-B", "vantaloom_browser_pages", map[string]any{}), "no browser pages")

	// C18-C20: the user takes over → the agent's action waits; hand back → it runs.
	nx := x.ok(conv, "vantaloom_browser_navigate", map[string]any{"page_id": pageID, "url": base + "/form"})
	saveRef := refIn(t, nx, "button", "Save")
	lease := func(op browserv1.BrowserLeaseOp) {
		if _, err := x.h.UpdateBrowserLease(context.Background(), connect.NewRequest(&browserv1.UpdateBrowserLeaseRequest{PageId: pageID, Op: op})); err != nil {
			t.Fatalf("lease %v: %v", op, err)
		}
	}
	// C28: the stop button while the cursor is still gliding: the call ends, the click never happens.
	absRef := refIn(t, nx, "button", "Absolute")
	stopCtx, stop := context.WithCancel(context.Background())
	go func() { time.Sleep(150 * time.Millisecond); stop() }()
	raw, _ := json.Marshal(map[string]any{"reference": absRef, "operation": "press"})
	stopped, err := x.tools.InvokeCapabilityTool(stopCtx, connect.NewRequest(&harnessv1.InvokeCapabilityToolRequest{
		ConversationId: conv, ToolName: "vantaloom_browser_act", ArgumentsJson: string(raw),
	}))
	if err != nil || !stopped.Msg.GetIsError() || !strings.Contains(stopped.Msg.GetContentText(), "Cancelled") {
		t.Fatalf("stopped call: %v %+v", err, stopped)
	}
	time.Sleep(500 * time.Millisecond)
	stoppedPage := x.pageOf(pageID)
	stoppedPage.mu.Lock()
	clickedAnyway := stoppedPage.title == "AbsClicked"
	stoppedPage.mu.Unlock()
	if clickedAnyway {
		t.Fatal("a stopped press must not click")
	}

	lease(browserv1.BrowserLeaseOp_BROWSER_LEASE_OP_TAKE_OVER)
	var wg sync.WaitGroup
	var heldRes string
	wg.Add(1)
	go func() {
		defer wg.Done()
		heldRes = x.ok(conv, "vantaloom_browser_act", map[string]any{"reference": saveRef, "operation": "press"})
	}()
	time.Sleep(700 * time.Millisecond)
	lease(browserv1.BrowserLeaseOp_BROWSER_LEASE_OP_HAND_BACK)
	wg.Wait()
	mustContain(t, heldRes, "clicked at")

	// C23 / N1: the user takes the page back → the agent's calls fail, a notice arrives with the next call.
	lease(browserv1.BrowserLeaseOp_BROWSER_LEASE_OP_RELEASE)
	gone := x.fail(conv, "vantaloom_browser_act", map[string]any{"reference": saveRef, "operation": "press"}, "taken back by the user")
	mustContain(t, gone, "Browser notices since your last browser call", "The user took page "+pageID)

	// C38 / C39: the popup page crashes → calls say it's dead, a notice arrives, reload recovers it.
	pp := x.pageOf(popID)
	pp.mu.Lock()
	sid := pp.sessionID
	pp.mu.Unlock()
	x.h.mu.RLock()
	br := x.h.browser
	x.h.mu.RUnlock()
	go func() { _ = br.Call(context.Background(), sid, "Page.crash", nil, nil) }()
	deadline := time.Now().Add(10 * time.Second)
	for {
		pp.mu.Lock()
		crashed := pp.crashed
		pp.mu.Unlock()
		if crashed {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("page did not crash")
		}
		time.Sleep(50 * time.Millisecond)
	}
	for i := 0; i < 100; i++ { // the notice is written right after the page is marked crashed
		if cur, _ := x.h.stores.notices.Get(); len(cur.Conversations[conv]) > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	dead := x.fail(conv, "vantaloom_browser_inspect", map[string]any{"page_id": popID}, "no live browser session")
	mustContain(t, dead, "crashed (its renderer exited)")
	rec := x.ok(conv, "vantaloom_browser_navigate", map[string]any{"page_id": popID, "action": "reload"})
	mustContain(t, rec, "recovered", `heading "Next page"`)
	if pp.control != browserv1.BrowserControlOwner_BROWSER_CONTROL_OWNER_AGENT {
		t.Fatalf("recovered page must be the agent's again")
	}

	// C26: close.
	mustContain(t, x.ok(conv, "vantaloom_browser_close", map[string]any{"page_id": popID}), "Closed page "+popID)
	x.fail(conv, "vantaloom_browser_inspect", map[string]any{"page_id": popID}, "Unknown page_id")

	// C41: a restart turns the leases left behind into a notice.
	again2 := x.ok(conv, "vantaloom_browser_open", map[string]any{"url": base + "/next"})
	leftover := pageIDIn(t, again2)
	x.h.Close()
	h2, err := NewHandler(context.Background(), Options{DataDir: dataDir, IdleShutdownTime: time.Minute})
	if err != nil {
		t.Fatalf("NewHandler after restart: %v", err)
	}
	defer h2.Close()
	tools2 := NewAgentTools(h2)
	res, err := tools2.InvokeCapabilityTool(context.Background(), connect.NewRequest(&harnessv1.InvokeCapabilityToolRequest{ConversationId: conv, ToolName: "vantaloom_browser_pages", ArgumentsJson: "{}"}))
	if err != nil {
		t.Fatal(err)
	}
	mustContain(t, res.Msg.GetContentText(), "restarted", leftover, "no browser pages")
}

func waitTitle(t *testing.T, ps *pageSession, want string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		ps.mu.Lock()
		title := ps.title
		ps.mu.Unlock()
		if title == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("title %q, want %q", title, want)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

package service

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"

	browserv1 "vantaloom.dev/proto/gen/vantaloom/plugins/browser/v1"
)

// Live acceptance of L52 on a real headless Chromium against a local page: a burst of wheel input reaches the page
// in full and in order (a click after it lands on the scrolled page), a view that draws slowly never gets a
// full-resolution PNG in the middle of the scroll, and the page rests on a lossless frame of where it ended.

const scrollTestPage = `<!doctype html><html><head><meta charset="utf-8"><style>
body{margin:0;font:15px/20px "Segoe UI",Arial,sans-serif;color:#222;background:#fff}
.r{height:20px;white-space:nowrap;overflow:hidden}
</style></head><body>%s<script>window.__clicks=[];document.addEventListener('mousedown',e=>window.__clicks.push([e.clientX,e.clientY,e.target.dataset.row]));</script></body></html>`

func scrollTestRows() string {
	var b strings.Builder
	for i := range 800 {
		fmt.Fprintf(&b, `<div class="r" data-row="%d">%d The quick brown fox jumps over the lazy dog. 敏捷的棕色狐狸跳过了懒狗。 0123456789</div>`, i, i)
	}
	return b.String()
}

func TestLiveScrollBurstArrivesInOrderAndRestsSharp(t *testing.T) {
	r := startSharpRig(t)
	// The view takes 25 ms to draw each frame: the two-frame window fills while the page scrolls.
	r.ackDelayMs.Store(25)
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprintf(w, scrollTestPage, scrollTestRows())
	}))
	defer site.Close()
	const id = "p-scroll"
	if _, err := r.h.OpenBrowserPage(r.ctx, connect.NewRequest(&browserv1.OpenBrowserPageRequest{
		ClientPageId: id, ConversationId: "conv-l52", Url: site.URL, Profile: browserv1.BrowserProfileMode_BROWSER_PROFILE_MODE_PERSONAL,
		Viewport: &browserv1.BrowserViewportSpec{Width: 900, Height: 600, Dpr: 1.5}, Visible: true,
	})); err != nil {
		t.Fatal(err)
	}
	ps, err := r.h.getPage(id)
	if err != nil {
		t.Fatal(err)
	}
	r.waitEval(ps, `document.readyState === 'complete' && document.querySelectorAll('.r').length`, "800")
	time.Sleep(800 * time.Millisecond)

	send := func(m *browserv1.SendBrowserInputRequest) time.Duration {
		m.PageId = id
		t0 := time.Now()
		if _, err := r.h.SendBrowserInput(r.ctx, connect.NewRequest(m)); err != nil {
			t.Fatalf("input: %v", err)
		}
		return time.Since(t0)
	}
	start := time.Now()
	from := r.since(id)
	var slowest time.Duration
	// 150 wheel events of 20 px, one every 8 ms (a 120 Hz touchpad), then a click right away.
	for range 150 {
		slowest = max(slowest, send(&browserv1.SendBrowserInputRequest{Kind: browserv1.BrowserInputKind_BROWSER_INPUT_KIND_WHEEL, X: 300, Y: 300, DeltaY: 20}))
		time.Sleep(8 * time.Millisecond)
	}
	scrollEnd := time.Now()
	for _, a := range []string{"down", "up"} {
		send(&browserv1.SendBrowserInputRequest{Kind: browserv1.BrowserInputKind_BROWSER_INPUT_KIND_MOUSE, MouseAction: a, X: 100, Y: 10, Button: "left", ClickCount: 1})
	}
	// Every 20 px made it, in order: the page is 3000 px down and the click hit row 150 (3000 / 20).
	r.waitEval(ps, `[scrollY, window.__clicks.length]`, "[3000,1]")
	if got := r.eval(ps, `window.__clicks[0][2]`); got != `"150"` {
		t.Fatalf("the click after the scroll landed on row %s, want 150", got)
	}
	if slowest > 200*time.Millisecond {
		t.Errorf("an input call took %s: input must not wait for the page", slowest)
	}

	// No full-resolution PNG while scrolling; afterwards the page rests on one.
	r.mu.Lock()
	var jpegs, pngsMidScroll int
	for _, o := range r.arrivals[id][from:] {
		if o.at.After(scrollEnd) {
			break
		}
		if o.mime == frameMimePNG {
			pngsMidScroll++
		} else {
			jpegs++
		}
	}
	r.mu.Unlock()
	t.Logf("%d JPEG frames during %s of scrolling, %d PNG", jpegs, scrollEnd.Sub(start).Round(time.Millisecond), pngsMidScroll)
	if pngsMidScroll != 0 {
		t.Errorf("%d PNG keyframes were captured in the middle of the scroll", pngsMidScroll)
	}
	if jpegs < 10 {
		t.Errorf("only %d frames reached the view while scrolling", jpegs)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		time.Sleep(400 * time.Millisecond)
		r.mu.Lock()
		list := r.arrivals[id]
		last := list[len(list)-1]
		r.mu.Unlock()
		if last.mime == frameMimePNG && time.Since(last.at) > 300*time.Millisecond {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the page did not come to rest on a lossless frame (last: %s)", last.mime)
		}
	}
}

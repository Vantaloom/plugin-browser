package service

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"connectrpc.com/connect"

	"vantaloom.dev/plugins/browser/cdp"
	browserv1 "vantaloom.dev/proto/gen/vantaloom/plugins/browser/v1"
)

// Live acceptance of L60 on a real headless Chromium against a local page: with a view that draws slowly the picture
// trades size for frame rate while the page scrolls, returns to device pixels and a lossless keyframe when it stops,
// and stays at full quality for a view that keeps up.

type scrollRun struct {
	jpegs, scaled, bytes int
	lastMotion           time.Time
	took                 time.Duration
}

func (r *sharpRig) scrollFor(t *testing.T, id string, dpr float64, d time.Duration, clickAfter int) (scrollRun, int) {
	t.Helper()
	send := func(m *browserv1.SendBrowserInputRequest) {
		m.PageId = id
		if _, err := r.h.SendBrowserInput(r.ctx, connect.NewRequest(m)); err != nil {
			t.Fatalf("input: %v", err)
		}
	}
	from := r.since(id)
	start := time.Now()
	steps, clickedAt := 0, -1
	for time.Since(start) < d {
		send(&browserv1.SendBrowserInputRequest{Kind: browserv1.BrowserInputKind_BROWSER_INPUT_KIND_WHEEL, X: 300, Y: 300, DeltaY: 20})
		steps++
		if steps == clickAfter {
			for _, a := range []string{"down", "up"} {
				send(&browserv1.SendBrowserInputRequest{Kind: browserv1.BrowserInputKind_BROWSER_INPUT_KIND_MOUSE, MouseAction: a, X: 100, Y: 10, Button: "left", ClickCount: 1})
			}
			clickedAt = steps
		}
		time.Sleep(8 * time.Millisecond)
	}
	end := time.Now()
	var run scrollRun
	r.mu.Lock()
	for _, o := range r.arrivals[id][from:] {
		if o.mime != frameMimeJPEG || o.at.After(end) {
			continue
		}
		run.jpegs++
		run.bytes += o.bytes
		if o.dpr < dpr-0.01 {
			run.scaled++
		}
	}
	r.mu.Unlock()
	run.took = end.Sub(start)
	return run, clickedAt
}

func openScrollPage(t *testing.T, r *sharpRig, id string, dpr float64) *pageSession {
	t.Helper()
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprintf(w, scrollTestPage, scrollTestRows())
	}))
	t.Cleanup(site.Close)
	if _, err := r.h.OpenBrowserPage(r.ctx, connect.NewRequest(&browserv1.OpenBrowserPageRequest{
		ClientPageId: id, ConversationId: "conv-l60", Url: site.URL, Profile: browserv1.BrowserProfileMode_BROWSER_PROFILE_MODE_PERSONAL,
		Viewport: &browserv1.BrowserViewportSpec{Width: 1200, Height: 800, Dpr: dpr}, Visible: true,
	})); err != nil {
		t.Fatal(err)
	}
	ps, err := r.h.getPage(id)
	if err != nil {
		t.Fatal(err)
	}
	r.waitEval(ps, `document.readyState === 'complete' && document.querySelectorAll('.r').length`, "800")
	time.Sleep(800 * time.Millisecond)
	return ps
}

func TestLiveAdaptivePictureTradesSizeForRateAndRestsSharp(t *testing.T) {
	r := startSharpRig(t)
	// A view needing 16 ms per megapixel to draw: ~61 ms for a full 2400x1600 frame (a browser without GPU).
	r.ackMsPerMPix.Store(16)
	const id = "p-adapt"
	ps := openScrollPage(t, r, id, 2)

	// Chromium's own frames per phase: the controller is judged only when the page produced alike in both (an
	// occasional Chromium hiccup that stops the screencast for a second would otherwise decide the comparison).
	ps.mu.Lock()
	sid := ps.sessionID
	ps.mu.Unlock()
	var produced atomic.Int64
	unsub := r.h.browser.Subscribe(func(ev cdp.Event) {
		if ev.Method == "Page.screencastFrame" && ev.SessionID == sid {
			produced.Add(1)
		}
	})
	defer unsub()
	phase := func(pin bool, clickAfter int) (scrollRun, int, int64) {
		r.eval(ps, `window.scrollTo(0, 0); window.__clicks = []`)
		time.Sleep(600 * time.Millisecond)
		r.h.pinFullPicture.Store(pin)
		p0 := produced.Load()
		run, clicked := r.scrollFor(t, id, 2, 2*time.Second, clickAfter)
		return run, clicked, produced.Load() - p0
	}

	var pinned, adaptive scrollRun
	var clickedAt, from int
	var scrollEnd time.Time
	var timeline []string
	for attempt := 1; ; attempt++ {
		var pinnedMade, adaptiveMade int64
		pinned, _, pinnedMade = phase(true, 0)
		time.Sleep(1500 * time.Millisecond)
		from = r.since(id)
		timeline = nil
		sampling := make(chan struct{})
		sampled := make(chan struct{})
		go func() {
			defer close(sampled)
			for {
				select {
				case <-sampling:
					return
				case <-time.After(100 * time.Millisecond):
				}
				ps.mu.Lock()
				timeline = append(timeline, fmt.Sprintf("r%d/w%d", ps.captureLevel, ps.flow.limit()))
				ps.mu.Unlock()
			}
		}()
		adaptive, clickedAt, adaptiveMade = phase(false, 100)
		scrollEnd = time.Now()
		close(sampling)
		<-sampled
		if 2*min(pinnedMade, adaptiveMade) >= max(pinnedMade, adaptiveMade) || attempt == 2 {
			t.Logf("Chromium made %d frames pinned, %d adaptive (attempt %d)", pinnedMade, adaptiveMade, attempt)
			break
		}
		t.Logf("Chromium made %d frames pinned vs %d adaptive: not comparable, measuring again", pinnedMade, adaptiveMade)
		time.Sleep(1500 * time.Millisecond)
	}
	t.Logf("rung / window every 100 ms while scrolling: %v", timeline)
	t.Logf("2x, view drawing 16 ms/MP: pinned full quality %d frames in %s (%.1f MB/s); adaptive %d frames (%d smaller) (%.1f MB/s)",
		pinned.jpegs, pinned.took.Round(time.Millisecond), float64(pinned.bytes)/pinned.took.Seconds()/1e6,
		adaptive.jpegs, adaptive.scaled, float64(adaptive.bytes)/adaptive.took.Seconds()/1e6)
	if adaptive.scaled == 0 {
		t.Fatal("the picture never stepped down for a view that cannot keep up")
	}
	if adaptive.jpegs*2 < pinned.jpegs*3 {
		t.Errorf("adaptive delivered %d frames vs %d at pinned full quality: not 1.5x", adaptive.jpegs, pinned.jpegs)
	}

	// After the last moving frame: device pixels again within 300 ms, the lossless keyframe within 500 ms.
	deadline := time.Now().Add(5 * time.Second)
	var lastMotion, firstFull, firstPNG time.Time
	for time.Now().Before(deadline) && firstPNG.IsZero() {
		time.Sleep(100 * time.Millisecond)
		lastMotion, firstFull, firstPNG = time.Time{}, time.Time{}, time.Time{}
		r.mu.Lock()
		for _, o := range r.arrivals[id][from:] {
			switch {
			case o.mime == frameMimeJPEG && o.dpr < 1.99:
				lastMotion, firstFull, firstPNG = o.at, time.Time{}, time.Time{}
			case o.mime == frameMimeJPEG && !lastMotion.IsZero() && firstFull.IsZero():
				firstFull = o.at
			case o.mime == frameMimePNG && !lastMotion.IsZero() && firstPNG.IsZero():
				firstPNG = o.at
				if firstFull.IsZero() {
					firstFull = o.at
				}
			}
		}
		r.mu.Unlock()
	}
	if firstPNG.IsZero() {
		t.Fatal("no lossless keyframe after the scroll")
	}
	t.Logf("after the last smaller frame: device pixels +%s, lossless keyframe +%s (input stopped %s before that frame)",
		firstFull.Sub(lastMotion).Round(time.Millisecond), firstPNG.Sub(lastMotion).Round(time.Millisecond), lastMotion.Sub(scrollEnd).Round(time.Millisecond))
	if firstFull.Sub(lastMotion) > 300*time.Millisecond {
		t.Errorf("device pixels came back %s after the motion stopped (want <= 300 ms)", firstFull.Sub(lastMotion))
	}
	if firstPNG.Sub(lastMotion) > 500*time.Millisecond {
		t.Errorf("the lossless keyframe came %s after the motion stopped (want <= 500 ms)", firstPNG.Sub(lastMotion))
	}

	// The click sent amid the smaller frames landed exactly on the CSS point sent (input is not scaled with the
	// picture), on the row the page had scrolled to (the last wheel step may still be on Chromium's compositor: ±1).
	r.waitEval(ps, `window.__clicks.length`, "1")
	if got := r.eval(ps, `[window.__clicks[0][0], window.__clicks[0][1]]`); got != "[100,10]" {
		t.Errorf("click sent at (100, 10) landed at %s", got)
	}
	var row int
	if _, err := fmt.Sscanf(r.eval(ps, `Number(window.__clicks[0][2])`), "%d", &row); err != nil || row < clickedAt-1 || row > clickedAt {
		t.Errorf("click after %d wheel steps landed on row %d (err %v)", clickedAt, row, err)
	}

	// At rest nothing flows; a small change comes at device pixels.
	time.Sleep(600 * time.Millisecond)
	quiet := r.since(id)
	time.Sleep(time.Second)
	if n := r.since(id) - quiet; n != 0 {
		t.Errorf("%d frames on a page at rest", n)
	}
	r.poke(ps)
	f := r.waitFrame(ps, quiet, "a frame after a small change", func(f *browserv1.BrowserFramePayload) bool { return f.GetMimeType() == frameMimeJPEG })
	if f.GetDpr() != 2 {
		t.Errorf("a small change at rest came at density %v, want the device's 2", f.GetDpr())
	}
}

func TestLiveAdaptivePictureStaysSharpForAViewThatKeepsUp(t *testing.T) {
	r := startSharpRig(t)
	const id = "p-keepup"
	openScrollPage(t, r, id, 1)
	run, _ := r.scrollFor(t, id, 1, 1500*time.Millisecond, 0)
	t.Logf("1x, view acking at once: %d frames in %s, %d smaller", run.jpegs, run.took.Round(time.Millisecond), run.scaled)
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, o := range r.arrivals[id] {
		if o.mime == frameMimeJPEG && o.dpr != 1 {
			t.Fatalf("a %v-density frame for a view that keeps up", o.dpr)
		}
	}
}

package service

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	_ "image/jpeg"
	_ "image/png"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"connectrpc.com/connect"

	"vantaloom.dev/plugins/browser/locator"
	browserv1 "vantaloom.dev/proto/gen/vantaloom/plugins/browser/v1"
)

// Live acceptance of L48 (pages rendered at the workbench screen's density) on a real headless Chromium against a
// local page. Skipped when this machine has no runnable Chromium.

const sharpTestPage = `<!doctype html><html><head><meta charset="utf-8"><style>
body{margin:0;font:14px/1.4 "Segoe UI",Arial,sans-serif;color:#222;background:#fff;height:3000px}
#t{position:absolute;left:10px;top:10px;width:380px}
a{color:#1a5fd0}
#hit{position:absolute;left:300px;top:200px;width:40px;height:40px;background:#c33}
</style></head><body><div id="t">The quick brown fox jumps over the lazy dog. 敏捷的棕色狐狸跳过了懒狗。 <a href="#">A blue link</a> 0123456789</div><div id="hit"></div>
<script>window.__clicks=[];document.addEventListener('mousedown',e=>window.__clicks.push([e.clientX,e.clientY,e.target.id]));</script></body></html>`

type sharpRig struct {
	t      *testing.T
	ctx    context.Context
	h      *Handler
	site   *httptest.Server
	mu     sync.Mutex
	frames map[string][]*browserv1.BrowserFramePayload
	// arrivals: when each frame reached the subscriber (L52 measurements).
	arrivals map[string][]bcastObs
	// ackDelayMs: how long the simulated view takes to draw a frame before acking it (L52; 0 = at once);
	// ackMsPerMPix adds that many ms per megapixel of the frame (a view whose drawing cost grows with size, L60).
	ackDelayMs   atomic.Int64
	ackMsPerMPix atomic.Int64
	// viewFreeAt: the simulated view draws one frame after another (a frame waits for the one before it).
	viewMu     sync.Mutex
	viewFreeAt time.Time
}

// bcastObs: a frame as the subscriber received it (L52 / L60 measurements).
type bcastObs struct {
	at    time.Time
	mime  string
	bytes int
	dpr   float64
}

// broadcastBetween lists the frames of page id received in [a, b).
func (r *sharpRig) broadcastBetween(id string, a, b time.Time) []bcastObs {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []bcastObs
	for _, o := range r.arrivals[id] {
		if !o.at.Before(a) && o.at.Before(b) {
			out = append(out, o)
		}
	}
	return out
}

func startSharpRig(t *testing.T) *sharpRig {
	t.Helper()
	if os.Getenv("CI") != "" {
		t.Skip("timing needs a real machine")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 240*time.Second)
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
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprint(w, sharpTestPage)
	}))
	t.Cleanup(site.Close)
	h, err := NewHandler(context.Background(), Options{DataDir: t.TempDir(), IdleShutdownTime: time.Minute})
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}
	t.Cleanup(h.Close)
	r := &sharpRig{t: t, ctx: ctx, h: h, site: site, frames: map[string][]*browserv1.BrowserFramePayload{}}
	// A workbench watching: it acks every frame like the real one does.
	events := make(chan *browserv1.StreamBrowserEventsResponse, 512)
	h.subMu.Lock()
	h.nextSub++
	h.subs[h.nextSub] = events
	h.subMu.Unlock()
	go func() {
		for ev := range events {
			f := ev.GetFrame()
			if f == nil {
				continue
			}
			r.mu.Lock()
			r.frames[f.GetPageId()] = append(r.frames[f.GetPageId()], f)
			if r.arrivals == nil {
				r.arrivals = map[string][]bcastObs{}
			}
			r.arrivals[f.GetPageId()] = append(r.arrivals[f.GetPageId()], bcastObs{at: time.Now(), mime: f.GetMimeType(), bytes: len(f.GetImageData()), dpr: f.GetDpr()})
			r.mu.Unlock()
			ack := func(pageID string, seq uint64) {
				_, _ = h.AckBrowserFrame(context.Background(), connect.NewRequest(&browserv1.AckBrowserFrameRequest{PageId: pageID, FrameSeq: seq}))
			}
			cost := time.Duration(r.ackDelayMs.Load())*time.Millisecond +
				time.Duration(float64(r.ackMsPerMPix.Load())*float64(f.GetWidth())*float64(f.GetHeight())/1e6*float64(time.Millisecond))
			if cost > 0 {
				now := time.Now()
				r.viewMu.Lock()
				done := now.Add(cost)
				if r.viewFreeAt.After(now) {
					done = r.viewFreeAt.Add(cost)
				}
				r.viewFreeAt = done
				r.viewMu.Unlock()
				go func(pageID string, seq uint64) {
					time.Sleep(time.Until(done))
					ack(pageID, seq)
				}(f.GetPageId(), f.GetFrameSeq())
			} else {
				ack(f.GetPageId(), f.GetFrameSeq())
			}
		}
	}()
	return r
}

func (r *sharpRig) open(id string, w, h uint32, dpr float64) *pageSession {
	r.t.Helper()
	if _, err := r.h.OpenBrowserPage(r.ctx, connect.NewRequest(&browserv1.OpenBrowserPageRequest{
		ClientPageId: id, ConversationId: "conv-l48", Url: r.site.URL, Profile: browserv1.BrowserProfileMode_BROWSER_PROFILE_MODE_PERSONAL,
		Viewport: &browserv1.BrowserViewportSpec{Width: w, Height: h, Dpr: dpr}, Visible: true,
	})); err != nil {
		r.t.Fatalf("open %s: %v", id, err)
	}
	ps, err := r.h.getPage(id)
	if err != nil {
		r.t.Fatal(err)
	}
	r.waitEval(ps, `document.readyState === 'complete' && !!document.getElementById('hit')`, "true")
	return ps
}

func (r *sharpRig) configure(id string, w, h uint32, dpr float64) error {
	_, err := r.h.ConfigureBrowserPage(r.ctx, connect.NewRequest(&browserv1.ConfigureBrowserPageRequest{
		PageId: id, HasViewport: true, Viewport: &browserv1.BrowserViewportSpec{Width: w, Height: h, Dpr: dpr},
	}))
	return err
}

func (r *sharpRig) eval(ps *pageSession, expr string) string {
	r.t.Helper()
	ps.mu.Lock()
	sid := ps.sessionID
	ps.mu.Unlock()
	var res struct {
		Result struct {
			Value any `json:"value"`
		} `json:"result"`
	}
	if err := r.h.browser.Call(r.ctx, sid, "Runtime.evaluate", map[string]any{"expression": expr, "returnByValue": true}, &res); err != nil {
		r.t.Fatalf("eval %s: %v", expr, err)
	}
	b, _ := json.Marshal(res.Result.Value)
	return string(b)
}

func (r *sharpRig) waitEval(ps *pageSession, expr, want string) {
	r.t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		got := r.eval(ps, expr)
		if got == want {
			return
		}
		if time.Now().After(deadline) {
			r.t.Fatalf("%s = %s, want %s", expr, got, want)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// poke changes the page so the screencast sends a new frame.
func (r *sharpRig) poke(ps *pageSession) {
	r.eval(ps, `document.body.style.background = document.body.style.background === 'rgb(255, 255, 254)' ? '#fff' : '#fffffe'`)
}

func (r *sharpRig) since(id string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.frames[id])
}

// waitFrame waits for a frame of page id, received after index from, that satisfies pred.
func (r *sharpRig) waitFrame(ps *pageSession, from int, desc string, pred func(*browserv1.BrowserFramePayload) bool) *browserv1.BrowserFramePayload {
	r.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	lastPoke := time.Time{}
	for {
		r.mu.Lock()
		list := r.frames[ps.id]
		for i := from; i < len(list); i++ {
			if pred(list[i]) {
				f := list[i]
				r.mu.Unlock()
				return f
			}
		}
		r.mu.Unlock()
		if time.Now().After(deadline) {
			r.mu.Lock()
			var seen []string
			for _, f := range r.frames[ps.id][from:] {
				seen = append(seen, fmt.Sprintf("%dx%d@%g %s", f.GetWidth(), f.GetHeight(), f.GetDpr(), f.GetMimeType()))
			}
			r.mu.Unlock()
			r.t.Fatalf("page %s: no %s frame; got %v", ps.id, desc, seen)
		}
		if time.Since(lastPoke) > 400*time.Millisecond {
			r.poke(ps)
			lastPoke = time.Now()
		}
		time.Sleep(30 * time.Millisecond)
	}
}

func (r *sharpRig) click(ps *pageSession, x, y float64) string {
	r.t.Helper()
	r.eval(ps, `window.__clicks=[]`)
	for _, a := range []string{"down", "up"} {
		if _, err := r.h.SendBrowserInput(r.ctx, connect.NewRequest(&browserv1.SendBrowserInputRequest{
			PageId: ps.id, Kind: browserv1.BrowserInputKind_BROWSER_INPUT_KIND_MOUSE, MouseAction: a, X: x, Y: y, Button: "left", ClickCount: 1,
		})); err != nil {
			r.t.Fatalf("input: %v", err)
		}
	}
	// Input is applied by the page's input pump after the reply (input_pump.go): wait for it to land.
	deadline := time.Now().Add(5 * time.Second)
	for r.eval(ps, `window.__clicks.length`) == "0" && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	return r.eval(ps, `window.__clicks`)
}

func decodeFrame(t *testing.T, f *browserv1.BrowserFramePayload) image.Image {
	t.Helper()
	img, format, err := image.Decode(bytes.NewReader(f.GetImageData()))
	if err != nil {
		t.Fatalf("decode frame: %v", err)
	}
	if "image/"+format != f.GetMimeType() {
		t.Fatalf("frame is %s but labelled %q", format, f.GetMimeType())
	}
	if b := img.Bounds(); b.Dx() != int(f.GetWidth()) || b.Dy() != int(f.GetHeight()) {
		t.Fatalf("frame image %v labelled %dx%d", b.Size(), f.GetWidth(), f.GetHeight())
	}
	return img
}

// isSize: a frame of exactly w × h (the screencast is the view's size) or, for a PNG keyframe, within the one pixel
// Chromium's screenshot rounds differently.
func isSize(w, h int, mime string) func(*browserv1.BrowserFramePayload) bool {
	return func(f *browserv1.BrowserFramePayload) bool {
		if mime != "" && f.GetMimeType() != mime {
			return false
		}
		fw, fh := int(f.GetWidth()), int(f.GetHeight())
		if f.GetMimeType() == frameMimePNG {
			return abs(fw-w) <= 1 && abs(fh-h) <= 1
		}
		return fw == w && fh == h
	}
}

func viewOf(t *testing.T, w, h uint32, dpr float64) (int, int) {
	t.Helper()
	m, err := newDeviceMetrics(w, h, dpr)
	if err != nil {
		t.Fatal(err)
	}
	return m.viewSize()
}

func TestLiveFramesAreRenderedAtTheScreenDensity(t *testing.T) {
	r := startSharpRig(t)
	keyframes := map[float64]image.Image{}
	for i, dpr := range []float64{1, 1.25, 1.5, 2} {
		ps := r.open(fmt.Sprintf("p-dpr-%d", i), 813, 500, dpr)
		vw, vh := viewOf(t, 813, 500, dpr)
		if got := r.eval(ps, `[innerWidth, innerHeight, devicePixelRatio]`); got != fmt.Sprintf("[813,500,%g]", dpr) {
			t.Fatalf("dpr %g: page sees %s", dpr, got)
		}
		// Frames of the loaded page only (the first ones can predate its first paint): change it once, take the moving
		// frame that shows the change and the keyframe it settles on.
		from := r.since(ps.id)
		r.poke(ps)
		jf := r.waitFrame(ps, from, fmt.Sprintf("%dx%d jpeg", vw, vh), isSize(vw, vh, frameMimeJPEG))
		kf := r.waitFrame(ps, from, fmt.Sprintf("%dx%d png keyframe", vw, vh), func(f *browserv1.BrowserFramePayload) bool {
			return f.GetFrameSeq() > jf.GetFrameSeq() && isSize(vw, vh, frameMimePNG)(f)
		})
		if jf.GetDpr() != dpr || kf.GetDpr() != dpr {
			t.Fatalf("dpr %g: frames labelled %g / %g", dpr, jf.GetDpr(), kf.GetDpr())
		}
		// Every frame sent for this page is labelled with the density it has.
		r.mu.Lock()
		for _, f := range r.frames[ps.id] {
			if !isSize(vw, vh, "")(f) || f.GetDpr() != dpr {
				t.Errorf("dpr %g: stray frame %dx%d@%g %s", dpr, f.GetWidth(), f.GetHeight(), f.GetDpr(), f.GetMimeType())
			}
		}
		// The moving frame the keyframe settled on is the last one before it (right after a paint Chromium may send a
		// frame with low-resolution tiles first, as any Chrome window does while it rasters).
		for _, f := range r.frames[ps.id] {
			if f.GetMimeType() == frameMimeJPEG && f.GetFrameSeq() > jf.GetFrameSeq() && f.GetFrameSeq() < kf.GetFrameSeq() {
				jf = f
			}
		}
		r.mu.Unlock()
		jimg, kimg := decodeFrame(t, jf), decodeFrame(t, kf)
		t.Logf("dpr %g: stream %dx%d, keyframe %dx%d", dpr, jf.GetWidth(), jf.GetHeight(), kf.GetWidth(), kf.GetHeight())
		text := image.Rect(int(10*dpr), int(10*dpr), int(390*dpr), int(70*dpr))
		if d := meanAbsDiff(jimg, kimg, text); d > 8 {
			t.Errorf("dpr %g: the moving (JPEG) and settled (PNG) frames differ by %.2f on the text: not the same picture", dpr, d)
		}
		keyframes[dpr] = kimg
		t.Logf("dpr %g: view %dx%d, jpeg %d B, png %d B, jpeg-vs-png on text %.2f", dpr, vw, vh, len(jf.GetImageData()), len(kf.GetImageData()), meanAbsDiff(jimg, kimg, text))

		// Co-driving clicks land on the CSS point the workbench sends, at every density.
		if got := r.click(ps, 320, 220); got != `[[320,220,"hit"]]` {
			t.Fatalf("dpr %g: click (320,220) landed %s", dpr, got)
		}
		// Wheel deltas are CSS pixels.
		r.eval(ps, `window.scrollTo(0,0)`)
		if _, err := r.h.SendBrowserInput(r.ctx, connect.NewRequest(&browserv1.SendBrowserInputRequest{
			PageId: ps.id, Kind: browserv1.BrowserInputKind_BROWSER_INPUT_KIND_WHEEL, X: 100, Y: 100, DeltaY: 300,
		})); err != nil {
			t.Fatal(err)
		}
		r.waitEval(ps, `scrollY`, "300")
		r.eval(ps, `window.scrollTo(0,0)`)
	}
	// Sharper than the old pipeline (a 1x frame stretched by the canvas): text edge contrast.
	for _, dpr := range []float64{1.5, 2} {
		text := image.Rect(int(15*dpr), int(15*dpr), int(385*dpr), int(65*dpr))
		native := edgeEnergy(keyframes[dpr], text)
		stretched := edgeEnergy(bilinearUpscale(keyframes[1], dpr), text)
		t.Logf("dpr %g: text edge energy native %.2f vs 1x stretched %.2f (x%.2f)", dpr, native, stretched, native/stretched)
		if native < 1.25*stretched {
			t.Errorf("dpr %g: native %.2f is not clearly sharper than 1x stretched %.2f", dpr, native, stretched)
		}
	}
}

func TestLiveResizeKeepsFramesExactAndRecovers(t *testing.T) {
	r := startSharpRig(t)
	ps := r.open("p-resize", 813, 500, 1.5)
	r.waitFrame(ps, 0, "1219x750", isSize(1219, 750, ""))
	sizes := [][3]float64{{700, 400, 1.5}, {901, 555, 1.5}, {640, 480, 1.5}, {1333, 777, 1.5}, {813, 500, 1.25}}
	first, _ := newDeviceMetrics(813, 500, 1.5)
	went := []deviceMetrics{first}
	from := r.since(ps.id)
	for _, s := range sizes {
		if err := r.configure(ps.id, uint32(s[0]), uint32(s[1]), s[2]); err != nil {
			t.Fatalf("configure %v: %v", s, err)
		}
		m, _ := newDeviceMetrics(uint32(s[0]), uint32(s[1]), s[2])
		went = append(went, m)
		time.Sleep(60 * time.Millisecond)
	}
	r.waitFrame(ps, from, "final 1016x625", isSize(1016, 625, ""))
	if got := r.eval(ps, `[innerWidth, innerHeight, devicePixelRatio]`); got != "[813,500,1.25]" {
		t.Fatalf("after the resizes the page sees %s", got)
	}
	r.mu.Lock()
	for _, f := range r.frames[ps.id][from:] {
		ok := false
		for _, m := range went {
			if m.dpr == f.GetDpr() && m.matchesImage(int(f.GetWidth()), int(f.GetHeight())) {
				ok = true
			}
		}
		if !ok {
			t.Errorf("frame %dx%d@%g matches none of the viewports it went through", f.GetWidth(), f.GetHeight(), f.GetDpr())
		}
	}
	r.mu.Unlock()
	if got := r.click(ps, 320, 220); got != `[[320,220,"hit"]]` {
		t.Fatalf("click after resizes landed %s", got)
	}

	// Something else resizes the page's window (which puts the view back to the window's size): the frames of the
	// wrong size are not shown and the page is put back to its view.
	ps.mu.Lock()
	tid := ps.targetID
	ps.mu.Unlock()
	var win struct {
		WindowID int `json:"windowId"`
	}
	if err := r.h.browser.Call(r.ctx, "", "Browser.getWindowForTarget", map[string]any{"targetId": tid}, &win); err != nil {
		t.Fatal(err)
	}
	time.Sleep(metricsSettleTime + 100*time.Millisecond)
	from = r.since(ps.id)
	if err := r.h.browser.Call(r.ctx, "", "Browser.setWindowBounds", map[string]any{"windowId": win.WindowID, "bounds": map[string]any{"width": 1400, "height": 1000, "windowState": "normal"}}, nil); err != nil {
		t.Fatal(err)
	}
	r.waitFrame(ps, from, "1016x625 again after the window was resized", isSize(1016, 625, frameMimeJPEG))
	r.mu.Lock()
	for _, f := range r.frames[ps.id][from:] {
		if !isSize(1016, 625, "")(f) {
			t.Errorf("a %dx%d frame of the clobbered view was shown", f.GetWidth(), f.GetHeight())
		}
	}
	r.mu.Unlock()
	if got := r.click(ps, 320, 220); got != `[[320,220,"hit"]]` {
		t.Fatalf("click after recovery landed %s", got)
	}

	// Bad viewports are refused, not quietly replaced.
	if err := r.configure(ps.id, 813, 500, math.Inf(1)); connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("dpr Inf: %v", err)
	}
	if err := r.configure(ps.id, 9000, 500, 2); connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("18000 px view: %v", err)
	}
}

func TestLiveAgentSeesCSSPixelsAtAnyDensity(t *testing.T) {
	r := startSharpRig(t)
	ps := r.open("p-agent", 813, 500, 1.5)
	r.waitFrame(ps, 0, "1219x750", isSize(1219, 750, ""))
	cw := r.eval(ps, `[document.documentElement.clientWidth, document.documentElement.clientHeight]`)
	_, img, err := r.h.agentScreenshot(r.ctx, ps, screenshotArgs{PageID: ps.id})
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprintf("[%d,%d]", img.GetWidth(), img.GetHeight()); got != cw {
		t.Fatalf("agent screenshot is %s, want the CSS viewport %s", got, cw)
	}
	_, region, err := r.h.agentScreenshot(r.ctx, ps, screenshotArgs{PageID: ps.id, Region: []float64{10, 10, 110, 60}})
	if err != nil {
		t.Fatal(err)
	}
	if region.GetWidth() != 200 || region.GetHeight() != 100 {
		t.Fatalf("region screenshot %dx%d, want 2x = 200x100", region.GetWidth(), region.GetHeight())
	}
	// The screenshots leave the user's view alone.
	from := r.since(ps.id)
	r.waitFrame(ps, from, "1219x750 after the agent's screenshots", isSize(1219, 750, frameMimeJPEG))
	if got := r.eval(ps, `[innerWidth, devicePixelRatio]`); got != "[813,1.5]" {
		t.Fatalf("after the agent's screenshots the page sees %s", got)
	}
	// The agent's clicks use the same CSS coordinates.
	r.eval(ps, `window.__clicks=[]`)
	r.h.mu.RLock()
	br := r.h.browser
	r.h.mu.RUnlock()
	ps.mu.Lock()
	sid := ps.sessionID
	ps.mu.Unlock()
	if _, err := r.h.agentMouseClick(r.ctx, br, sid, ps, 320, 220, "left", 1, 0); err != nil {
		t.Fatal(err)
	}
	if got := r.eval(ps, `window.__clicks`); got != `[[320,220,"hit"]]` {
		t.Fatalf("agent click landed %s", got)
	}
}

func TestLiveZoomStaysSharp(t *testing.T) {
	r := startSharpRig(t)
	ps := r.open("p-zoom", 813, 500, 1.5)
	r.waitFrame(ps, 0, "1219x750", isSize(1219, 750, frameMimePNG))
	from := r.since(ps.id)
	if _, err := r.h.ConfigureBrowserPage(r.ctx, connect.NewRequest(&browserv1.ConfigureBrowserPageRequest{PageId: ps.id, HasZoom: true, Zoom: 1.5})); err != nil {
		t.Fatal(err)
	}
	r.waitEval(ps, `visualViewport.scale`, "1.5")
	time.Sleep(300 * time.Millisecond)
	zoomed := decodeFrame(t, r.waitFrame(ps, r.since(ps.id), "zoomed keyframe", isSize(1219, 750, frameMimePNG)))
	_ = from
	// Reference: the same layout (813 CSS px wide) rendered natively at 1.5 × 1.5.
	if _, err := r.h.ConfigureBrowserPage(r.ctx, connect.NewRequest(&browserv1.ConfigureBrowserPageRequest{PageId: ps.id, HasZoom: true, Zoom: 1})); err != nil {
		t.Fatal(err)
	}
	if err := r.configure(ps.id, 813, 500, 2.25); err != nil {
		t.Fatal(err)
	}
	rw, rh := viewOf(t, 813, 500, 2.25)
	ref := decodeFrame(t, r.waitFrame(ps, r.since(ps.id), "2.25x keyframe", isSize(rw, rh, frameMimePNG)))
	crop := image.Rect(22, 22, 877, 157)
	d := meanAbsDiff(zoomed, ref, crop)
	t.Logf("zoom 1.5 @1.5 vs native 2.25 on text: mean diff %.3f, edge %.2f vs %.2f", d, edgeEnergy(zoomed, crop), edgeEnergy(ref, crop))
	if d > 2 {
		t.Errorf("zoomed text (mean diff %.2f) is not the native-resolution raster", d)
	}
}

func TestLiveIdlePageRestsOnALosslessFrame(t *testing.T) {
	r := startSharpRig(t)
	ps := r.open("p-idle", 813, 500, 1.5)
	for round := 0; round < 2; round++ {
		r.poke(ps)
		time.Sleep(1200 * time.Millisecond)
		from := r.since(ps.id)
		time.Sleep(2 * time.Second)
		if n := r.since(ps.id) - from; n != 0 {
			t.Fatalf("round %d: %d frames sent while nothing on the page changed (keyframe feedback loop)", round, n)
		}
		r.mu.Lock()
		list := r.frames[ps.id]
		last := list[len(list)-1]
		r.mu.Unlock()
		if last.GetMimeType() != frameMimePNG {
			t.Fatalf("round %d: the page rests on a %s frame, want the lossless keyframe", round, last.GetMimeType())
		}
	}
}

func TestLiveFrameCostByDensity(t *testing.T) {
	if testing.Short() {
		t.Skip("measurement")
	}
	r := startSharpRig(t)
	for i, dpr := range []float64{1, 1.5, 2} {
		ps := r.open(fmt.Sprintf("p-cost-%d", i), 1200, 800, dpr)
		vw, vh := viewOf(t, 1200, 800, dpr)
		r.waitFrame(ps, 0, "first keyframe", isSize(vw, vh, frameMimePNG))
		r.eval(ps, `document.getElementById('t').innerHTML = document.getElementById('t').innerHTML.repeat(60); document.getElementById('t').style.width = '1100px'`)
		time.Sleep(300 * time.Millisecond)
		from := r.since(ps.id)
		start := time.Now()
		r.eval(ps, `(function(){let y=0; const step=()=>{y+=12; window.scrollTo(0,y); if(y<1800) requestAnimationFrame(step)}; requestAnimationFrame(step)})()`)
		time.Sleep(2500 * time.Millisecond)
		r.mu.Lock()
		var jpegs, jpegBytes, pngs, pngBytes int
		for _, f := range r.frames[ps.id][from:] {
			if f.GetMimeType() == frameMimeJPEG {
				jpegs++
				jpegBytes += len(f.GetImageData())
			} else {
				pngs++
				pngBytes += len(f.GetImageData())
			}
		}
		r.mu.Unlock()
		el := time.Since(start).Seconds()
		avgJ, avgP := 0, 0
		if jpegs > 0 {
			avgJ = jpegBytes / jpegs
		}
		if pngs > 0 {
			avgP = pngBytes / pngs
		}
		t.Logf("dpr %g (%dx%d px): %d JPEG frames in %.1fs (%.0f fps, avg %d KB, %.1f MB/s), %d PNG keyframes (avg %d KB)",
			dpr, vw, vh, jpegs, el, float64(jpegs)/el, avgJ/1024, float64(jpegBytes)/el/1e6, pngs, avgP/1024)
		_, _ = r.h.CloseBrowserPage(r.ctx, connect.NewRequest(&browserv1.CloseBrowserPageRequest{PageId: ps.id}))
	}
}

func meanAbsDiff(a, b image.Image, r image.Rectangle) float64 {
	var s float64
	var n int
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			r1, g1, b1, _ := a.At(x, y).RGBA()
			r2, g2, b2, _ := b.At(x, y).RGBA()
			s += math.Abs(float64(r1>>8)-float64(r2>>8)) + math.Abs(float64(g1>>8)-float64(g2>>8)) + math.Abs(float64(b1>>8)-float64(b2>>8))
			n += 3
		}
	}
	return s / float64(n)
}

func luma(img image.Image, x, y int) float64 {
	r, g, b, _ := img.At(x, y).RGBA()
	return (0.299*float64(r) + 0.587*float64(g) + 0.114*float64(b)) / 257
}

// edgeEnergy is the mean luma gradient over r: higher = crisper edges.
func edgeEnergy(img image.Image, r image.Rectangle) float64 {
	var s float64
	n := 0
	for y := r.Min.Y; y < r.Max.Y-1; y++ {
		for x := r.Min.X; x < r.Max.X-1; x++ {
			s += math.Abs(luma(img, x+1, y)-luma(img, x, y)) + math.Abs(luma(img, x, y+1)-luma(img, x, y))
			n++
		}
	}
	return s / float64(n)
}

// bilinearUpscale stretches an image the way a browser stretches a canvas bitmap.
func bilinearUpscale(src image.Image, f float64) image.Image {
	b := src.Bounds()
	w, h := int(math.Round(float64(b.Dx())*f)), int(math.Round(float64(b.Dy())*f))
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	at := func(x, y int) (float64, float64, float64) {
		x, y = min(max(x, 0), b.Dx()-1), min(max(y, 0), b.Dy()-1)
		r, g, bb, _ := src.At(x, y).RGBA()
		return float64(r >> 8), float64(g >> 8), float64(bb >> 8)
	}
	for y := 0; y < h; y++ {
		sy := (float64(y)+0.5)/f - 0.5
		y0 := int(math.Floor(sy))
		fy := sy - float64(y0)
		for x := 0; x < w; x++ {
			sx := (float64(x)+0.5)/f - 0.5
			x0 := int(math.Floor(sx))
			fx := sx - float64(x0)
			r00, g00, b00 := at(x0, y0)
			r10, g10, b10 := at(x0+1, y0)
			r01, g01, b01 := at(x0, y0+1)
			r11, g11, b11 := at(x0+1, y0+1)
			mix := func(a, b, c, d float64) uint8 {
				return uint8((a*(1-fx)+b*fx)*(1-fy) + (c*(1-fx)+d*fx)*fy + 0.5)
			}
			dst.Set(x, y, color.RGBA{mix(r00, r10, r01, r11), mix(g00, g10, g01, g11), mix(b00, b10, b01, b11), 255})
		}
	}
	return dst
}

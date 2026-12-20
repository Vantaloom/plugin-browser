package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"math"
	"time"

	"vantaloom.dev/plugins/browser/cdp"
)

// A page is rendered at the density of the screen the workbench shows it on (L48), so its picture is as sharp as a
// normal browser window there. The browser runs with --force-device-scale-factor=1 for every page; emulating a device
// scale factor alone only reaches Page.captureScreenshot, not the screencast (Chromium keeps the real factor in the
// compositor). So each page permanently gets what captureScreenshot applies while it captures under emulation:
//
//   - Emulation.setDeviceMetricsOverride{width, height: the CSS viewport; deviceScaleFactor and scale: the dpr;
//     dontSetVisibleSize}: the page lays out at the CSS viewport and sees window.devicePixelRatio = dpr;
//   - Emulation.setVisibleSize{the viewport in device pixels}: the view, and every screencast frame, is that big.
//
// The view is then measured in device pixels: Input.dispatchMouseEvent positions are CSS pixels × dpr (wheel deltas
// stay CSS pixels). Nothing else may resize the page's window afterwards — a window resize puts the view back to the
// window's size — so the window is left alone.

// deviceMetrics is how a page is rendered: its CSS viewport and the density of the screen showing it.
type deviceMetrics struct {
	cssW, cssH uint32
	dpr        float64
}

const (
	minViewportCSS = 64
	// maxViewSidePx bounds the view in device pixels (Chromium's largest surface side).
	maxViewSidePx = 16384
	// screencastJPEGQuality is the quality of the frames sent while the page moves; once it settles a lossless PNG
	// keyframe replaces them (screencast.go).
	screencastJPEGQuality = 82
	// A frame that matches neither the current nor the previous metrics, this long after the metrics were applied,
	// means something resized the view behind our back: the metrics are applied again (at most once per reassertEvery).
	metricsSettleTime = time.Second
	reassertEvery     = 2 * time.Second
)

var errViewportArgument = errors.New("invalid viewport")

// newDeviceMetrics checks a viewport: CSS sizes of at least 64, a finite positive dpr (0 = not given = 1), a view no
// larger than maxViewSidePx on either side.
func newDeviceMetrics(cssW, cssH uint32, dpr float64) (deviceMetrics, error) {
	if dpr == 0 {
		dpr = 1
	}
	if math.IsNaN(dpr) || math.IsInf(dpr, 0) || dpr < 0 {
		return deviceMetrics{}, fmt.Errorf("%w: device pixel ratio %v", errViewportArgument, dpr)
	}
	if cssW < minViewportCSS || cssH < minViewportCSS {
		return deviceMetrics{}, fmt.Errorf("%w: %dx%d CSS px is below %dx%d", errViewportArgument, cssW, cssH, minViewportCSS, minViewportCSS)
	}
	m := deviceMetrics{cssW: cssW, cssH: cssH, dpr: dpr}
	if w, h := m.viewSize(); w > maxViewSidePx || h > maxViewSidePx || w < 1 || h < 1 {
		return deviceMetrics{}, fmt.Errorf("%w: %dx%d CSS px at %gx is a %dx%d device-pixel view (limit %d)", errViewportArgument, cssW, cssH, dpr, w, h, maxViewSidePx)
	}
	return m, nil
}

func (m deviceMetrics) isZero() bool { return m == deviceMetrics{} }

// viewSize is the viewport in device pixels, rounded down: when Chromium re-sizes the view by itself (it does while a
// page is being set up and navigated, measured in L48) it floors CSS × scale, so asking for the same keeps the two
// from fighting over the last pixel.
func (m deviceMetrics) viewSize() (int, int) {
	return int(math.Floor(float64(m.cssW)*m.dpr + 1e-9)), int(math.Floor(float64(m.cssH)*m.dpr + 1e-9))
}

func (m deviceMetrics) overrideParams() map[string]any {
	return map[string]any{
		"width":              int(m.cssW),
		"height":             int(m.cssH),
		"deviceScaleFactor":  m.dpr,
		"scale":              m.dpr,
		"dontSetVisibleSize": true,
		"screenWidth":        int(m.cssW),
		"screenHeight":       int(m.cssH),
		"mobile":             false,
	}
}

func (m deviceMetrics) visibleSizeParams() map[string]any {
	w, h := m.viewSize()
	return map[string]any{"width": w, "height": h}
}

// toView turns a point in the page's CSS viewport into the view's coordinates (device pixels). Before any metrics are
// applied the view is the CSS viewport.
func (m deviceMetrics) toView(x, y float64) (float64, float64) {
	if m.dpr <= 0 {
		return x, y
	}
	return x * m.dpr, y * m.dpr
}

// matchesImage: an image of w × h pixels shows this view (Chromium rounds the view to whole pixels its own way: allow 1).
func (m deviceMetrics) matchesImage(w, h int) bool {
	if m.isZero() {
		return false
	}
	vw, vh := m.viewSize()
	return abs(w-vw) <= 1 && abs(h-vh) <= 1
}

// matchesScaled: an image of w × h pixels shows this view captured at share s of its device pixels (s < 1 is a
// smaller rung of the adaptive picture, adaptive_capture.go; Chromium fits the size to the cap: allow 2).
func (m deviceMetrics) matchesScaled(w, h int, s float64) bool {
	if s <= 0 || s >= 1 {
		return m.matchesImage(w, h)
	}
	if m.isZero() {
		return false
	}
	vw, vh := m.viewSize()
	return abs(w-int(float64(vw)*s)) <= 2 && abs(h-int(float64(vh)*s)) <= 2
}

// frameGeometry tells which metrics and which share of the device pixels a w × h screencast frame was made with: the
// current or previous metrics, the current or previous stream's scale (frames of the old ones may still be on their
// way). ok = false: none (the frame's geometry is unknown, it must not be shown).
func frameGeometry(w, h int, cur, prev deviceMetrics, scales ...float64) (deviceMetrics, float64, bool) {
	for _, m := range [...]deviceMetrics{cur, prev} {
		for _, s := range scales {
			if m.matchesScaled(w, h, s) {
				return m, s, true
			}
		}
	}
	return deviceMetrics{}, 0, false
}

// frameDensity is the image pixels per CSS pixel of a w-pixel-wide frame made with m at share s of the device pixels.
func frameDensity(m deviceMetrics, w int, s float64) float64 {
	if s <= 0 || s >= 1 {
		return m.dpr
	}
	vw, _ := m.viewSize()
	return m.dpr * float64(w) / float64(vw)
}

// frameMetrics tells which metrics a full-size w × h frame was rendered with: the current ones, or the previous ones
// for a frame already on its way when they changed. ok = false: neither.
func frameMetrics(w, h int, cur, prev deviceMetrics) (deviceMetrics, bool) {
	if cur.matchesImage(w, h) {
		return cur, true
	}
	if prev.matchesImage(w, h) {
		return prev, true
	}
	return deviceMetrics{}, false
}

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

// applyDeviceMetrics renders the page with m (see the top of this file). The page's metrics are switched before the
// calls go out, so input sent meanwhile and frames rendered with m are read with m.
func (h *Handler) applyDeviceMetrics(ctx context.Context, br *cdp.Browser, ps *pageSession, m deviceMetrics) error {
	ps.mu.Lock()
	sid := ps.sessionID
	if sid == "" {
		ps.mu.Unlock()
		return nil
	}
	if ps.metrics != m {
		ps.prevMetrics = ps.metrics
		ps.metrics = m
	}
	ps.metricsAt = time.Now()
	ps.mu.Unlock()

	if err := br.Call(ctx, sid, "Emulation.setDeviceMetricsOverride", m.overrideParams(), nil); err != nil {
		return fmt.Errorf("render page %s at %dx%d CSS px, %gx: %w", ps.id, m.cssW, m.cssH, m.dpr, err)
	}
	if err := br.Call(ctx, sid, "Emulation.setVisibleSize", m.visibleSizeParams(), nil); err != nil {
		w, ht := m.viewSize()
		return fmt.Errorf("size page %s to %dx%d device px: %w", ps.id, w, ht, err)
	}
	return nil
}

// applyViewportAndZoom renders the page at the workbench's viewport and dpr, then applies the page zoom.
func (h *Handler) applyViewportAndZoom(ctx context.Context, br *cdp.Browser, ps *pageSession, w, ht uint32, dpr, zoom float64) error {
	m, err := newDeviceMetrics(w, ht, dpr)
	if err != nil {
		return err
	}
	if err := h.applyDeviceMetrics(ctx, br, ps, m); err != nil {
		return err
	}
	ps.mu.Lock()
	sid := ps.sessionID
	ps.mu.Unlock()
	if sid == "" {
		return nil
	}
	if zoom <= 0 {
		zoom = 1
	}
	if err := br.Call(ctx, sid, "Emulation.setPageScaleFactor", map[string]any{"pageScaleFactor": zoom}, nil); err != nil {
		return fmt.Errorf("zoom page %s to %g: %w", ps.id, zoom, err)
	}
	return nil
}

// viewPoint is (x, y) of the page's CSS viewport in the view's coordinates, for Input.dispatchMouseEvent.
func (p *pageSession) viewPoint(x, y float64) (float64, float64) {
	p.mu.Lock()
	m := p.metrics
	p.mu.Unlock()
	return m.toView(x, y)
}

// mouseEventParams is Input.dispatchMouseEvent for a point of the page's CSS viewport; extra adds the other fields.
func (p *pageSession) mouseEventParams(typ string, x, y float64, extra map[string]any) map[string]any {
	vx, vy := p.viewPoint(x, y)
	params := map[string]any{"type": typ, "x": vx, "y": vy}
	for k, v := range extra {
		params[k] = v
	}
	return params
}

// onUnmatchedFrame handles a frame whose size fits neither the current nor the previous metrics. Right after a change
// that is a frame from an older one (dropped); long after, the view was resized by something else: apply the metrics
// again so the frames come back to the expected size.
func (h *Handler) onUnmatchedFrame(br *cdp.Browser, ps *pageSession, w, ht int) {
	ps.mu.Lock()
	m := ps.metrics
	now := time.Now()
	stale := !m.isZero() && now.Sub(ps.metricsAt) > metricsSettleTime && now.Sub(ps.metricsReassertAt) > reassertEvery
	if stale {
		ps.metricsReassertAt = now
	}
	ps.mu.Unlock()
	if !stale || br == nil {
		return
	}
	vw, vh := m.viewSize()
	log.Printf("[browser] page %s: a %dx%d frame does not fit its %dx%d view; rendering it at %dx%d CSS px, %gx again", ps.id, w, ht, vw, vh, m.cssW, m.cssH, m.dpr)
	go func() {
		ctx, cancel := context.WithTimeout(h.rootCtx, 3*time.Second)
		defer cancel()
		if err := h.applyDeviceMetrics(ctx, br, ps, m); err != nil {
			log.Printf("[browser] page %s: %v", ps.id, err)
		}
	}()
}

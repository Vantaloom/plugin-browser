package service

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"hash/maphash"
	"image"
	_ "image/jpeg" // screencast frames
	_ "image/png"  // keyframes
	"log"
	"slices"
	"sync"
	"time"

	"connectrpc.com/connect"

	"vantaloom.dev/plugins/browser/cdp"
	browserv1 "vantaloom.dev/proto/gen/vantaloom/plugins/browser/v1"
)

// frameHashSeed keys the digest of the last frame sent per page (see decodeAndBroadcastScreencastFrame).
var frameHashSeed = maphash.MakeSeed()

type rawScreencastFrame struct {
	b64Data string
}

func (p *pageSession) ensureScreencastWorkerLocked(h *Handler) {
	if p.screencastCh == nil || p.screencastClosed {
		ch := make(chan rawScreencastFrame, 1)
		p.screencastCh = ch
		p.screencastClosed = false
		p.screencastCloseOnce = &sync.Once{}
		go h.runPageScreencastWorker(p, ch)
	}
}

func (p *pageSession) closeScreencast() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.closeScreencastLocked()
}

func (p *pageSession) closeScreencastLocked() {
	if p.screencastCh == nil {
		p.screencastClosed = true
		return
	}
	if p.screencastCloseOnce == nil {
		p.screencastCloseOnce = &sync.Once{}
	}
	ch := p.screencastCh
	p.screencastCloseOnce.Do(func() {
		p.screencastClosed = true
		close(ch)
	})
}

func (p *pageSession) enqueueScreencastFrame(b64Data string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.screencastClosed || p.screencastCh == nil {
		return
	}
	select {
	case p.screencastCh <- rawScreencastFrame{b64Data: b64Data}:
	default:
		select {
		case <-p.screencastCh:
			p.totalDroppedFrames++
		default:
		}
		select {
		case p.screencastCh <- rawScreencastFrame{b64Data: b64Data}:
		default:
		}
	}
}

func (h *Handler) syncScreencast(ctx context.Context, br *cdp.Browser, ps *pageSession) {
	ps.captureMu.Lock()
	defer ps.captureMu.Unlock()
	ps.mu.Lock()
	sid := ps.sessionID
	vis := ps.visible && !ps.crashed && (ps.url != "" || ps.loading || ps.openerID != "")
	m := ps.metrics
	already := ps.screencasting
	if !vis {
		ps.screencasting = false
	} else {
		ps.screencasting = true
		// A new stream (shown again, other size, other page) starts sharp and judges delivery afresh.
		ps.adapt.restart()
		ps.prevCaptureScale, ps.captureScale, ps.captureLevel = ps.captureScale, 1, 0
	}
	ps.mu.Unlock()

	if sid == "" || br == nil {
		return
	}
	if !vis {
		if already {
			_ = br.Call(ctx, sid, "Page.stopScreencast", nil, nil)
		}
		return
	}
	_ = br.Call(ctx, sid, "Page.bringToFront", nil, nil)
	_ = br.Call(ctx, sid, "Page.stopScreencast", nil, nil)
	_ = br.Call(ctx, sid, "Page.startScreencast", captureParams(0, m), nil)
}

// applyCaptureLevel restarts the page's screencast at rung level of the adaptive picture (adaptive_capture.go). It
// reports whether a stream was restarted. A failed restart is logged and the previous rung is put back.
func (h *Handler) applyCaptureLevel(br *cdp.Browser, ps *pageSession, level int) bool {
	ps.captureMu.Lock()
	defer ps.captureMu.Unlock()
	ps.mu.Lock()
	sid, m, prevLevel, prevScale := ps.sessionID, ps.metrics, ps.captureLevel, ps.captureScale
	streaming := ps.screencasting && ps.visible && !ps.crashed
	if !streaming || sid == "" || br == nil || level == prevLevel {
		ps.mu.Unlock()
		return false
	}
	// Known before the first frame of the new size can arrive (the restart takes about a millisecond).
	ps.prevCaptureScale, ps.captureScale = prevScale, captureLadder[level].scaleFor(m.dpr)
	ps.captureLevel = level
	ps.mu.Unlock()

	ctx, cancel := context.WithTimeout(h.rootCtx, 2*time.Second)
	defer cancel()
	err := restartScreencast(ctx, br, sid, captureParams(level, m))
	if err == nil {
		return true
	}
	log.Printf("[browser] page %s: picture rung %d: %v", ps.id, level, err)
	ps.mu.Lock()
	ps.captureScale, ps.captureLevel, ps.adapt.level = prevScale, prevLevel, prevLevel
	ps.mu.Unlock()
	if err := restartScreencast(ctx, br, sid, captureParams(prevLevel, m)); err != nil {
		log.Printf("[browser] page %s: back to picture rung %d: %v", ps.id, prevLevel, err)
	}
	return false
}

func restartScreencast(ctx context.Context, br *cdp.Browser, sid string, params map[string]any) error {
	if err := br.Call(ctx, sid, "Page.stopScreencast", nil, nil); err != nil {
		return err
	}
	return br.Call(ctx, sid, "Page.startScreencast", params, nil)
}

// streamScalesLocked: the shares of the device pixels frames may currently arrive at. ps.mu held.
func (ps *pageSession) streamScalesLocked() []float64 {
	scales := []float64{1}
	for _, s := range [...]float64{ps.captureScale, ps.prevCaptureScale} {
		if s > 0 && s < 1 && !slices.Contains(scales, s) {
			scales = append(scales, s)
		}
	}
	return scales
}

func (h *Handler) AckBrowserFrame(
	_ context.Context,
	req *connect.Request[browserv1.AckBrowserFrameRequest],
) (*connect.Response[browserv1.AckBrowserFrameResponse], error) {
	ps, err := h.getPage(req.Msg.GetPageId())
	if err != nil {
		return nil, connect.NewError(connect.CodeNotFound, err)
	}
	now := time.Now()
	ps.mu.Lock()
	if rtt, ok := ps.adapt.frameAcked(req.Msg.GetFrameSeq(), now); ok {
		ms := rtt.Milliseconds()
		if ms < 1 && rtt > 0 {
			ms = 1
		}
		ps.lastAckRttMs = uint32(ms)
	}
	held := ps.flow.ack(req.Msg.GetFrameSeq(), now)
	var seq uint64
	var snap frameTelemetrySnap
	if held != nil {
		ps.lastFrameHash, ps.lastFrameSent = held.hash, true
		seq = ps.frameSeq.Add(1)
		ps.flow.sent(seq, now, true)
		ps.adapt.frameSent(seq, len(held.data), now)
		snap = ps.telemetrySnapLocked()
	}
	ps.mu.Unlock()

	if held != nil {
		h.broadcast(framePayload(ps.id, seq, held.w, held.h, held.dpr, frameMimeJPEG, held.data, snap))
	}
	return connect.NewResponse(&browserv1.AckBrowserFrameResponse{}), nil
}

const (
	frameMimeJPEG = "image/jpeg"
	frameMimePNG  = "image/png"
)

// imageSize reads the pixel size from an encoded frame's header.
func imageSize(data []byte) (int, int, error) {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return 0, 0, err
	}
	if cfg.Width <= 0 || cfg.Height <= 0 {
		return 0, 0, fmt.Errorf("empty %dx%d image", cfg.Width, cfg.Height)
	}
	return cfg.Width, cfg.Height, nil
}

type frameTelemetrySnap struct {
	sourceTotal  uint64
	droppedTotal uint64
	lastAckRttMs uint32
}

func (p *pageSession) telemetrySnapLocked() frameTelemetrySnap {
	return frameTelemetrySnap{
		sourceTotal:  p.totalSourceFrames,
		droppedTotal: p.totalDroppedFrames,
		lastAckRttMs: p.lastAckRttMs,
	}
}

// framePayload labels a w × ht picture of density dpr (image pixels per CSS pixel) plus live transport counters.
func framePayload(
	pageID string,
	seq uint64,
	w, ht int,
	dpr float64,
	mime string,
	data []byte,
	tel frameTelemetrySnap,
) *browserv1.StreamBrowserEventsResponse {
	return &browserv1.StreamBrowserEventsResponse{
		Kind: browserv1.BrowserEventKind_BROWSER_EVENT_KIND_FRAME,
		Frame: &browserv1.BrowserFramePayload{
			PageId:             pageID,
			FrameSeq:           seq,
			Width:              uint32(w),
			Height:             uint32(ht),
			Dpr:                dpr,
			ImageData:          data,
			MimeType:           mime,
			SourceFramesTotal:  tel.sourceTotal,
			DroppedFramesTotal: tel.droppedTotal,
			LastAckRttMs:       tel.lastAckRttMs,
		},
	}
}

func (h *Handler) runPageScreencastWorker(ps *pageSession, ch <-chan rawScreencastFrame) {
	for {
		select {
		case <-h.rootCtx.Done():
			return
		case raw, ok := <-ch:
			if !ok {
				return
			}
			h.mu.RLock()
			br := h.browser
			stillOpen := h.pages[ps.id] == ps
			h.mu.RUnlock()
			if !stillOpen {
				return
			}
			h.decodeAndBroadcastScreencastFrame(br, ps, raw.b64Data)
		}
	}
}

func (h *Handler) decodeAndBroadcastScreencastFrame(br *cdp.Browser, ps *pageSession, b64Data string) {
	jpegBytes, err := base64.StdEncoding.DecodeString(b64Data)
	if err != nil || len(jpegBytes) == 0 {
		return
	}
	w, ht, err := imageSize(jpegBytes)
	if err != nil {
		log.Printf("[browser] page %s: unreadable screencast frame: %v", ps.id, err)
		return
	}

	ps.mu.Lock()
	if ps.screencastClosed || ps.crashed {
		ps.mu.Unlock()
		return
	}
	prev := ps.prevMetrics
	if !ps.metricsAt.IsZero() && time.Since(ps.metricsAt) > metricsSettleTime {
		prev = deviceMetrics{}
	}
	m, scale, ok := frameGeometry(w, ht, ps.metrics, prev, ps.streamScalesLocked()...)
	if !ok {
		ps.mu.Unlock()
		h.onUnmatchedFrame(br, ps, w, ht)
		return
	}
	dpr := frameDensity(m, w, scale)
	// The same picture as the last one sent changes nothing. Capturing a keyframe makes Chromium redraw, and that
	// redraw comes back here as an identical frame: sending it would put the lossy JPEG back over the keyframe and
	// re-arm the settle timer below, i.e. a keyframe every ~150 ms on a page that is not moving at all.
	sum := maphash.Bytes(frameHashSeed, jpegBytes)
	if ps.lastFrameSent && ps.lastFrameHash == sum {
		// The page is back to what the views already have: a picture still waiting for a slot is out of date.
		ps.flow.held = nil
		ps.mu.Unlock()
		return
	}

	if ps.settleRestart {
		// The first frame of the stream restarted at rung 0 when the page settled: the page still rests, the
		// keyframe can follow right after it.
		ps.settleRestart = false
		h.armSettleAfterLocked(br, ps, settleAfterRestart)
	} else {
		h.armSettleLocked(br, ps)
	}
	now := time.Now()
	ps.totalSourceFrames++
	ps.adapt.sourceFrame(now)
	level, rungChanged := ps.captureLevel, false
	if !h.pinFullPicture.Load() {
		level, rungChanged = ps.adapt.evaluate(now)
		ps.flow.window = ps.adapt.flowWindow()
	} else {
		ps.flow.window = 0 // before L60: rung 0, two frames out
	}
	watched := h.subscriberCount() > 0
	if !ps.flow.admit(now, watched) {
		// The views have not drawn what they have: this one waits (replacing any older one) for the next ack.
		if ps.flow.held != nil {
			ps.adapt.undeliveredFrame()
			ps.totalDroppedFrames++
		}
		ps.flow.hold(&heldFrame{data: jpegBytes, w: w, h: ht, dpr: dpr, hash: sum})
		ps.mu.Unlock()
		if rungChanged {
			go h.applyCaptureLevel(br, ps, level)
		}
		return
	}
	if ps.flow.held != nil {
		ps.adapt.undeliveredFrame() // this newer frame goes out instead
		ps.totalDroppedFrames++
	}
	ps.lastFrameHash, ps.lastFrameSent = sum, true
	seq := ps.frameSeq.Add(1)
	ps.flow.sent(seq, now, watched)
	if watched {
		ps.adapt.frameSent(seq, len(jpegBytes), now)
	}
	snap := ps.telemetrySnapLocked()
	ps.mu.Unlock()
	if rungChanged {
		go h.applyCaptureLevel(br, ps, level)
	}

	h.broadcast(framePayload(ps.id, seq, w, ht, dpr, frameMimeJPEG, jpegBytes, snap))
}

// settleDelay: this long without a new screencast frame and the page has settled: a lossless keyframe follows.
// 220ms prevents mid-gesture wheel/trackpad scroll pauses from firing premature lossless PNG captures while
// snapping to crisp device-pixel text right after scrolling stops.
// settleAfterRestart: the wait after the first frame of a stream restarted at rung 0 on settling (adaptive picture).
const (
	settleDelay        = 220 * time.Millisecond
	settleAfterRestart = 30 * time.Millisecond
)

// armSettleLocked (re)starts the page's settle timer. ps.mu held.
func (h *Handler) armSettleLocked(br *cdp.Browser, ps *pageSession) {
	h.armSettleAfterLocked(br, ps, settleDelay)
}

func (h *Handler) armSettleAfterLocked(br *cdp.Browser, ps *pageSession, delay time.Duration) {
	if ps.settleTimer != nil {
		ps.settleTimer.Stop()
	}
	if br == nil {
		return
	}
	ps.settleTimer = time.AfterFunc(delay, func() {
		ps.mu.Lock()
		back := ps.adapt.settle()
		ps.mu.Unlock()
		if back && h.applyCaptureLevel(br, ps, 0) {
			// Back to device pixels first. The restarted stream sends the resting page once (measured: within ~50 ms):
			// that frame goes out and the keyframe follows settleAfterRestart later. Armed here as well in case the
			// frame equals what the views have and is dropped.
			ps.mu.Lock()
			ps.settleRestart = true
			h.armSettleLocked(br, ps)
			ps.mu.Unlock()
			return
		}
		ctx, cancel := context.WithTimeout(h.rootCtx, 2*time.Second)
		defer cancel()
		h.captureCrispKeyframe(ctx, br, ps)
	})
}

// captureCrispKeyframe sends a lossless picture of the page once it has settled (and when a view first needs one):
// the screencast's JPEG is fine while things move, not for reading text at rest. A picture taken while the page
// changed is dropped — its metrics changed, or a newer frame went out (or waits) meanwhile: sending it would take the
// views back to older content; the newer frames re-arm the settle timer and a fresh keyframe follows.
func (h *Handler) captureCrispKeyframe(ctx context.Context, br *cdp.Browser, ps *pageSession) {
	ps.mu.Lock()
	sid := ps.sessionID
	vis := ps.visible && !ps.crashed && (ps.url != "" || ps.loading || ps.openerID != "")
	m := ps.metrics
	before := ps.frameSeq.Load()
	ps.mu.Unlock()

	if !vis || sid == "" || br == nil || m.isZero() {
		return
	}
	var shot struct {
		Data string `json:"data"`
	}
	if err := br.Call(ctx, sid, "Page.captureScreenshot", map[string]any{
		"format":                "png",
		"optimizeForSpeed":      true,
		"captureBeyondViewport": false,
	}, &shot); err != nil || shot.Data == "" {
		return
	}
	pngBytes, err := base64.StdEncoding.DecodeString(shot.Data)
	if err != nil || len(pngBytes) == 0 {
		return
	}
	w, ht, err := imageSize(pngBytes)
	if err != nil {
		log.Printf("[browser] page %s: unreadable keyframe: %v", ps.id, err)
		return
	}
	ps.mu.Lock()
	current := ps.metrics == m && ps.frameSeq.Load() == before && ps.flow.held == nil
	var snap frameTelemetrySnap
	if current && m.matchesImage(w, ht) {
		ps.totalSourceFrames++
		snap = ps.telemetrySnapLocked()
	}
	ps.mu.Unlock()
	if !current || !m.matchesImage(w, ht) {
		return
	}
	seq := ps.frameSeq.Add(1)
	h.broadcast(framePayload(ps.id, seq, w, ht, m.dpr, frameMimePNG, pngBytes, snap))
}

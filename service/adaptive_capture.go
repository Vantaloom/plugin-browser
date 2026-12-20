package service

import (
	"slices"
	"time"
)

// The picture adapts to what the views can take while the page moves (L60): when frames go undelivered or arrive
// late the screencast steps down to smaller, more compressed frames for a higher frame rate; when delivery is easy it
// steps back up; when the page settles it returns to device pixels and the lossless keyframe (L48).
//
// The decisions follow RustDesk's video QoS (src/server/video_qos.rs): it judges each viewer by the delay in excess
// of a windowed-minimum baseline (RttCalculator) — under 50 ms is good, 150 ms or more is bad — lowers after two bad
// samples in a row (at once when it is severe), recovers gradually, and rolls back a restore that congests right away
// (RESTORE_GUARD_SAMPLES). The flow itself is paced by the views' acks like RDP's graphics pipeline
// (RDPGFX_FRAME_ACKNOWLEDGE_PDU). Everything here is measured from delivery — when a frame went out, when the views
// acked it, how many of Chromium's frames never went out — so it works the same once frames cross machines.

// captureLevel is one rung of the ladder: the share of the view's device pixels and the JPEG quality of the frames
// streamed while the page moves.
type captureLevel struct {
	scale   float64
	quality int
}

// captureLadder: each rung costs roughly half the one above (pixels × quality); rung 0 is L48's device pixels.
var captureLadder = [...]captureLevel{
	{1, screencastJPEGQuality},
	{0.75, 70},
	{0.5, 60},
	{0.35, 50},
}

const (
	// minCaptureDensity: never coarser than this many frame pixels per CSS pixel (text stays legible in motion).
	minCaptureDensity = 0.5

	// adaptTick: how often delivery is judged while the page moves (a scroll gesture lasts 1-2 s; RustDesk judges
	// per delay probe, about a second, which is too slow for that).
	adaptTick = 250 * time.Millisecond
	// adaptMinFrames: a tick with fewer of Chromium's frames says little (the page barely moved).
	adaptMinFrames = 4
	// adaptBaselineWindow: the baseline is the smallest send->ack delay seen this long (network + a light frame).
	adaptBaselineWindow = 5 * time.Second

	// Verdicts per tick, from the share of Chromium's frames that never went out and the delay over the baseline:
	//   severe  excess >= 150 ms (RustDesk's DELAY_THRESHOLD_150MS), or >= 60% undelivered while frames queue,
	//           or a frame out 300 ms without an ack (the view is stuck behind);
	//   latency-bound  >= 10% undelivered but no queueing (excess < 20 ms): too few frames in flight, not too heavy;
	//   bad     >= 10% undelivered while frames queue (excess >= 20 ms), or excess >= 50 ms (RustDesk: under 50 ms
	//           is good) — a bottleneck: the link or the view cannot carry this much;
	//   good    < 10% undelivered and excess < 20 ms.
	severeUndelivered = 0.6
	severeExcess      = 150 * time.Millisecond
	severeAckAge      = 300 * time.Millisecond
	badExcess         = 50 * time.Millisecond
	goodUndelivered   = 0.1
	goodExcess        = 20 * time.Millisecond

	badTicksToLower  = 2 // RustDesk lowers after two bad replies in a row
	goodTicksToRaise = 4 // a second of easy delivery per rung up
	// A rung restored and congested again within restoreGuard needs twice the good time next (up to maxRaiseTicks).
	restoreGuard  = time.Second
	maxRaiseTicks = 16

	// maxFlowWindow bounds the frames out at once. The window starts at frameWindowSize (L52) and widens one at a
	// time while frames go undelivered although each one still arrives as fast as the baseline (latency-bound: a long
	// link, where a fixed two would cap a 100 ms path at 20 fps whatever the frame size); it narrows again when delays
	// rise (frames queue at a bottleneck: more of them in flight would only wait longer).
	maxFlowWindow = 8
)

// flowWindow is how many frames may be out at once on this delivery path.
func (a *adaptiveCapture) flowWindow() int {
	if a.window == 0 {
		return frameWindowSize
	}
	return a.window
}

// scaleFor is the rung's share of the device pixels at density dpr, floored at minCaptureDensity.
func (l captureLevel) scaleFor(dpr float64) float64 {
	if l.scale >= 1 || dpr <= 0 {
		return 1
	}
	return min(1, max(l.scale, minCaptureDensity/dpr))
}

// captureParams is Page.startScreencast for rung level at metrics m. Rung 0 has no size cap (see
// deviceMetrics.viewSize: Chromium floors the last pixel under one).
func captureParams(level int, m deviceMetrics) map[string]any {
	l := captureLadder[level]
	p := map[string]any{"format": "jpeg", "quality": l.quality, "everyNthFrame": 1}
	if s := l.scaleFor(m.dpr); s < 1 && !m.isZero() {
		vw, vh := m.viewSize()
		p["maxWidth"], p["maxHeight"] = max(1, int(float64(vw)*s)), max(1, int(float64(vh)*s))
	}
	return p
}

type adaptVerdict int

const (
	verdictNeutral adaptVerdict = iota
	verdictGood
	verdictLatencyBound // frames go undelivered, yet each arrives as fast as ever: too few in flight, not too heavy
	verdictBad
	verdictSevere
)

type sentFrame struct {
	at    time.Time
	bytes int
}

type ackSample struct {
	at    time.Time
	delay time.Duration
}

// adaptiveCapture is one page's controller. Not safe for concurrent use (the page's mutex guards it).
type adaptiveCapture struct {
	level       int
	window      int // frames allowed out at once (0 = frameWindowSize)
	bad, good   int
	raiseTicks  int // good ticks needed for the next rung up (goodTicksToRaise, doubled by the restore guard)
	lastRaise   time.Time
	tickStart   time.Time
	source      int // Chromium frames this tick
	undelivered int // of those, replaced by a newer one before they could go out
	tickDelays  []time.Duration
	tickBytes   int
	sent        map[uint64]sentFrame
	acks        []ackSample // within adaptBaselineWindow
}

// sourceFrame: Chromium produced a frame of the moving page.
func (a *adaptiveCapture) sourceFrame(now time.Time) {
	if a.tickStart.IsZero() {
		a.tickStart = now
	}
	a.source++
}

// undeliveredFrame: a frame was replaced by a newer one before it could go out (the views were behind).
func (a *adaptiveCapture) undeliveredFrame() { a.undelivered++ }

// frameSent: screencast frame seq of n bytes went out to the views.
func (a *adaptiveCapture) frameSent(seq uint64, n int, now time.Time) {
	if a.sent == nil {
		a.sent = map[uint64]sentFrame{}
	}
	a.sent[seq] = sentFrame{at: now, bytes: n}
}

// frameAcked: the views drew everything up to seq. Returns the round-trip delay of seq when measured.
func (a *adaptiveCapture) frameAcked(seq uint64, now time.Time) (time.Duration, bool) {
	var measured time.Duration
	var hasMeasured bool
	for s, f := range a.sent {
		if s > seq {
			continue
		}
		if s == seq {
			d := now.Sub(f.at)
			if d < 0 {
				d = 0
			}
			a.tickDelays = append(a.tickDelays, d)
			a.acks = append(a.acks, ackSample{at: now, delay: d})
			measured, hasMeasured = d, true
		}
		a.tickBytes += f.bytes
		delete(a.sent, s)
	}
	return measured, hasMeasured
}

func (a *adaptiveCapture) baseline(now time.Time) (time.Duration, bool) {
	a.acks = slices.DeleteFunc(a.acks, func(s ackSample) bool { return now.Sub(s.at) > adaptBaselineWindow })
	if len(a.acks) == 0 {
		return 0, false
	}
	b := a.acks[0].delay
	for _, s := range a.acks[1:] {
		b = min(b, s.delay)
	}
	return b, true
}

// verdict judges the tick that ends now.
func (a *adaptiveCapture) verdict(now time.Time) adaptVerdict {
	var oldest time.Duration
	for s, f := range a.sent {
		age := now.Sub(f.at)
		if age > 4*severeAckAge { // a view that went away: forget it rather than judge it forever
			delete(a.sent, s)
			continue
		}
		oldest = max(oldest, age)
	}
	if oldest >= severeAckAge {
		return verdictSevere
	}
	if a.source < adaptMinFrames {
		return verdictNeutral
	}
	share := float64(a.undelivered) / float64(a.source)
	var excess time.Duration
	if len(a.tickDelays) > 0 {
		d := slices.Clone(a.tickDelays)
		slices.Sort(d)
		if base, ok := a.baseline(now); ok {
			excess = d[len(d)/2] - base
		}
	}
	switch {
	case excess >= severeExcess:
		return verdictSevere
	case share >= goodUndelivered && excess < goodExcess:
		return verdictLatencyBound
	case share >= severeUndelivered:
		return verdictSevere
	case share >= goodUndelivered || excess >= badExcess:
		return verdictBad
	case excess < goodExcess:
		return verdictGood
	}
	return verdictNeutral
}

// evaluate closes the tick when it is due and moves along the ladder. It returns the rung to stream at and whether it
// changed.
func (a *adaptiveCapture) evaluate(now time.Time) (int, bool) {
	if a.tickStart.IsZero() || now.Sub(a.tickStart) < adaptTick {
		return a.level, false
	}
	v := a.verdict(now)
	a.tickStart, a.source, a.undelivered, a.tickDelays, a.tickBytes = now, 0, 0, a.tickDelays[:0], 0
	if a.raiseTicks == 0 {
		a.raiseTicks = goodTicksToRaise
	}
	latencyBound := v == verdictLatencyBound
	if latencyBound {
		if a.flowWindow() < maxFlowWindow {
			a.window = a.flowWindow() + 1
			a.bad, a.good = 0, 0
			return a.level, false
		}
		v = verdictBad // as wide as it goes: the frames themselves must get lighter
	}
	if (v == verdictBad || v == verdictSevere) && !latencyBound {
		a.window = max(frameWindowSize, a.flowWindow()-1) // frames queue: fewer in flight
	}
	switch v {
	case verdictSevere:
		a.bad, a.good = 0, 0
		return a.lower(now)
	case verdictBad:
		a.good = 0
		a.bad++
		if a.bad >= badTicksToLower {
			a.bad = 0
			return a.lower(now)
		}
	case verdictGood:
		a.bad = 0
		a.good++
		if a.good >= a.raiseTicks && a.level > 0 {
			a.good = 0
			a.level--
			a.lastRaise = now
			return a.level, true
		}
	default:
		a.bad, a.good = 0, 0
	}
	return a.level, false
}

func (a *adaptiveCapture) lower(now time.Time) (int, bool) {
	if a.level >= len(captureLadder)-1 {
		return a.level, false
	}
	if !a.lastRaise.IsZero() && now.Sub(a.lastRaise) < restoreGuard {
		// The rung just restored could not be held: wait longer before trying it again.
		a.raiseTicks = min(maxRaiseTicks, a.raiseTicks*2)
	}
	a.level++
	return a.level, true
}

// settle: the page stopped moving. Back to rung 0 (device pixels); reports whether that is a change.
func (a *adaptiveCapture) settle() bool {
	changed := a.level != 0
	*a = adaptiveCapture{sent: a.sent, acks: a.acks, window: a.window}
	return changed
}

// restart forgets the delivery history (new stream: other size, other view), back at rung 0.
func (a *adaptiveCapture) restart() { *a = adaptiveCapture{} }

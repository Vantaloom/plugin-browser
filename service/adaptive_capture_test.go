package service

import (
	"testing"
	"time"
)

// tick feeds one adaptTick: source frames of which undelivered never went out, and frames acked after the given
// delays; it returns evaluate's result at the end of the tick.
func tick(a *adaptiveCapture, now *time.Time, seq *uint64, source, undelivered int, delays ...time.Duration) (int, bool) {
	start := *now
	for range source {
		a.sourceFrame(start)
	}
	for range undelivered {
		a.undeliveredFrame()
	}
	for _, d := range delays {
		*seq++
		a.frameSent(*seq, 1000, start)
		a.frameAcked(*seq, start.Add(d))
	}
	*now = start.Add(adaptTick)
	return a.evaluate(*now)
}

func ms(n int) time.Duration { return time.Duration(n) * time.Millisecond }

func fastAcks(n int, d time.Duration) []time.Duration {
	out := make([]time.Duration, n)
	for i := range out {
		out[i] = d
	}
	return out
}

func TestAdaptLowersAfterTwoBadTicksAndAtOnceWhenSevere(t *testing.T) {
	var a adaptiveCapture
	now, seq := time.Unix(1000, 0), uint64(0)
	tick(&a, &now, &seq, 15, 0, fastAcks(15, ms(10))...) // baseline 10 ms
	// 40% undelivered and 30 ms over the baseline: frames queue at a bottleneck.
	if l, ch := tick(&a, &now, &seq, 15, 6, fastAcks(9, ms(40))...); ch || l != 0 {
		t.Fatalf("one bad tick must not lower yet: %d %v", l, ch)
	}
	if l, ch := tick(&a, &now, &seq, 15, 6, fastAcks(9, ms(40))...); !ch || l != 1 {
		t.Fatalf("second bad tick lowers one rung: %d %v", l, ch)
	}
	if l, ch := tick(&a, &now, &seq, 15, 10, fastAcks(5, ms(40))...); !ch || l != 2 {
		t.Fatalf("severe (67%% undelivered, delayed) lowers at once: %d %v", l, ch)
	}
	if l, ch := tick(&a, &now, &seq, 15, 0, fastAcks(15, ms(200))...); !ch || l != 3 {
		t.Fatalf("190 ms over the baseline is severe: %d %v", l, ch)
	}
	if l, ch := tick(&a, &now, &seq, 15, 12, fastAcks(3, ms(40))...); ch || l != 3 {
		t.Fatalf("the bottom rung stays: %d %v", l, ch)
	}
}

func TestAdaptRaisesAfterASecondOfGoodDeliveryAndGuardsRestores(t *testing.T) {
	a := adaptiveCapture{level: 2}
	now, seq := time.Unix(1000, 0), uint64(0)
	for i := range goodTicksToRaise - 1 {
		if _, ch := tick(&a, &now, &seq, 15, 0, fastAcks(15, ms(10))...); ch {
			t.Fatalf("good tick %d raised too early", i+1)
		}
	}
	if l, ch := tick(&a, &now, &seq, 15, 0, fastAcks(15, ms(10))...); !ch || l != 1 {
		t.Fatalf("a second of good delivery raises one rung: %d %v", l, ch)
	}
	// The restored rung congests at once: back down, and the next try needs twice the good time.
	tick(&a, &now, &seq, 15, 7, fastAcks(8, ms(40))...)
	if l, ch := tick(&a, &now, &seq, 15, 7, fastAcks(8, ms(40))...); !ch || l != 2 {
		t.Fatalf("congested again: back down: %d %v", l, ch)
	}
	for i := range 2*goodTicksToRaise - 1 {
		if _, ch := tick(&a, &now, &seq, 15, 0, fastAcks(15, ms(10))...); ch {
			t.Fatalf("restore guard: raised after %d good ticks", i+1)
		}
	}
	if l, ch := tick(&a, &now, &seq, 15, 0, fastAcks(15, ms(10))...); !ch || l != 1 {
		t.Fatalf("raised after twice the good time: %d %v", l, ch)
	}
}

func TestAdaptWidensTheWindowWhenOnlyLatencyHolds(t *testing.T) {
	var a adaptiveCapture
	now, seq := time.Unix(1000, 0), uint64(0)
	tick(&a, &now, &seq, 15, 0, fastAcks(15, ms(100))...) // a 100 ms path, nothing undelivered yet
	// Two thirds undelivered, yet every frame arrives as fast as the baseline: more in flight, same picture.
	for want := frameWindowSize + 1; want <= maxFlowWindow; want++ {
		if l, ch := tick(&a, &now, &seq, 15, 10, fastAcks(5, ms(100))...); ch || l != 0 || a.flowWindow() != want {
			t.Fatalf("latency-bound: window %d (want %d), rung %d %v", a.flowWindow(), want, l, ch)
		}
	}
	// As wide as it goes and still behind: now the frames must get lighter.
	tick(&a, &now, &seq, 15, 10, fastAcks(5, ms(100))...)
	if l, ch := tick(&a, &now, &seq, 15, 10, fastAcks(5, ms(100))...); !ch || l != 1 {
		t.Fatalf("at the widest window the rung goes down: %d %v", l, ch)
	}
	// Delays rising above the baseline narrow the window again.
	w := a.flowWindow()
	tick(&a, &now, &seq, 15, 0, fastAcks(15, ms(170))...)
	if a.flowWindow() != w-1 {
		t.Fatalf("queueing narrows the window: %d -> %d", w, a.flowWindow())
	}
}

func TestAdaptStuckViewIsSevereAndQuietTicksAreNeutral(t *testing.T) {
	var a adaptiveCapture
	now := time.Unix(1000, 0)
	a.sourceFrame(now)
	a.frameSent(1, 5000, now)
	now = now.Add(severeAckAge + adaptTick)
	if l, ch := a.evaluate(now); !ch || l != 1 {
		t.Fatalf("a frame unacked for %s is severe even when little moves: %d %v", severeAckAge, l, ch)
	}
	var b adaptiveCapture
	now2, seq := time.Unix(2000, 0), uint64(0)
	if _, ch := tick(&b, &now2, &seq, 2, 2); ch {
		t.Fatal("two frames in a tick say nothing")
	}
}

func TestAdaptSettleReturnsToDevicePixels(t *testing.T) {
	a := adaptiveCapture{level: 2, bad: 1, good: 3}
	if !a.settle() || a.level != 0 || a.bad != 0 || a.good != 0 {
		t.Fatalf("settle goes back to rung 0: %+v", a)
	}
	if a.settle() {
		t.Fatal("already at rung 0: no change")
	}
}

func TestCaptureParamsPerRung(t *testing.T) {
	m, _ := newDeviceMetrics(1200, 800, 2)
	p0 := captureParams(0, m)
	if _, capped := p0["maxWidth"]; capped || p0["quality"] != screencastJPEGQuality {
		t.Fatalf("rung 0 is L48's device pixels, uncapped: %v", p0)
	}
	if p := captureParams(2, m); p["maxWidth"] != 1200 || p["maxHeight"] != 800 || p["quality"] != 60 {
		t.Fatalf("rung 2 at 2x = half the device pixels: %v", p)
	}
	one, _ := newDeviceMetrics(1200, 800, 1)
	if p := captureParams(3, one); p["maxWidth"] != 600 || p["maxHeight"] != 400 {
		t.Fatalf("never below %g frame px per CSS px: %v", minCaptureDensity, p)
	}
}

func TestFrameGeometryKnowsScaledFrames(t *testing.T) {
	cur, _ := newDeviceMetrics(813, 500, 1.5) // view 1219x750
	prev, _ := newDeviceMetrics(813, 500, 1)
	m, s, ok := frameGeometry(609, 375, cur, prev, 1, 0.5)
	if !ok || m != cur || s != 0.5 {
		t.Fatalf("half-size frame of the current view: %+v %v %v", m, s, ok)
	}
	if d := frameDensity(m, 609, s); d < 0.74 || d > 0.76 {
		t.Fatalf("its density is ~0.75 frame px per CSS px, got %v", d)
	}
	if m, s, ok := frameGeometry(1219, 750, cur, prev, 1, 0.5); !ok || m != cur || s != 1 || frameDensity(m, 1219, s) != 1.5 {
		t.Fatalf("full-size frame keeps the exact dpr: %+v %v %v", m, s, ok)
	}
	if _, _, ok := frameGeometry(900, 300, cur, prev, 1, 0.5); ok {
		t.Fatal("unknown geometry")
	}
}

// simulateLink drives the real frame flow and controller over a modelled delivery path for d: Chromium makes a frame
// every 1/60 s; frames cross a link of the given bandwidth one after another (bytes per rung from the ladder's cost),
// then rtt more (network both ways + the view drawing it) until the ack. It returns the rungs used per second and the
// frames delivered per second over the last second.
func simulateLink(rtt time.Duration, bytesPerSec float64, d time.Duration) (levels []int, lastFps int) {
	costs := [...]float64{1, 0.45, 0.2, 0.1}
	const fullFrame = 550e3
	var a adaptiveCapture
	var f frameFlow
	type inFlight struct {
		seq   uint64
		ackAt time.Time
	}
	var flying []inFlight
	var seq uint64
	level := 0
	start := time.Unix(5000, 0)
	linkFree := start
	delivered := map[int]int{}
	send := func(now time.Time, bytes int) {
		seq++
		f.sent(seq, now, true)
		a.frameSent(seq, bytes, now)
		begin := now
		if linkFree.After(begin) {
			begin = linkFree
		}
		done := begin.Add(time.Duration(float64(bytes) / bytesPerSec * float64(time.Second)))
		linkFree = done
		flying = append(flying, inFlight{seq, done.Add(rtt)})
	}
	nextFrame := start
	for now := start; now.Before(start.Add(d)); now = now.Add(time.Millisecond) {
		for i := 0; i < len(flying); {
			if flying[i].ackAt.After(now) {
				i++
				continue
			}
			a.frameAcked(flying[i].seq, now)
			delivered[int(now.Sub(start)/time.Second)]++
			held := f.ack(flying[i].seq, now)
			flying = append(flying[:i], flying[i+1:]...)
			if held != nil {
				send(now, len(held.data))
			}
		}
		if !now.Before(nextFrame) {
			nextFrame = nextFrame.Add(time.Second / 60)
			a.sourceFrame(now)
			var changed bool
			if level, changed = a.evaluate(now); changed && len(levels) > 0 && levels[len(levels)-1] == level {
				changed = false
			}
			f.window = a.flowWindow()
			bytes := int(fullFrame * costs[level])
			if f.admit(now, true) {
				if f.held != nil {
					a.undeliveredFrame()
				}
				send(now, bytes)
			} else {
				if f.held != nil {
					a.undeliveredFrame()
				}
				f.hold(&heldFrame{data: make([]byte, bytes)})
			}
		}
		if now.Sub(start)%time.Second == 0 {
			levels = append(levels, level)
		}
	}
	return levels, delivered[int(d/time.Second)-1]
}

func TestAdaptOverModelledLinks(t *testing.T) {
	// This machine, a view that keeps up: stays sharp at the full rate.
	if levels, fps := simulateLink(8*time.Millisecond, 2e9, 6*time.Second); levels[len(levels)-1] != 0 || fps < 55 {
		t.Fatalf("fast local view: rungs %v, %d fps", levels, fps)
	}
	// Another machine 100 ms away with plenty of bandwidth: latency alone must not lower the picture (A6).
	if levels, fps := simulateLink(100*time.Millisecond, 1e9, 8*time.Second); levels[len(levels)-1] != 0 || fps < 55 {
		t.Fatalf("100 ms link, ample bandwidth: rungs %v, %d fps", levels, fps)
	}
	// 100 Mbit/s (12.5 MB/s), 20 ms away: full frames (550 KB) can't go 60 times a second; the picture steps down to
	// a rung the link carries and the frame rate goes up.
	levels, fps := simulateLink(20*time.Millisecond, 12.5e6, 8*time.Second)
	if levels[len(levels)-1] == 0 || fps < 40 {
		t.Fatalf("100 Mbit/s link: rungs %v, %d fps", levels, fps)
	}
	_, fullFps := simulateLinkPinned(20*time.Millisecond, 12.5e6, 8*time.Second)
	t.Logf("100 Mbit/s link: rung per second %v, %d fps in the last second (pinned full quality: %d fps)", levels, fps, fullFps)
	if fps < fullFps*3/2 {
		t.Fatalf("adaptive %d fps vs pinned full quality %d fps: not 1.5x", fps, fullFps)
	}
}

// simulateLinkPinned: the same path with the picture pinned at rung 0 and the fixed two-frame window (before L60).
func simulateLinkPinned(rtt time.Duration, bytesPerSec float64, d time.Duration) ([]int, int) {
	var f frameFlow
	type inFlight struct {
		seq   uint64
		ackAt time.Time
	}
	var flying []inFlight
	var seq uint64
	start := time.Unix(5000, 0)
	linkFree := start
	delivered := map[int]int{}
	send := func(now time.Time) {
		seq++
		f.sent(seq, now, true)
		begin := now
		if linkFree.After(begin) {
			begin = linkFree
		}
		done := begin.Add(time.Duration(550e3 / bytesPerSec * float64(time.Second)))
		linkFree = done
		flying = append(flying, inFlight{seq, done.Add(rtt)})
	}
	nextFrame := start
	for now := start; now.Before(start.Add(d)); now = now.Add(time.Millisecond) {
		for i := 0; i < len(flying); {
			if flying[i].ackAt.After(now) {
				i++
				continue
			}
			delivered[int(now.Sub(start)/time.Second)]++
			held := f.ack(flying[i].seq, now)
			flying = append(flying[:i], flying[i+1:]...)
			if held != nil {
				send(now)
			}
		}
		if !now.Before(nextFrame) {
			nextFrame = nextFrame.Add(time.Second / 60)
			if f.admit(now, true) {
				send(now)
			} else {
				f.hold(&heldFrame{})
			}
		}
	}
	return nil, delivered[int(d/time.Second)-1]
}

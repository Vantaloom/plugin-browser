package service

import (
	"slices"
	"time"
)

// frameFlow paces one page's screencast frames to the views watching it (L52). At most frameWindowSize frames are out
// and not yet drawn (acked); while the window is full only the newest picture waits — each newer one replaces it —
// and it goes out the moment an ack frees a slot. So a slow view gets fewer frames, never old ones, and nothing has
// to be re-captured to catch up (the old way dropped the newest frame and then took a full-resolution screenshot).
type frameFlow struct {
	unacked []uint64
	lastAck time.Time
	held    *heldFrame
	// window: frames allowed out at once; 0 = frameWindowSize. The adaptive picture widens it while frames go
	// undelivered without queueing (a long link, not a slow view) and narrows it when they queue
	// (adaptiveCapture.flowWindow).
	window int
}

func (f *frameFlow) limit() int {
	if f.window > 0 {
		return f.window
	}
	return frameWindowSize
}

// heldFrame is a screencast frame waiting for a free slot.
type heldFrame struct {
	data []byte
	w, h int
	dpr  float64
	hash uint64
}

const (
	frameWindowSize = 2
	// A view that has not acked for this long while the window is full is gone (tab switched, reconnecting): its
	// slots are freed rather than stalling the page for every other view.
	staleAckAfter = 800 * time.Millisecond
)

// admit tells whether a new frame may go out now. watched = somebody is subscribed (with nobody watching nothing is
// counted and every frame "goes out").
func (f *frameFlow) admit(now time.Time, watched bool) bool {
	if !watched {
		return true
	}
	if len(f.unacked) >= f.limit() && now.Sub(f.lastAck) > staleAckAfter {
		f.unacked = f.unacked[:0]
	}
	return len(f.unacked) < f.limit()
}

// hold keeps fr as the newest picture waiting for a slot (whatever waited before is older: dropped).
func (f *frameFlow) hold(fr *heldFrame) { f.held = fr }

// sent records frame seq as out; anything held is older than it and is dropped.
func (f *frameFlow) sent(seq uint64, now time.Time, watched bool) {
	f.held = nil
	if !watched {
		return
	}
	f.unacked = append(f.unacked, seq)
	if f.lastAck.IsZero() {
		f.lastAck = now
	}
}

// ack records that the views drew everything up to seq; it returns the held frame when it can go out now.
func (f *frameFlow) ack(seq uint64, now time.Time) *heldFrame {
	f.lastAck = now
	f.unacked = slices.DeleteFunc(f.unacked, func(s uint64) bool { return s <= seq })
	if f.held == nil || len(f.unacked) >= f.limit() {
		return nil
	}
	held := f.held
	f.held = nil
	return held
}

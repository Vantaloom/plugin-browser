package service

import (
	"testing"
	"time"
)

func TestFrameFlowHoldsOnlyTheNewestAndSendsItOnAck(t *testing.T) {
	var f frameFlow
	now := time.Unix(1000, 0)
	for seq := uint64(1); seq <= frameWindowSize; seq++ {
		if !f.admit(now, true) {
			t.Fatalf("frame %d: the window has room", seq)
		}
		f.sent(seq, now, true)
	}
	if f.admit(now, true) {
		t.Fatal("window full: a new frame must wait")
	}
	older := &heldFrame{hash: 1}
	newer := &heldFrame{hash: 2}
	f.hold(older)
	f.hold(newer)
	if got := f.ack(1, now.Add(10*time.Millisecond)); got != newer {
		t.Fatalf("an ack frees a slot: the newest held frame goes out, got %+v", got)
	}
	if f.held != nil {
		t.Fatal("nothing waits after it went out")
	}
	f.sent(3, now, true)
	if f.ack(2, now) != nil {
		t.Fatal("nothing held: nothing to send")
	}
}

func TestFrameFlowSentFrameSupersedesHeld(t *testing.T) {
	var f frameFlow
	now := time.Unix(1000, 0)
	f.sent(1, now, true)
	f.sent(2, now, true)
	f.hold(&heldFrame{hash: 7})
	// The view went away long ago: the window is freed and the new frame goes out directly.
	later := now.Add(staleAckAfter + time.Millisecond)
	if !f.admit(later, true) {
		t.Fatal("a window nobody acked for longer than staleAckAfter is freed")
	}
	f.sent(3, later, true)
	if f.held != nil {
		t.Fatal("the frame sent is newer than the one held: the held one is dropped")
	}
}

func TestFrameFlowAckStillFullKeepsHolding(t *testing.T) {
	var f frameFlow
	now := time.Unix(1000, 0)
	f.sent(5, now, true)
	f.sent(6, now, true)
	held := &heldFrame{hash: 9}
	f.hold(held)
	// A late ack for a frame before the window: nothing is freed.
	if f.ack(4, now) != nil || f.held != held {
		t.Fatal("still two unacked: the held frame keeps waiting")
	}
	if got := f.ack(6, now); got != held {
		t.Fatalf("ack of the last frame frees both slots: %+v", got)
	}
}

func TestFrameFlowUnwatchedNeverWaits(t *testing.T) {
	var f frameFlow
	now := time.Unix(1000, 0)
	for seq := uint64(1); seq <= 5; seq++ {
		if !f.admit(now, false) {
			t.Fatal("nobody watching: nothing to wait for")
		}
		f.sent(seq, now, false)
	}
	if len(f.unacked) != 0 {
		t.Fatalf("unwatched frames are not counted: %v", f.unacked)
	}
}

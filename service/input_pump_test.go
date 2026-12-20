package service

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	browserv1 "vantaloom.dev/proto/gen/vantaloom/plugins/browser/v1"
)

func wheelIn(dy float64, x float64, mods uint32) *browserv1.SendBrowserInputRequest {
	return &browserv1.SendBrowserInputRequest{Kind: browserv1.BrowserInputKind_BROWSER_INPUT_KIND_WHEEL, X: x, Y: 5, DeltaY: dy, Modifiers: mods}
}

func mouseIn(action string, x float64, button string) *browserv1.SendBrowserInputRequest {
	return &browserv1.SendBrowserInputRequest{Kind: browserv1.BrowserInputKind_BROWSER_INPUT_KIND_MOUSE, MouseAction: action, X: x, Y: 5, Button: button}
}

func keyIn(k string) *browserv1.SendBrowserInputRequest {
	return &browserv1.SendBrowserInputRequest{Kind: browserv1.BrowserInputKind_BROWSER_INPUT_KIND_KEY, KeyAction: "down", Key: k}
}

func drain(q *inputPump) string {
	var out []string
	for {
		m, ok := q.next()
		if !ok {
			return strings.Join(out, " | ")
		}
		switch {
		case m.GetKind() == browserv1.BrowserInputKind_BROWSER_INPUT_KIND_WHEEL:
			out = append(out, fmt.Sprintf("wheel %g@%g m%d", m.GetDeltaY(), m.GetX(), m.GetModifiers()))
		case m.GetKind() == browserv1.BrowserInputKind_BROWSER_INPUT_KIND_MOUSE:
			out = append(out, fmt.Sprintf("%s %g %s", m.GetMouseAction(), m.GetX(), m.GetButton()))
		default:
			out = append(out, "key "+m.GetKey())
		}
	}
}

func TestInputPumpStartsOnceAndMergesWheels(t *testing.T) {
	var q inputPump
	if !q.enqueue(wheelIn(20, 1, 0)) {
		t.Fatal("first input starts the pump")
	}
	for i := range 30 {
		if q.enqueue(wheelIn(20, float64(2+i), 0)) {
			t.Fatal("the pump is already running")
		}
	}
	if len(q.items) != 1 {
		t.Fatalf("31 wheels waiting with nothing between them are one: %d", len(q.items))
	}
	if got := drain(&q); got != "wheel 620@31 m0" {
		t.Fatalf("deltas add up, newest position: %s", got)
	}
	if q.running {
		t.Fatal("drained: the pump stops")
	}
	if !q.enqueue(keyIn("a")) {
		t.Fatal("after it stopped, the next input starts it again")
	}
}

func TestInputPumpKeepsOrderAcrossDiscreteInput(t *testing.T) {
	var q inputPump
	q.enqueue(wheelIn(10, 1, 0))
	q.enqueue(mouseIn("move", 1, "none"))
	q.enqueue(wheelIn(10, 2, 0))
	q.enqueue(mouseIn("move", 2, "none"))
	q.enqueue(mouseIn("down", 2, "left"))
	q.enqueue(wheelIn(10, 3, 0))
	q.enqueue(wheelIn(10, 4, 2))
	q.enqueue(wheelIn(10, 5, 0)) // must not merge into the plain wheel before the Ctrl one
	q.enqueue(mouseIn("move", 3, "left"))
	q.enqueue(mouseIn("move", 4, "left"))
	q.enqueue(mouseIn("up", 4, "left"))
	q.enqueue(keyIn("x"))
	want := "wheel 20@2 m0 | move 2 none | down 2 left | wheel 10@3 m0 | wheel 10@4 m2 | wheel 10@5 m0 | move 4 left | up 4 left | key x"
	if got := drain(&q); got != want {
		t.Fatalf("order\n got %s\nwant %s", got, want)
	}
}

func TestInputPumpMovesKeepTheirButton(t *testing.T) {
	var q inputPump
	q.enqueue(keyIn("busy"))
	q.enqueue(mouseIn("move", 1, "none"))
	q.enqueue(mouseIn("move", 2, "left"))
	q.enqueue(mouseIn("move", 3, "none"))
	// "none" 3 must not jump over "left" 2 into "none" 1: the newest move of its kind differs, so it waits behind.
	if got := drain(&q); got != "key busy | move 1 none | move 2 left | move 3 none" {
		t.Fatalf("got %s", got)
	}
}

func TestInputPumpDrainedWaitsForQueuedInput(t *testing.T) {
	var q inputPump
	if err := q.drained(context.Background()); err != nil {
		t.Fatalf("an idle pump is drained: %v", err)
	}
	q.enqueue(keyIn("a"))
	q.enqueue(keyIn("b"))
	done := make(chan error, 1)
	go func() { done <- q.drained(context.Background()) }()
	select {
	case <-done:
		t.Fatal("two inputs still queued: not drained")
	case <-time.After(20 * time.Millisecond):
	}
	q.next()
	q.next()
	if _, more := q.next(); more {
		t.Fatal("nothing left")
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("drained did not return after the pump ran dry")
	}
	ctx, cancel := context.WithCancel(context.Background())
	q.enqueue(keyIn("c"))
	cancel()
	if err := q.drained(ctx); err == nil {
		t.Fatal("a cancelled wait returns the context error")
	}
}

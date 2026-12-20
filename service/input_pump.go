package service

import (
	"context"
	"fmt"
	"log"
	"sync"
	"time"

	"vantaloom.dev/plugins/browser/cdp"
	browserv1 "vantaloom.dev/proto/gen/vantaloom/plugins/browser/v1"
)

// The user's input to a page is a one-way, ordered stream (L52), the way remote desktops carry it: RDP's fast-path
// input PDUs batch events and get no per-event reply (MS-RDPBCGR TS_FP_INPUT_PDU), RustDesk's client sends mouse and
// wheel events without waiting for the peer (flutter/lib/models/input_model.dart). SendBrowserInput therefore returns
// as soon as the input is queued; this pump hands the page's inputs to Chromium one at a time, in order. Waiting for
// Chromium (it answers a wheel only once the renderer has taken it, 30-80 ms while the screencast is busy) happens
// here, and continuous input that arrives meanwhile is merged: wheel deltas add up (same modifiers), a pointer move
// keeps only the newest position (same button and modifiers). Discrete input (press, release, keys, text, leave) is
// never merged and nothing is merged across it, so the page sees the user's actions in the order they were made.

// inputDispatchTimeout bounds one dispatch: a click that opens a JavaScript dialog only returns once the dialog is
// answered.
const inputDispatchTimeout = 30 * time.Second

type inputPump struct {
	mu      sync.Mutex
	items   []*browserv1.SendBrowserInputRequest
	running bool
	// idle is closed when the pump runs dry (a fresh one per run): drained waits on it.
	idle chan struct{}
	// failed: the last input Chromium refused, reported by the next SendBrowserInput (the reply to the input itself
	// went out before it was applied).
	failed error
}

// takeFailure returns (and clears) the failure of an earlier input.
func (q *inputPump) takeFailure() error {
	q.mu.Lock()
	defer q.mu.Unlock()
	err := q.failed
	q.failed = nil
	return err
}

func (q *inputPump) fail(err error) {
	q.mu.Lock()
	q.failed = err
	q.mu.Unlock()
}

type continuousInput int

const (
	discreteInput continuousInput = iota
	wheelInput
	moveInput
)

func continuousKindOf(m *browserv1.SendBrowserInputRequest) continuousInput {
	switch {
	case m.GetKind() == browserv1.BrowserInputKind_BROWSER_INPUT_KIND_WHEEL:
		return wheelInput
	case m.GetKind() == browserv1.BrowserInputKind_BROWSER_INPUT_KIND_MOUSE && m.GetMouseAction() == "move":
		return moveInput
	}
	return discreteInput
}

func inputsMergeable(queued, next *browserv1.SendBrowserInputRequest) bool {
	k := continuousKindOf(queued)
	if k == discreteInput || k != continuousKindOf(next) || queued.GetModifiers() != next.GetModifiers() {
		return false
	}
	return k == wheelInput || queued.GetButton() == next.GetButton()
}

// enqueue adds m, merging it into the newest waiting input of its kind when that one is mergeable and nothing
// discrete lies between them. It reports whether the pump has to be started.
func (q *inputPump) enqueue(m *browserv1.SendBrowserInputRequest) (start bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if continuousKindOf(m) != discreteInput {
		for i := len(q.items) - 1; i >= 0; i-- {
			queued := q.items[i]
			qk := continuousKindOf(queued)
			if qk == discreteInput {
				break
			}
			if qk != continuousKindOf(m) {
				continue
			}
			if !inputsMergeable(queued, m) {
				break // the newest of its kind differs (modifiers, button): merging past it would reorder
			}
			if qk == wheelInput {
				// Newest position, deltas added up (what dispatchUserInput reads from a wheel).
				m = &browserv1.SendBrowserInputRequest{
					PageId: m.GetPageId(), Kind: m.GetKind(), X: m.GetX(), Y: m.GetY(), Modifiers: m.GetModifiers(),
					DeltaX: queued.GetDeltaX() + m.GetDeltaX(), DeltaY: queued.GetDeltaY() + m.GetDeltaY(),
				}
			}
			q.items[i] = m
			return false
		}
	}
	q.items = append(q.items, m)
	if q.running {
		return false
	}
	q.running = true
	q.idle = make(chan struct{})
	return true
}

// drained waits until every input queued so far has been handed to Chromium. Calls that read the page's state (the
// selection to copy, what is under the pointer) go after the input the user made before them, as they would on one
// ordered stream.
func (q *inputPump) drained(ctx context.Context) error {
	q.mu.Lock()
	running, idle := q.running, q.idle
	q.mu.Unlock()
	if !running {
		return nil
	}
	select {
	case <-idle:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// next takes the oldest waiting input; ok = false stops the pump (nothing left).
func (q *inputPump) next() (*browserv1.SendBrowserInputRequest, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.items) == 0 {
		q.running = false
		close(q.idle)
		return nil, false
	}
	m := q.items[0]
	q.items[0] = nil
	q.items = q.items[1:]
	return m, true
}

func (h *Handler) runInputPump(ps *pageSession) {
	for {
		m, ok := ps.inputs.next()
		if !ok {
			return
		}
		if err := h.dispatchUserInput(ps, m); err != nil {
			err = fmt.Errorf("%v input: %w", m.GetKind(), err)
			log.Printf("[browser] page %s: %v", ps.id, err)
			ps.inputs.fail(err)
		}
	}
}

// dispatchUserInput hands one input to Chromium (positions in the page's CSS viewport, see device_metrics.go).
func (h *Handler) dispatchUserInput(ps *pageSession, m *browserv1.SendBrowserInputRequest) error {
	h.mu.RLock()
	br := h.browser
	h.mu.RUnlock()
	ps.mu.Lock()
	sid := ps.sessionID
	ps.mu.Unlock()
	if br == nil || sid == "" {
		return fmt.Errorf("page has no browser session any more")
	}
	ctx, cancel := context.WithTimeout(h.rootCtx, inputDispatchTimeout)
	defer cancel()
	h.activeP0Inputs.Add(1)
	h.lastP0InputNs.Store(time.Now().UnixNano())
	defer func() {
		h.lastP0InputNs.Store(time.Now().UnixNano())
		h.activeP0Inputs.Add(-1)
	}()

	switch m.GetKind() {
	case browserv1.BrowserInputKind_BROWSER_INPUT_KIND_MOUSE:
		cdpType := "mouseMoved"
		switch m.GetMouseAction() {
		case "down":
			cdpType = "mousePressed"
		case "up":
			cdpType = "mouseReleased"
		}
		btn := m.GetButton()
		if btn == "" {
			btn = "none"
		}
		buttonsMask := 0
		if cdpType != "mouseReleased" {
			switch btn {
			case "left":
				buttonsMask = 1
			case "right":
				buttonsMask = 2
			case "middle":
				buttonsMask = 4
			}
		}
		return br.Call(ctx, sid, "Input.dispatchMouseEvent", ps.mouseEventParams(cdpType, m.GetX(), m.GetY(), map[string]any{
			"button":     btn,
			"buttons":    buttonsMask,
			"clickCount": int(m.GetClickCount()),
			"modifiers":  m.GetModifiers(),
		}), nil)
	case browserv1.BrowserInputKind_BROWSER_INPUT_KIND_LEAVE:
		return br.Call(ctx, sid, "Input.dispatchMouseEvent", ps.mouseEventParams("mouseMoved", -10, -10, map[string]any{
			"button": "none",
		}), nil)
	case browserv1.BrowserInputKind_BROWSER_INPUT_KIND_WHEEL:
		// Wheel deltas are CSS pixels whatever the view's scale; only the position is converted.
		return br.Call(ctx, sid, "Input.dispatchMouseEvent", ps.mouseEventParams("mouseWheel", m.GetX(), m.GetY(), map[string]any{
			"deltaX":    m.GetDeltaX(),
			"deltaY":    m.GetDeltaY(),
			"modifiers": m.GetModifiers(),
		}), nil)
	case browserv1.BrowserInputKind_BROWSER_INPUT_KIND_KEY:
		return br.Call(ctx, sid, "Input.dispatchKeyEvent", cdp.KeyParams(m.GetKeyAction(), m.GetKey(), m.GetCode(), m.GetModifiers()), nil)
	case browserv1.BrowserInputKind_BROWSER_INPUT_KIND_TEXT:
		if m.GetText() == "" {
			return nil
		}
		return br.Call(ctx, sid, "Input.insertText", map[string]any{"text": m.GetText()}, nil)
	}
	return fmt.Errorf("unsupported input kind %v", m.GetKind())
}

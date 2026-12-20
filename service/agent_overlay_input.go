package service

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"vantaloom.dev/plugins/browser/cdp"
	browserv1 "vantaloom.dev/proto/gen/vantaloom/plugins/browser/v1"
)

// What the user sees while the agent drives (spec L19 U2): before each pointer / keyboard action the tab's overlay
// glides the agent's cursor to the target, frames the target element and shows a one-line bubble; on a click it
// ripples. The overlay is drawn by the workbench (apps/workbench/plugins/browser/overlays.tsx) from these events;
// label is the target (element name, typed text, key), the workbench words the bubble in the user's language.

const agentGlide = 450 * time.Millisecond // the workbench cursor slides in ~520ms

func (h *Handler) agentOverlay(ps *pageSession, kind string, x, y float64, label string, bbox *browserv1.BrowserRect) {
	h.agent.mu.Lock()
	h.agent.seq++
	id := fmt.Sprintf("agent-%d", h.agent.seq)
	h.agent.mu.Unlock()
	h.broadcast(&browserv1.StreamBrowserEventsResponse{
		Kind: browserv1.BrowserEventKind_BROWSER_EVENT_KIND_PAGE_EPHEMERAL,
		Ephemeral: &browserv1.BrowserEphemeralEvent{
			PageId:    ps.id,
			EventType: "agent",
			AgentAction: &browserv1.BrowserAgentOverlayAction{
				Id:         id,
				ActionType: kind,
				X:          x,
				Y:          y,
				Label:      clipRunes(label, 60),
				Bbox:       bbox,
			},
		},
	})
}

// agentGlideWait lets the user watch the cursor arrive before the page reacts; nobody watching = no waiting.
func (h *Handler) agentGlideWait(ctx context.Context) {
	if h.subscriberCount() == 0 {
		return
	}
	select {
	case <-ctx.Done():
	case <-time.After(agentGlide):
	}
}

// agentFreshFrameWait bounds how long an input action waits for its result to reach the screen.
const agentFreshFrameWait = 400 * time.Millisecond

// agentAwaitFreshFrame returns once a frame newer than seq has gone out (or after agentFreshFrameWait): typing
// changes the page, but the frame showing it can be dropped by backpressure and only arrive with the settle keyframe
// ~140 ms later, so the next action's cursor would play over a frame where the field still shows its placeholder.
// Nobody watching → nothing to wait for.
func (h *Handler) agentAwaitFreshFrame(ctx context.Context, ps *pageSession, seq uint64) {
	if h.subscriberCount() == 0 {
		return
	}
	deadline := time.Now().Add(agentFreshFrameWait)
	for ps.frameSeq.Load() <= seq && time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func (h *Handler) noteAgentInput(ps *pageSession) {
	h.mu.Lock()
	h.lastInputPageID = ps.id
	h.lastInputAt = time.Now()
	h.mu.Unlock()
}

// agentMouseClick moves, presses and releases at (x, y). A click that opens a JavaScript dialog does not finish until
// the dialog is answered, so this returns as soon as a dialog shows up (dialogOpened). The press / release pair runs on
// its own context: an interrupted turn must not leave a button held down.
func (h *Handler) agentMouseClick(ctx context.Context, br *cdp.Browser, sid string, ps *pageSession, x, y float64, button string, clickCount int, modifiers int) (dialogOpened bool, err error) {
	if err := ctx.Err(); err != nil { // stopped before the input went out: nothing is done
		return false, err
	}
	h.noteAgentInput(ps)
	mask := map[string]int{"left": 1, "right": 2, "middle": 4}[button]
	done := make(chan error, 1)
	go func() {
		cctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := br.Call(cctx, sid, "Input.dispatchMouseEvent", ps.mouseEventParams("mouseMoved", x, y, map[string]any{"button": "none", "modifiers": modifiers}), nil); err != nil {
			done <- err
			return
		}
		for i := 1; i <= max(1, clickCount); i++ {
			for _, typ := range []string{"mousePressed", "mouseReleased"} {
				buttons := mask
				if typ == "mouseReleased" {
					buttons = 0
				}
				if err := br.Call(cctx, sid, "Input.dispatchMouseEvent", ps.mouseEventParams(typ, x, y, map[string]any{
					"button": button, "buttons": buttons, "clickCount": i, "modifiers": modifiers,
				}), nil); err != nil {
					done <- err
					return
				}
			}
		}
		done <- nil
	}()
	return waitInputOrDialog(ctx, ps, done)
}

func waitInputOrDialog(ctx context.Context, ps *pageSession, done <-chan error) (bool, error) {
	tick := time.NewTicker(40 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case err := <-done:
			return false, err
		case <-tick.C:
			ps.mu.Lock()
			dialog := hasDialogLocked(ps)
			ps.mu.Unlock()
			if dialog {
				return true, nil
			}
		case <-ctx.Done():
			return false, ctx.Err()
		}
	}
}

func (h *Handler) agentMouseMove(ctx context.Context, br *cdp.Browser, sid string, ps *pageSession, x, y float64) error {
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return br.Call(cctx, sid, "Input.dispatchMouseEvent", ps.mouseEventParams("mouseMoved", x, y, map[string]any{"button": "none"}), nil)
}

// parsedKey is one key press: "Enter", "ctrl+a", "shift+Tab", "a".
type parsedKey struct {
	key, code string
	modifiers uint32
	text      string
}

var keyAliases = map[string]string{
	"return": "Enter", "enter": "Enter", "esc": "Escape", "escape": "Escape", "tab": "Tab", "space": " ", "spacebar": " ",
	"backspace": "Backspace", "delete": "Delete", "del": "Delete", "up": "ArrowUp", "down": "ArrowDown", "left": "ArrowLeft",
	"right": "ArrowRight", "arrowup": "ArrowUp", "arrowdown": "ArrowDown", "arrowleft": "ArrowLeft", "arrowright": "ArrowRight",
	"home": "Home", "end": "End", "pageup": "PageUp", "pagedown": "PageDown", "insert": "Insert",
}

func parseKeyCombo(s string) (parsedKey, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return parsedKey{}, agentErr("key is empty: give a key like Enter, Tab, Escape, ArrowDown, ctrl+a or a single character.")
	}
	parts := []string{s}
	if strings.HasSuffix(s, "++") { // "ctrl++": the key is "+"
		parts = append(strings.Split(strings.TrimSuffix(s, "++"), "+"), "+")
	} else if len(s) > 1 && strings.Contains(s, "+") {
		parts = strings.Split(s, "+")
	}
	var mods uint32
	for _, m := range parts[:len(parts)-1] {
		switch strings.ToLower(strings.TrimSpace(m)) {
		case "alt", "option":
			mods |= 1
		case "ctrl", "control":
			mods |= 2
		case "meta", "cmd", "command", "super", "win":
			mods |= 4
		case "shift":
			mods |= 8
		default:
			return parsedKey{}, agentErr("unknown modifier %q in %q (use ctrl, shift, alt, meta).", m, s)
		}
	}
	last := parts[len(parts)-1]
	if last == "" { // "ctrl++"
		last = "+"
	}
	pk := parsedKey{modifiers: mods}
	if a, ok := keyAliases[strings.ToLower(last)]; ok {
		pk.key = a
	} else if len(last) > 1 && strings.HasPrefix(strings.ToUpper(last), "F") && len(last) <= 3 {
		pk.key = strings.ToUpper(last)
	} else if utf8.RuneCountInString(last) == 1 {
		pk.key = last
	} else {
		pk.key = last // a W3C key name the page understands (e.g. "MediaPlayPause")
	}
	switch {
	case pk.key == " ":
		pk.code = "Space"
	case len(pk.key) == 1 && pk.key[0] >= 'a' && pk.key[0] <= 'z', len(pk.key) == 1 && pk.key[0] >= 'A' && pk.key[0] <= 'Z':
		pk.code = "Key" + strings.ToUpper(pk.key)
	case len(pk.key) == 1 && pk.key[0] >= '0' && pk.key[0] <= '9':
		pk.code = "Digit" + pk.key
	case utf8.RuneCountInString(pk.key) > 1:
		pk.code = pk.key
	}
	if utf8.RuneCountInString(pk.key) == 1 && mods&(2|4|1) == 0 {
		pk.text = pk.key
		if mods&8 != 0 {
			pk.text = strings.ToUpper(pk.key)
		}
	}
	return pk, nil
}

func (h *Handler) agentPressKey(ctx context.Context, br *cdp.Browser, sid string, ps *pageSession, pk parsedKey) (bool, error) {
	if err := ctx.Err(); err != nil { // stopped before the input went out: nothing is done
		return false, err
	}
	h.noteAgentInput(ps)
	done := make(chan error, 1)
	go func() {
		cctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		down := cdp.KeyParams("down", pk.key, pk.code, pk.modifiers)
		if pk.text != "" {
			down["type"] = "keyDown"
			down["text"] = pk.text
			down["unmodifiedText"] = pk.text
		}
		if err := br.Call(cctx, sid, "Input.dispatchKeyEvent", down, nil); err != nil {
			done <- err
			return
		}
		done <- br.Call(cctx, sid, "Input.dispatchKeyEvent", cdp.KeyParams("up", pk.key, pk.code, pk.modifiers), nil)
	}()
	return waitInputOrDialog(ctx, ps, done)
}

func (h *Handler) agentInsertText(ctx context.Context, br *cdp.Browser, sid string, ps *pageSession, text string) (bool, error) {
	if err := ctx.Err(); err != nil { // stopped before the input went out: nothing is done
		return false, err
	}
	h.noteAgentInput(ps)
	done := make(chan error, 1)
	go func() {
		cctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		done <- br.Call(cctx, sid, "Input.insertText", map[string]any{"text": text}, nil)
	}()
	return waitInputOrDialog(ctx, ps, done)
}

func (h *Handler) agentWheel(ctx context.Context, br *cdp.Browser, sid string, ps *pageSession, x, y, dx, dy float64) error {
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return br.Call(cctx, sid, "Input.dispatchMouseEvent", ps.mouseEventParams("mouseWheel", x, y, map[string]any{"deltaX": dx, "deltaY": dy}), nil)
}

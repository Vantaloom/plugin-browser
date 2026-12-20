package service

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"connectrpc.com/connect"

	"vantaloom.dev/plugins/browser/cdp"
	harnessv1 "vantaloom.dev/proto/gen/vantaloom/harness/v1"
	browserv1 "vantaloom.dev/proto/gen/vantaloom/plugins/browser/v1"
)

// vantaloom_browser_input: pointer and keyboard at viewport coordinates, for what the accessibility tree can't reach
// (canvas, maps, drag and drop). Coordinates are viewport CSS pixels — the pixels of vantaloom_browser_screenshot.

type inputAction struct {
	Action          string    `json:"action"`
	Coordinate      []float64 `json:"coordinate"`
	To              []float64 `json:"to"`
	Text            string    `json:"text"`
	ScrollDirection string    `json:"scroll_direction"`
	ScrollAmount    int       `json:"scroll_amount"`
	DurationMs      int       `json:"duration_ms"`
	Modifiers       string    `json:"modifiers"`
}

type inputArgs struct {
	PageID     string        `json:"page_id"`
	Actions    []inputAction `json:"actions"`
	Screenshot bool          `json:"screenshot"`
}

var inputActions = []string{"click", "double_click", "right_click", "move", "drag", "type", "key", "scroll", "wait"}

func parseModifiers(s string) (int, error) {
	if strings.TrimSpace(s) == "" {
		return 0, nil
	}
	pk, err := parseKeyCombo(s + "+x")
	if err != nil {
		return 0, err
	}
	return int(pk.modifiers), nil
}

func (h *Handler) agentInput(ctx context.Context, convID string, a inputArgs) (string, *harnessv1.CapabilityToolImage, bool, error) {
	if len(a.Actions) == 0 {
		return "", nil, false, agentErr("actions is empty.")
	}
	if len(a.Actions) > 16 {
		return "", nil, false, agentErr("At most 16 actions per call (got %d).", len(a.Actions))
	}
	for i, act := range a.Actions {
		if !slices.Contains(inputActions, act.Action) {
			return "", nil, false, agentErr("Action %d: unknown action %q (one of %s).", i+1, act.Action, strings.Join(inputActions, ", "))
		}
	}
	ps, err := h.agentPage(convID, a.PageID)
	if err != nil {
		return "", nil, false, err
	}
	release, waited, err := h.agentAcquire(ctx, ps, false)
	if err == errAgentPaused {
		return pausedMessage(ps), nil, true, nil
	}
	if err != nil {
		return "", nil, false, err
	}
	defer release()
	h.setAgentLastPage(convID, ps.id)
	br, sid, err := h.agentLive(ps)
	if err != nil {
		return "", nil, false, err
	}
	sctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	m, err := getLayoutMetrics(sctx, br, sid)
	if err != nil {
		return "", nil, false, err
	}
	vw, vh := m.CSSLayoutViewport.ClientWidth, m.CSSLayoutViewport.ClientHeight

	var out []string
	if waited > time.Second {
		out = append(out, fmt.Sprintf("(waited %s for the user to hand the page back)", waited.Round(time.Second)))
	}
	point := func(c []float64, what string) (float64, float64, error) {
		if len(c) != 2 {
			return 0, 0, agentErr("%s needs [x, y] (viewport CSS pixels).", what)
		}
		if c[0] < 0 || c[1] < 0 || c[0] > vw || c[1] > vh {
			return 0, 0, agentErr("(%g, %g) is outside the %.0fx%.0f viewport; take a fresh screenshot (the viewport follows the user's tab size).", c[0], c[1], vw, vh)
		}
		return c[0], c[1], nil
	}
	failed := false
	for i, act := range a.Actions {
		if i > 0 {
			if _, err := h.agentAwaitControl(sctx, ps, false); err != nil {
				msg := "the user took over the page"
				if err != errAgentPaused {
					msg = err.Error()
				}
				out = append(out, fmt.Sprintf("%d. %s: not run — %s", i+1, act.Action, msg))
				failed = true
				break
			}
		}
		if err := agentDialogBlock(ps); err != nil {
			out = append(out, fmt.Sprintf("%d. %s: not run — %s", i+1, act.Action, err.Error()))
			failed = true
			break
		}
		before := h.snapshotEffects(ps, convID)
		line, dialog, err := h.runInputAction(sctx, br, sid, ps, act, point)
		if err != nil {
			out = append(out, fmt.Sprintf("%d. %s: failed — %s", i+1, act.Action, err.Error()))
			failed = true
			break
		}
		if act.Action != "wait" && act.Action != "move" && !dialog {
			h.settleAfter(sctx, ps, before)
		}
		notes, _ := h.describeEffects(ps, convID, before, nil)
		notes = append(notes, h.dismissAgentSelectPopups(sctx, ps, before)...)
		if len(notes) > 0 {
			line += "\n   " + strings.Join(notes, "\n   ")
		}
		out = append(out, fmt.Sprintf("%d. %s", i+1, line))
		if dialog {
			if i+1 < len(a.Actions) {
				out = append(out, fmt.Sprintf("(stopped: a dialog opened; %d action(s) not run)", len(a.Actions)-i-1))
			}
			break
		}
	}
	var img *harnessv1.CapabilityToolImage
	if a.Screenshot && !failed {
		label, shot, err := h.agentScreenshot(sctx, ps, screenshotArgs{})
		if err != nil {
			out = append(out, "screenshot: "+err.Error())
		} else {
			out = append(out, label)
			img = shot
		}
	}
	return strings.Join(out, "\n"), img, failed, nil
}

func (h *Handler) describeAt(ctx context.Context, ps *pageSession, x, y float64) string {
	h.mu.RLock()
	br := h.browser
	h.mu.RUnlock()
	var desc string
	if br == nil || h.evalIsolatedJSON(ctx, br, ps, fmt.Sprintf("window.__vtlAgentDescribeAt(%f, %f)", x, y), &desc) != nil {
		return ""
	}
	return desc
}

func (h *Handler) runInputAction(ctx context.Context, br *cdp.Browser, sid string, ps *pageSession, act inputAction, point func([]float64, string) (float64, float64, error)) (string, bool, error) {
	mods, err := parseModifiers(act.Modifiers)
	if err != nil {
		return "", false, err
	}
	switch act.Action {
	case "click", "double_click", "right_click":
		x, y, err := point(act.Coordinate, act.Action)
		if err != nil {
			return "", false, err
		}
		target := h.describeAt(ctx, ps, x, y)
		h.agentOverlay(ps, "move", x, y, "", nil)
		h.agentGlideWait(ctx)
		h.agentOverlay(ps, "click", x, y, "", nil)
		button, count := "left", 1
		if act.Action == "right_click" {
			button = "right"
		} else if act.Action == "double_click" {
			count = 2
		}
		dialog, err := h.agentMouseClick(ctx, br, sid, ps, x, y, button, count, mods)
		if err != nil {
			return "", false, err
		}
		line := fmt.Sprintf("%s at (%.0f, %.0f)", act.Action, x, y)
		if target != "" {
			line += " on " + target
		}
		return line, dialog, nil
	case "move":
		x, y, err := point(act.Coordinate, "move")
		if err != nil {
			return "", false, err
		}
		h.agentOverlay(ps, "move", x, y, "", nil)
		h.agentGlideWait(ctx)
		if err := h.agentMouseMove(ctx, br, sid, ps, x, y); err != nil {
			return "", false, err
		}
		return fmt.Sprintf("pointer at (%.0f, %.0f)", x, y), false, nil
	case "drag":
		x1, y1, err := point(act.Coordinate, "drag start (coordinate)")
		if err != nil {
			return "", false, err
		}
		x2, y2, err := point(act.To, "drag end (to)")
		if err != nil {
			return "", false, err
		}
		h.agentOverlay(ps, "move", x1, y1, "", nil)
		h.agentGlideWait(ctx)
		if err := ctx.Err(); err != nil {
			return "", false, err
		}
		h.noteAgentInput(ps)
		cctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		send := func(typ string, x, y float64, buttons int) error {
			return br.Call(cctx, sid, "Input.dispatchMouseEvent", ps.mouseEventParams(typ, x, y, map[string]any{"button": "left", "buttons": buttons, "clickCount": 1, "modifiers": mods}), nil)
		}
		if err := send("mouseMoved", x1, y1, 0); err != nil {
			return "", false, err
		}
		if err := send("mousePressed", x1, y1, 1); err != nil {
			return "", false, err
		}
		const steps = 12
		for i := 1; i <= steps; i++ {
			x := x1 + (x2-x1)*float64(i)/steps
			y := y1 + (y2-y1)*float64(i)/steps
			if err := send("mouseMoved", x, y, 1); err != nil {
				return "", false, err
			}
			if i%4 == 0 {
				h.agentOverlay(ps, "move", x, y, "", nil)
			}
			time.Sleep(16 * time.Millisecond)
		}
		if err := send("mouseReleased", x2, y2, 0); err != nil {
			return "", false, err
		}
		return fmt.Sprintf("dragged (%.0f, %.0f) → (%.0f, %.0f)", x1, y1, x2, y2), false, nil
	case "type":
		if act.Text == "" {
			return "", false, agentErr("type needs text.")
		}
		dialog, err := h.agentInsertText(ctx, br, sid, ps, act.Text)
		if err != nil {
			return "", false, err
		}
		return fmt.Sprintf("typed %q into the focused element", clipRunes(act.Text, 80)), dialog, nil
	case "key":
		pk, err := parseKeyCombo(act.Text)
		if err != nil {
			return "", false, err
		}
		dialog, err := h.agentPressKey(ctx, br, sid, ps, pk)
		if err != nil {
			return "", false, err
		}
		return "pressed " + act.Text, dialog, nil
	case "scroll":
		x, y := 0.0, 0.0
		if len(act.Coordinate) == 2 {
			var err error
			if x, y, err = point(act.Coordinate, "scroll"); err != nil {
				return "", false, err
			}
		} else {
			if m, err := getLayoutMetrics(ctx, br, sid); err == nil {
				x, y = m.CSSLayoutViewport.ClientWidth/2, m.CSSLayoutViewport.ClientHeight/2
			}
		}
		amount := clampInt(act.ScrollAmount, 3, 1, 30)
		dx, dy := 0.0, 0.0
		switch strings.ToLower(act.ScrollDirection) {
		case "up":
			dy = -100 * float64(amount)
		case "", "down":
			dy = 100 * float64(amount)
		case "left":
			dx = -100 * float64(amount)
		case "right":
			dx = 100 * float64(amount)
		default:
			return "", false, agentErr("scroll_direction is up, down, left or right.")
		}
		h.agentOverlay(ps, "scroll", x, y, "", nil)
		if err := h.agentWheel(ctx, br, sid, ps, x, y, dx, dy); err != nil {
			return "", false, err
		}
		time.Sleep(120 * time.Millisecond)
		pos := ""
		if m, err := getLayoutMetrics(ctx, br, sid); err == nil {
			pos = fmt.Sprintf(" (page now scrolled %.0f/%.0f px)", m.CSSLayoutViewport.PageY, max(0, m.CSSContentSize.Height-m.CSSLayoutViewport.ClientHeight))
		}
		return fmt.Sprintf("scrolled %s %d at (%.0f, %.0f)%s", firstNonEmpty(strings.ToLower(act.ScrollDirection), "down"), amount, x, y, pos), false, nil
	case "wait":
		d := time.Duration(clampInt(act.DurationMs, 1000, 1, 5000)) * time.Millisecond
		select {
		case <-ctx.Done():
			return "", false, ctx.Err()
		case <-time.After(d):
		}
		return fmt.Sprintf("waited %s", d), false, nil
	}
	return "", false, agentErr("unknown action %q", act.Action)
}

// A coordinate click on a native <select> makes the page ask for our dropdown menu (meant for the user's hand);
// for the agent it is closed again and the agent is pointed at act select.
func (h *Handler) dismissAgentSelectPopups(ctx context.Context, ps *pageSession, before effectsBefore) []string {
	ps.mu.Lock()
	var ids []string
	for _, p := range ps.popups {
		if p.item.Kind == browserv1.BrowserPopupKind_BROWSER_POPUP_KIND_SELECT && !before.popups[p.item.Id] {
			ids = append(ids, p.item.Id)
		}
	}
	ps.mu.Unlock()
	var notes []string
	for _, id := range ids {
		_, _ = h.AnswerBrowserPopup(ctx, connect.NewRequest(&browserv1.AnswerBrowserPopupRequest{PageId: ps.id, PopupId: id, Accept: false}))
		notes = append(notes, "that was a native <select>: its menu can't be opened by clicking; use vantaloom_browser_act with operation select on its ref")
	}
	return notes
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

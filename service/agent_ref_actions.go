package service

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"vantaloom.dev/plugins/browser/cdp"
)

// vantaloom_browser_act: operations on refs from inspect / query (Devin `computer` act). press uses real mouse input
// at the element's center after scrolling it into view and checking nothing covers it; set_text replaces the text
// through real text input and reads the value back; steps run in order and stop at the first failure or when the
// document changes.

type actStep struct {
	Reference string `json:"reference"`
	Operation string `json:"operation"`
	Text      string `json:"text"`
}

type actArgs struct {
	Reference string    `json:"reference"`
	Operation string    `json:"operation"`
	Text      string    `json:"text"`
	Steps     []actStep `json:"steps"`
}

var actOperations = []string{"press", "focus", "set_text", "press_key", "select", "hover", "scroll"}

type stepOutcome struct {
	line   string
	failed bool
	// stop is why the remaining steps don't run although this one worked (document changed, dialog opened).
	stop string
}

// agentAct runs one operation or a sequence of steps on refs of one page.
func (h *Handler) agentAct(ctx context.Context, convID string, a actArgs) (string, bool, error) {
	steps := a.Steps
	if len(steps) == 0 {
		if strings.TrimSpace(a.Reference) == "" && strings.TrimSpace(a.Operation) == "" {
			return "", false, agentErr("Give reference + operation, or steps.")
		}
		steps = []actStep{{Reference: a.Reference, Operation: a.Operation, Text: a.Text}}
	} else if a.Reference != "" || a.Operation != "" {
		return "", false, agentErr("Use either reference/operation or steps, not both.")
	}
	if len(steps) > 8 {
		return "", false, agentErr("At most 8 steps per call (got %d).", len(steps))
	}
	for i, s := range steps {
		if !slices.Contains(actOperations, s.Operation) {
			return "", false, agentErr("Step %d: unknown operation %q (one of %s).", i+1, s.Operation, strings.Join(actOperations, ", "))
		}
	}
	first, err := h.lookupRef(steps[0].Reference)
	if err != nil {
		return "", false, err
	}
	ps, err := h.agentPage(convID, first.pageID)
	if err != nil {
		return "", false, err
	}
	release, waited, err := h.agentAcquire(ctx, ps, false)
	if err == errAgentPaused {
		return pausedMessage(ps), true, nil
	}
	if err != nil {
		return "", false, err
	}
	defer release()
	h.setAgentLastPage(convID, ps.id)

	var out []string
	if waited > time.Second {
		out = append(out, fmt.Sprintf("(waited %s for the user to hand the page back)", waited.Round(time.Second)))
	}
	failed := false
	for i, s := range steps {
		if i > 0 {
			if w, err := h.agentAwaitControl(ctx, ps, false); err != nil {
				if err == errAgentPaused {
					out = append(out, fmt.Sprintf("%d. %s %s: not run — the user took over the page and has not handed it back", i+1, s.Operation, s.Reference))
				} else {
					out = append(out, fmt.Sprintf("%d. %s %s: not run — %s", i+1, s.Operation, s.Reference, err.Error()))
				}
				out = append(out, skippedSteps(steps[i+1:], i+2, "")...)
				failed = true
				break
			} else if w > time.Second {
				out = append(out, fmt.Sprintf("(waited %s for the user to hand the page back)", w.Round(time.Second)))
			}
		}
		res := h.runStep(ctx, convID, ps, s)
		out = append(out, fmt.Sprintf("%d. %s", i+1, res.line))
		if ctx.Err() != nil {
			return "", true, ctx.Err()
		}
		if res.failed || res.stop != "" {
			why := res.stop
			if res.failed {
				why = "a step failed; their refs are still valid"
				failed = true
			}
			out = append(out, skippedSteps(steps[i+1:], i+2, why)...)
			break
		}
	}
	return strings.Join(out, "\n"), failed, nil
}

func skippedSteps(rest []actStep, from int, why string) []string {
	var out []string
	for j, s := range rest {
		line := fmt.Sprintf("%d. %s %s: skipped", from+j, s.Operation, s.Reference)
		if why != "" && j == 0 {
			line += " (" + why + ")"
		}
		out = append(out, line)
	}
	return out
}

// runStep performs one operation and reports it on one line (plus what it caused).
func (h *Handler) runStep(ctx context.Context, convID string, ps *pageSession, s actStep) stepOutcome {
	fail := func(prefix string, err error) stepOutcome {
		return stepOutcome{line: prefix + ": failed — " + err.Error(), failed: true}
	}
	head := s.Operation + " " + s.Reference
	ref, err := h.lookupRef(s.Reference)
	if err != nil {
		return fail(head, err)
	}
	label := refLabel(ref, s.Reference)
	head = s.Operation + " " + label
	if ref.pageID != ps.id {
		return fail(head, agentErr("this ref belongs to page %s; one act call works on one page.", ref.pageID))
	}
	ps.mu.Lock()
	gen := ps.docGen
	ps.mu.Unlock()
	if ref.gen != gen {
		return fail(head, agentErr("stale reference: the page loaded a new document since it was read. Inspect or query again for fresh refs."))
	}
	if err := agentDialogBlock(ps); err != nil {
		return fail(head, err)
	}
	br, sid, err := h.agentLive(ps)
	if err != nil {
		return fail(head, err)
	}
	sctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	objectID, err := h.resolveElement(sctx, br, sid, ps, ref.frameID, ref.backend)
	if err != nil {
		return fail(head, err)
	}
	var kind string
	_ = callOn(sctx, br, sid, objectID, "function() { return window.__vtlAgentKind(this); }", &kind)

	before := h.snapshotEffects(ps, convID)
	_ = h.evalIsolatedJSON(sctx, br, ps, "window.__vtlAgentLiveBegin()", nil)
	result := "ok"
	dialog := false

	switch s.Operation {
	case "press":
		if kind == "select" {
			var opts []string
			_ = callOn(sctx, br, sid, objectID, "function() { return window.__vtlAgentOptions(this); }", &opts)
			return fail(head, agentErr("this is a native <select>; choose with operation select and text=<option>. Options: %s", strings.Join(opts, " | ")))
		}
		if kind == "input-file" {
			return fail(head, agentErr("this opens a file chooser: only the user can pick files from their computer. Ask the user to choose the file in the browser tab."))
		}
		box, err := h.pressableBox(sctx, br, sid, objectID, ref.backend, label)
		if err != nil {
			return fail(head, err)
		}
		h.agentOverlay(ps, "move", box.x, box.y, ref.name, box.rect)
		h.agentGlideWait(sctx)
		h.agentOverlay(ps, "click", box.x, box.y, ref.name, box.rect)
		if dialog, err = h.agentMouseClick(sctx, br, sid, ps, box.x, box.y, "left", 1, 0); err != nil {
			return fail(head, err)
		}
		result = fmt.Sprintf("clicked at (%.0f, %.0f)", box.x, box.y)
	case "hover":
		box, err := h.pressableBox(sctx, br, sid, objectID, ref.backend, label)
		if err != nil {
			return fail(head, err)
		}
		h.agentOverlay(ps, "move", box.x, box.y, ref.name, box.rect)
		h.agentGlideWait(sctx)
		if err := h.agentMouseMove(sctx, br, sid, ps, box.x, box.y); err != nil {
			return fail(head, err)
		}
		result = fmt.Sprintf("pointer resting at (%.0f, %.0f)", box.x, box.y)
	case "focus":
		var ok bool
		if err := callOn(sctx, br, sid, objectID, "function() { this.focus(); const a = document.activeElement; return a === this || this.contains(a); }", &ok); err != nil {
			return fail(head, err)
		}
		if box, err := elementBoxOf(sctx, br, sid, ref.backend); err == nil {
			h.agentOverlay(ps, "move", box.x, box.y, ref.name, box.rect)
		}
		if !ok {
			return fail(head, agentErr("the element did not take focus (not focusable?)."))
		}
		result = "focused"
	case "set_text":
		if kind == "select" {
			return h.selectOption(sctx, br, sid, ps, objectID, ref, head, s.Text, before, convID)
		}
		var prep struct {
			OK     bool   `json:"ok"`
			Kind   string `json:"kind"`
			Reason string `json:"reason"`
		}
		if err := callOn(sctx, br, sid, objectID, "function() { return window.__vtlAgentPrepareText(this); }", &prep); err != nil {
			return fail(head, err)
		}
		if !prep.OK {
			switch {
			case prep.Reason != "":
				return fail(head, agentErr("the field is %s.", prep.Reason))
			case strings.HasPrefix(prep.Kind, "input-"):
				return fail(head, agentErr("this is a %s input, not a text field; use press (checkbox, radio, button) instead.", strings.TrimPrefix(prep.Kind, "input-")))
			default:
				return fail(head, agentErr("this element is not a text field (%s). Find the textbox with query role=textbox.", prep.Kind))
			}
		}
		if box, err := elementBoxOf(sctx, br, sid, ref.backend); err == nil {
			h.agentOverlay(ps, "move", box.x, box.y, ref.name, box.rect)
			h.agentGlideWait(sctx)
			h.agentOverlay(ps, "type", box.x, box.y, s.Text, box.rect)
		}
		frameBefore := ps.frameSeq.Load()
		if s.Text == "" {
			dialog, err = h.agentPressKey(sctx, br, sid, ps, parsedKey{key: "Backspace", code: "Backspace"})
		} else {
			dialog, err = h.agentInsertText(sctx, br, sid, ps, s.Text)
		}
		if err != nil {
			return fail(head, err)
		}
		var value string
		if !dialog && callOn(sctx, br, sid, objectID, "function() { return window.__vtlAgentReadValue(this); }", &value) == nil {
			result = fmt.Sprintf("value is now %q", clipRunes(value, 200))
		}
		// The next step (often a click right after) animates over the screen: let the typed text reach it first.
		h.agentAwaitFreshFrame(sctx, ps, frameBefore)
	case "press_key":
		pk, err := parseKeyCombo(s.Text)
		if err != nil {
			return fail(head, err)
		}
		_ = callOn(sctx, br, sid, objectID, "function() { if (document.activeElement !== this && !this.contains(document.activeElement)) this.focus(); }", nil)
		if box, err := elementBoxOf(sctx, br, sid, ref.backend); err == nil {
			h.agentOverlay(ps, "key", box.x, box.y, s.Text, box.rect)
		}
		if dialog, err = h.agentPressKey(sctx, br, sid, ps, pk); err != nil {
			return fail(head, err)
		}
		result = "pressed " + s.Text
	case "select":
		if kind != "select" {
			return fail(head, agentErr("select works on native <select> elements; for a custom dropdown press it, then press the option it shows."))
		}
		return h.selectOption(sctx, br, sid, ps, objectID, ref, head, s.Text, before, convID)
	case "scroll":
		dir := strings.ToLower(strings.TrimSpace(s.Text))
		if dir == "" {
			dir = "down"
		}
		if !slices.Contains([]string{"up", "down", "left", "right"}, dir) {
			return fail(head, agentErr("scroll text is the direction: up, down, left or right."))
		}
		var sc struct {
			Container bool    `json:"container"`
			Top       float64 `json:"top"`
			Height    float64 `json:"height"`
		}
		if err := callOn(sctx, br, sid, objectID, "function(dir) { return window.__vtlAgentScroll(this, dir); }", &sc, dir); err != nil {
			return fail(head, err)
		}
		if box, err := elementBoxOf(sctx, br, sid, ref.backend); err == nil {
			h.agentOverlay(ps, "scroll", box.x, box.y, ref.name, box.rect)
		}
		if sc.Container {
			result = fmt.Sprintf("scrolled the container %s (now at %.0f of %.0f px)", dir, sc.Top, sc.Height)
		} else {
			result = "not a scrollable container: scrolled it into view (use vantaloom_browser_input scroll to scroll the page)"
		}
	}

	if !dialog {
		h.settleAfter(sctx, ps, before)
	}
	var live []string
	ps.mu.Lock()
	sameDoc := ps.docGen == before.gen && !hasDialogLocked(ps)
	ps.mu.Unlock()
	if sameDoc {
		_ = h.evalIsolatedJSON(sctx, br, ps, "window.__vtlAgentLiveEnd()", &live)
	}
	notes, docChanged := h.describeEffects(ps, convID, before, live)
	line := head + ": " + result
	if len(notes) > 0 {
		line += "\n   " + strings.Join(notes, "\n   ")
	}
	out := stepOutcome{line: line}
	switch {
	case docChanged:
		out.stop = "the document changed: re-query for fresh refs"
	case dialog:
		out.stop = "a dialog opened: answer it with vantaloom_browser_dialog, then go on"
	}
	return out
}

func (h *Handler) selectOption(ctx context.Context, br *cdp.Browser, sid string, ps *pageSession, objectID string, ref agentRef, head, text string, before effectsBefore, convID string) stepOutcome {
	var res struct {
		OK     bool   `json:"ok"`
		Reason string `json:"reason"`
		Label  string `json:"label"`
	}
	if err := callOn(ctx, br, sid, objectID, "function(t) { return window.__vtlAgentSelect(this, t); }", &res, text); err != nil {
		return stepOutcome{line: head + ": failed — " + err.Error(), failed: true}
	}
	if !res.OK {
		var opts []string
		_ = callOn(ctx, br, sid, objectID, "function() { return window.__vtlAgentOptions(this); }", &opts)
		msg := map[string]string{
			"disabled":        "the dropdown is disabled",
			"no-option":       fmt.Sprintf("no option matches %q", text),
			"option-disabled": fmt.Sprintf("option %q is disabled", text),
		}[res.Reason]
		if msg == "" {
			msg = res.Reason
		}
		return stepOutcome{line: fmt.Sprintf("%s: failed — %s. Options: %s", head, msg, strings.Join(opts, " | ")), failed: true}
	}
	if box, err := elementBoxOf(ctx, br, sid, ref.backend); err == nil {
		h.agentOverlay(ps, "move", box.x, box.y, ref.name, box.rect)
		h.agentGlideWait(ctx)
		h.agentOverlay(ps, "select", box.x, box.y, res.Label, box.rect)
	}
	h.settleAfter(ctx, ps, before)
	notes, docChanged := h.describeEffects(ps, convID, before, nil)
	line := fmt.Sprintf("%s: selected %q", head, res.Label)
	if len(notes) > 0 {
		line += "\n   " + strings.Join(notes, "\n   ")
	}
	out := stepOutcome{line: line}
	if docChanged {
		out.stop = "the document changed: re-query for fresh refs"
	}
	return out
}

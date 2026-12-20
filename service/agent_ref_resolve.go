package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"vantaloom.dev/plugins/browser/cdp"
	browserv1 "vantaloom.dev/proto/gen/vantaloom/plugins/browser/v1"
)

// lookupRef finds the element a ref names; stale refs (an earlier document of their page) and refs of pages that
// are gone are told apart for the agent.
func (h *Handler) lookupRef(ref string) (agentRef, error) {
	key := strings.TrimPrefix(strings.TrimSpace(ref), "@")
	if key == "" {
		return agentRef{}, agentErr("reference is required (like @e12, from vantaloom_browser_inspect).")
	}
	h.agent.mu.Lock()
	r, ok := h.agent.refs[key]
	h.agent.mu.Unlock()
	if !ok {
		return agentRef{}, agentErr("Unknown reference @%s: refs come from vantaloom_browser_inspect (they don't survive a restart or a closed page). Inspect or query again.", key)
	}
	return r, nil
}

func refLabel(r agentRef, ref string) string {
	s := "@" + strings.TrimPrefix(ref, "@") + " " + r.role
	if r.name != "" {
		s += fmt.Sprintf(" %q", clipRunes(r.name, 60))
	}
	return s
}

// resolveElement returns a remote object id for the element in its frame's isolated world.
func (h *Handler) resolveElement(ctx context.Context, br *cdp.Browser, sid string, ps *pageSession, frameID string, backend int64) (string, error) {
	for attempt := 0; attempt < 2; attempt++ {
		ctxID, err := h.ensureFrameIsolatedWorld(ctx, br, ps, frameID)
		if err != nil {
			return "", err
		}
		var res struct {
			Object struct {
				ObjectID string `json:"objectId"`
			} `json:"object"`
		}
		err = br.Call(ctx, sid, "DOM.resolveNode", map[string]any{
			"backendNodeId":      backend,
			"executionContextId": ctxID,
		}, &res)
		if err == nil && res.Object.ObjectID != "" {
			return res.Object.ObjectID, nil
		}
		if attempt == 0 {
			_ = br.Call(ctx, sid, "DOM.getDocument", map[string]any{"depth": 0}, nil)
			h.invalidateFrameIsolatedWorld(ps, frameID)
			continue
		}
		return "", agentErr("The element is no longer in the page (it was removed or replaced). Query again for a fresh reference.")
	}
	return "", agentErr("The element could not be reached in the page; inspect again.")
}

func callOn(ctx context.Context, br *cdp.Browser, sid, objectID, fn string, dst any, args ...any) error {
	callArgs := make([]map[string]any, 0, len(args))
	for _, a := range args {
		callArgs = append(callArgs, map[string]any{"value": a})
	}
	var res struct {
		Result struct {
			Value json.RawMessage `json:"value"`
		} `json:"result"`
		ExceptionDetails *struct {
			Text      string `json:"text"`
			Exception *struct {
				Description string `json:"description"`
			} `json:"exception"`
		} `json:"exceptionDetails"`
	}
	if err := br.Call(ctx, sid, "Runtime.callFunctionOn", map[string]any{
		"objectId":            objectID,
		"functionDeclaration": fn,
		"arguments":           callArgs,
		"returnByValue":       true,
		"awaitPromise":        true,
	}, &res); err != nil {
		return err
	}
	if res.ExceptionDetails != nil {
		msg := res.ExceptionDetails.Text
		if res.ExceptionDetails.Exception != nil && res.ExceptionDetails.Exception.Description != "" {
			msg = res.ExceptionDetails.Exception.Description
		}
		return fmt.Errorf("page script error: %s", msg)
	}
	if dst != nil && len(res.Result.Value) > 0 {
		return json.Unmarshal(res.Result.Value, dst)
	}
	return nil
}

var errNoBox = errors.New("no box")

type elementBox struct {
	x, y float64 // center, viewport CSS px
	rect *browserv1.BrowserRect
}

// elementBoxOf scrolls the element into view and returns its center and bounding box in viewport CSS pixels.
func elementBoxOf(ctx context.Context, br *cdp.Browser, sid string, backend int64) (elementBox, error) {
	_ = br.Call(ctx, sid, "DOM.scrollIntoViewIfNeeded", map[string]any{"backendNodeId": backend}, nil)
	var q struct {
		Quads [][]float64 `json:"quads"`
	}
	if err := br.Call(ctx, sid, "DOM.getContentQuads", map[string]any{"backendNodeId": backend}, &q); err != nil {
		return elementBox{}, errNoBox
	}
	for _, quad := range q.Quads {
		if len(quad) != 8 {
			continue
		}
		minX, minY := math.Inf(1), math.Inf(1)
		maxX, maxY := math.Inf(-1), math.Inf(-1)
		for i := 0; i < 8; i += 2 {
			minX, maxX = math.Min(minX, quad[i]), math.Max(maxX, quad[i])
			minY, maxY = math.Min(minY, quad[i+1]), math.Max(maxY, quad[i+1])
		}
		if maxX-minX < 1 || maxY-minY < 1 {
			continue
		}
		return elementBox{
			x: (minX + maxX) / 2, y: (minY + maxY) / 2,
			rect: &browserv1.BrowserRect{X: minX, Y: minY, Width: maxX - minX, Height: maxY - minY},
		}, nil
	}
	return elementBox{}, errNoBox
}

// pressableBox finds where to click the element: in view, and not covered by something else (overlays, modals
// still animating get about a second to go away).
func (h *Handler) pressableBox(ctx context.Context, br *cdp.Browser, sid string, objectID string, backend int64, label string) (elementBox, error) {
	deadline := time.Now().Add(1200 * time.Millisecond)
	for {
		box, err := elementBoxOf(ctx, br, sid, backend)
		if err != nil {
			return elementBox{}, agentErr("%s has no box on the page (hidden, collapsed or zero-size); it can't be clicked. Inspect again, or open what reveals it first.", label)
		}
		var hit struct {
			OK      bool   `json:"ok"`
			Covered string `json:"covered"`
		}
		if err := callOn(ctx, br, sid, objectID, "function(x, y) { return window.__vtlAgentHit(this, x, y); }", &hit, box.x, box.y); err != nil {
			return elementBox{}, err
		}
		if hit.OK {
			return box, nil
		}
		if time.Now().After(deadline) {
			return elementBox{}, agentErr("%s is covered by %s at (%.0f, %.0f), so a click would land on that instead. Close or dismiss it first (inspect / screenshot to see it).", label, hit.Covered, box.x, box.y)
		}
		select {
		case <-ctx.Done():
			return elementBox{}, ctx.Err()
		case <-time.After(120 * time.Millisecond):
		}
	}
}

// effectsBefore is what one action is compared against.
type effectsBefore struct {
	gen       uint64
	url       string
	pages     map[string]bool
	downloads map[string]bool
	popups    map[string]bool
}

func (h *Handler) snapshotEffects(ps *pageSession, convID string) effectsBefore {
	ps.mu.Lock()
	e := effectsBefore{gen: ps.docGen, url: ps.url, pages: map[string]bool{}, downloads: map[string]bool{}, popups: map[string]bool{}}
	for _, p := range ps.popups {
		e.popups[p.item.Id] = true
	}
	ps.mu.Unlock()
	for _, p := range h.agentConvPages(convID) {
		e.pages[p.id] = true
	}
	h.mu.RLock()
	for id, d := range h.downloads {
		if d.info.GetConversationId() == convID {
			e.downloads[id] = true
		}
	}
	h.mu.RUnlock()
	return e
}

// settleAfter waits for what an action set off: a navigation it started (until loaded), or just a beat.
func (h *Handler) settleAfter(ctx context.Context, ps *pageSession, before effectsBefore) {
	wait := func(d time.Duration) bool {
		select {
		case <-ctx.Done():
			return false
		case <-time.After(d):
			return true
		}
	}
	if !wait(150 * time.Millisecond) {
		return
	}
	for i := 0; i < 4; i++ {
		ps.mu.Lock()
		started := ps.loading || ps.docGen != before.gen || hasDialogLocked(ps)
		ps.mu.Unlock()
		if started {
			break
		}
		if !wait(80 * time.Millisecond) {
			return
		}
	}
	h.agentWaitLoaded(ctx, ps, 10*time.Second)
}

// describeEffects tells the agent what changed because of the action.
func (h *Handler) describeEffects(ps *pageSession, convID string, before effectsBefore, live []string) (notes []string, docChanged bool) {
	ps.mu.Lock()
	gen, url, title, loading := ps.docGen, ps.url, ps.title, ps.loading
	var newPopups []*browserv1.BrowserPopupItem
	for _, p := range ps.popups {
		if !before.popups[p.item.Id] {
			newPopups = append(newPopups, p.item)
		}
	}
	ps.mu.Unlock()
	if gen != before.gen {
		docChanged = true
		n := fmt.Sprintf("navigated to %s (new document: earlier refs expired; inspect again)", pageLabel(title, url))
		if loading {
			n += "; still loading"
		}
		notes = append(notes, n)
	} else if url != before.url {
		notes = append(notes, "URL is now "+url+" (same document: refs still valid)")
	}
	for _, p := range h.agentConvPages(convID) {
		if !before.pages[p.id] {
			p.mu.Lock()
			notes = append(notes, fmt.Sprintf("opened a new page %s %s (yours as well; pass page_id=%q to use it)", p.id, p.url, p.id))
			p.mu.Unlock()
		}
	}
	h.mu.RLock()
	for id, d := range h.downloads {
		if d.info.GetConversationId() == convID && !before.downloads[id] {
			notes = append(notes, fmt.Sprintf("download started: %s → %s (see vantaloom_browser_pages for progress)", d.info.GetFileName(), d.info.GetPath()))
		}
	}
	h.mu.RUnlock()
	for _, it := range newPopups {
		notes = append(notes, describePopupForAgent(it))
	}
	for _, t := range live {
		notes = append(notes, fmt.Sprintf("live text: %q", t))
	}
	return notes, docChanged
}

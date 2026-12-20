package service

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"image/jpeg"
	"strings"
	"time"

	"vantaloom.dev/plugins/browser/cdp"
	harnessv1 "vantaloom.dev/proto/gen/vantaloom/harness/v1"
	browserv1 "vantaloom.dev/proto/gen/vantaloom/plugins/browser/v1"
)

// Reading tools: inspect (tree / query / diff), screenshot, wait, pages, console. None of them changes the page, so
// none waits for the user to hand a page back.

// agentLive returns the page's live CDP session, or an error the agent can act on.
func (h *Handler) agentLive(ps *pageSession) (*cdp.Browser, string, error) {
	h.mu.RLock()
	br := h.browser
	h.mu.RUnlock()
	ps.mu.Lock()
	sid, crashed, id := ps.sessionID, ps.crashed, ps.id
	ps.mu.Unlock()
	if br == nil || sid == "" || crashed {
		return nil, "", agentErr("Page %s has no live browser session (it crashed or the browser exited). Recover it with vantaloom_browser_navigate(page_id=%q, action=\"reload\") or open a new page.", id, id)
	}
	return br, sid, nil
}

// agentReadable checks the page is still the agent's to look at (not taken back, not dead).
func (h *Handler) agentReadable(ps *pageSession) error {
	ps.mu.Lock()
	released, id, title, url := ps.agentReleased, ps.id, ps.title, ps.url
	ps.mu.Unlock()
	if released {
		return agentErr("Page %s (%s) was taken back by the user (or you let it go); you can't use it any more. Open a new page with vantaloom_browser_open.", id, pageLabel(title, url))
	}
	return nil
}

// agentDialogBlock: while a JavaScript dialog is open the page's scripts are frozen, so reading or acting would hang.
func agentDialogBlock(ps *pageSession) error {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	for _, p := range ps.popups {
		if p.item.Kind == browserv1.BrowserPopupKind_BROWSER_POPUP_KIND_DIALOG {
			return agentErr("Blocked: a JavaScript %s dialog is open on page %s: %q. Answer it with vantaloom_browser_dialog (accept=true or false) first.", p.item.DialogType, ps.id, clipRunes(p.item.Message, 200))
		}
	}
	return nil
}

type layoutMetrics struct {
	CSSLayoutViewport struct {
		PageX        float64 `json:"pageX"`
		PageY        float64 `json:"pageY"`
		ClientWidth  float64 `json:"clientWidth"`
		ClientHeight float64 `json:"clientHeight"`
	} `json:"cssLayoutViewport"`
	CSSContentSize struct {
		Width  float64 `json:"width"`
		Height float64 `json:"height"`
	} `json:"cssContentSize"`
}

func getLayoutMetrics(ctx context.Context, br *cdp.Browser, sid string) (layoutMetrics, error) {
	var m layoutMetrics
	err := br.Call(ctx, sid, "Page.getLayoutMetrics", nil, &m)
	return m, err
}

// agentPageHeader is the first line(s) of reading results: which page, where it is scrolled, what is waiting on it.
func (h *Handler) agentPageHeader(ctx context.Context, br *cdp.Browser, sid string, ps *pageSession) string {
	ps.mu.Lock()
	id, title, url, loading := ps.id, ps.title, ps.url, ps.loading
	var pending []string
	for _, p := range ps.popups {
		pending = append(pending, describePopupForAgent(p.item))
	}
	ps.mu.Unlock()
	var b strings.Builder
	fmt.Fprintf(&b, "Page %s %q %s", id, title, url)
	if m, err := getLayoutMetrics(ctx, br, sid); err == nil {
		fmt.Fprintf(&b, " · viewport %.0fx%.0f · scrolled %.0f/%.0f px", m.CSSLayoutViewport.ClientWidth, m.CSSLayoutViewport.ClientHeight, m.CSSLayoutViewport.PageY, max(0, m.CSSContentSize.Height-m.CSSLayoutViewport.ClientHeight))
	}
	if loading {
		b.WriteString(" · still loading")
	}
	for _, p := range pending {
		b.WriteString("\n! " + p)
	}
	return b.String()
}

type inspectArgs struct {
	PageID   string `json:"page_id"`
	Role     string `json:"role"`
	Name     string `json:"name"`
	Text     string `json:"text"`
	State    string `json:"state"`
	MaxNodes int    `json:"max_nodes"`
	Diff     bool   `json:"diff"`
}

// agentSnapshotText renders the page for the agent: the whole tree, a query, or a diff against the baseline.
func (h *Handler) agentSnapshotText(ctx context.Context, ps *pageSession, a inspectArgs) (string, error) {
	if err := agentDialogBlock(ps); err != nil {
		return "", err
	}
	br, sid, err := h.agentLive(ps)
	if err != nil {
		return "", err
	}
	sCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	ps.mu.Lock()
	gen := ps.docGen
	ps.mu.Unlock()
	trees, notes, err := h.fetchAXTrees(sCtx, br, sid)
	if err != nil {
		return "", fmt.Errorf("read the page's accessibility tree: %w", err)
	}
	header := h.agentPageHeader(sCtx, br, sid, ps)
	q := axQuery{role: a.Role, name: a.Name, text: a.Text, state: a.State}

	var b strings.Builder
	b.WriteString(header)
	b.WriteByte('\n')
	switch {
	case a.Diff:
		full := (&axRenderer{h: h, pageID: ps.id, gen: gen, maxNodes: 4000}).renderTrees(trees)
		ps.mu.Lock()
		base, baseGen := ps.axDiffBase, ps.axDiffGen
		ps.axDiffBase, ps.axDiffGen = linesToBase(full), gen
		ps.mu.Unlock()
		if base == nil || baseGen != gen {
			r := &axRenderer{h: h, pageID: ps.id, gen: gen, elide: true, maxNodes: clampInt(a.MaxNodes, 400, 1, 2000)}
			lines := r.renderTrees(trees)
			b.WriteString("No earlier snapshot of this document: full tree below (baseline set; the next diff shows changes).\n")
			b.WriteString(renderLines(lines))
			if r.trunc {
				fmt.Fprintf(&b, "\n… truncated at %d nodes; query narrowly (role / name / text)", r.maxNodes)
			}
			break
		}
		added, removed, changed := diffLines(base, full)
		if len(added)+len(removed)+len(changed) == 0 {
			b.WriteString("No changes since your last inspect / diff of this document.")
			break
		}
		fmt.Fprintf(&b, "Changes since your last inspect / diff: %d added, %d removed, %d changed\n", len(added), len(removed), len(changed))
		all := append(append(changed, added...), removed...)
		limit := clampInt(a.MaxNodes, 200, 1, 2000)
		if len(all) > limit {
			b.WriteString(strings.Join(all[:limit], "\n"))
			fmt.Fprintf(&b, "\n… %d more changes; inspect again for the whole tree", len(all)-limit)
		} else {
			b.WriteString(strings.Join(all, "\n"))
		}
	case !q.empty():
		matches := runAXQuery(trees, q)
		r := &axRenderer{h: h, pageID: ps.id, gen: gen, elide: true, maxNodes: clampInt(a.MaxNodes, 200, 1, 2000)}
		var lines []axLine
		for _, m := range matches {
			if r.trunc {
				break
			}
			lines = append(lines, r.node(m.tree, m.id, 0)...)
		}
		if len(lines) > 0 {
			b.WriteString(renderLines(lines))
			b.WriteByte('\n')
		}
		if r.trunc {
			fmt.Fprintf(&b, "… listing truncated at %d nodes\n", r.maxNodes)
		}
		fmt.Fprintf(&b, "matches: %d", len(matches))
		if len(matches) == 0 {
			b.WriteString("\n(no match: role is exact (e.g. region, not group); name is the element's own accessible name — use text= for contents; or inspect without filters)")
		}
	default:
		r := &axRenderer{h: h, pageID: ps.id, gen: gen, elide: true, maxNodes: clampInt(a.MaxNodes, 400, 1, 2000)}
		lines := r.renderTrees(trees)
		b.WriteString(renderLines(lines))
		if r.trunc {
			fmt.Fprintf(&b, "\n… truncated at %d nodes; query narrowly (role / name / text) for the rest", r.maxNodes)
		}
		full := (&axRenderer{h: h, pageID: ps.id, gen: gen, maxNodes: 4000}).renderTrees(trees)
		ps.mu.Lock()
		ps.axDiffBase, ps.axDiffGen = linesToBase(full), gen
		ps.mu.Unlock()
		b.WriteByte('\n')
		b.WriteString(screenshotAdvice(r.stats))
	}
	for _, n := range notes {
		b.WriteString("\n" + n)
	}
	return b.String(), nil
}

func screenshotAdvice(st axStats) string {
	var parts []string
	if st.canvases > 0 {
		parts = append(parts, fmt.Sprintf("%d canvas", st.canvases))
	}
	if st.unlabeledImages > 0 {
		parts = append(parts, fmt.Sprintf("%d unlabeled images", st.unlabeledImages))
	}
	if st.videos > 0 {
		parts = append(parts, fmt.Sprintf("%d video", st.videos))
	}
	if len(parts) == 0 {
		return "screenshot: not needed to read this page (its text and controls are in the tree)"
	}
	return "screenshot: may add information (" + strings.Join(parts, ", ") + " not described in the tree)"
}

func clampInt(v, def, lo, hi int) int {
	if v <= 0 {
		v = def
	}
	return min(max(v, lo), hi)
}

type screenshotArgs struct {
	PageID string    `json:"page_id"`
	Region []float64 `json:"region"`
}

// agentScreenshot captures the viewport (image pixels = viewport CSS pixels, the coordinate space of
// vantaloom_browser_input) or a region of it at twice the resolution.
func (h *Handler) agentScreenshot(ctx context.Context, ps *pageSession, a screenshotArgs) (string, *harnessv1.CapabilityToolImage, error) {
	if err := agentDialogBlock(ps); err != nil {
		return "", nil, err
	}
	br, sid, err := h.agentLive(ps)
	if err != nil {
		return "", nil, err
	}
	sCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	m, err := getLayoutMetrics(sCtx, br, sid)
	if err != nil {
		return "", nil, err
	}
	vw, vh := m.CSSLayoutViewport.ClientWidth, m.CSSLayoutViewport.ClientHeight
	// The page renders at the density of the user's screen (device_metrics.go); the model gets CSS pixels whatever it
	// is: the clip's scale multiplies that density.
	ps.mu.Lock()
	density := ps.metrics.dpr
	ps.mu.Unlock()
	if density <= 0 {
		density = 1
	}
	params := map[string]any{"format": "jpeg", "quality": 82, "captureBeyondViewport": false, "clip": map[string]any{
		"x": m.CSSLayoutViewport.PageX, "y": m.CSSLayoutViewport.PageY, "width": vw, "height": vh, "scale": 1 / density,
	}}
	label := fmt.Sprintf("Screenshot of page %s, viewport %.0fx%.0f CSS px (image pixels = viewport CSS pixels; vantaloom_browser_input uses the same coordinates).", ps.id, vw, vh)
	if len(a.Region) > 0 {
		if len(a.Region) != 4 || a.Region[2] <= a.Region[0] || a.Region[3] <= a.Region[1] {
			return "", nil, agentErr("region must be [x1, y1, x2, y2] with x2 > x1 and y2 > y1 (viewport CSS pixels).")
		}
		x1, y1 := max(0, a.Region[0]), max(0, a.Region[1])
		x2, y2 := min(vw, a.Region[2]), min(vh, a.Region[3])
		if x2 <= x1 || y2 <= y1 {
			return "", nil, agentErr("region [%g, %g, %g, %g] is outside the %.0fx%.0f viewport.", a.Region[0], a.Region[1], a.Region[2], a.Region[3], vw, vh)
		}
		// clip is in document coordinates: add the scroll offset of the viewport.
		params["clip"] = map[string]any{
			"x": m.CSSLayoutViewport.PageX + x1, "y": m.CSSLayoutViewport.PageY + y1,
			"width": x2 - x1, "height": y2 - y1, "scale": 2 / density,
		}
		label = fmt.Sprintf("Region [%.0f, %.0f, %.0f, %.0f] of page %s at 2x (one image pixel = half a CSS pixel; add the region's top-left to map back to viewport coordinates).", x1, y1, x2, y2, ps.id)
	}
	var res struct {
		Data string `json:"data"`
	}
	if err := br.Call(sCtx, sid, "Page.captureScreenshot", params, &res); err != nil {
		return "", nil, fmt.Errorf("capture screenshot: %w", err)
	}
	raw, err := base64.StdEncoding.DecodeString(res.Data)
	if err != nil {
		return "", nil, err
	}
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return "", nil, fmt.Errorf("decode screenshot: %w", err)
	}
	if len(a.Region) == 0 && vw > 0 && float64(cfg.Width) != vw {
		label += fmt.Sprintf(" Note: the image is %dx%d (page zoom or device scale); divide by %.2f to get CSS pixels.", cfg.Width, cfg.Height, float64(cfg.Width)/vw)
	}
	return label, &harnessv1.CapabilityToolImage{MimeType: "image/jpeg", Data: raw, Width: uint32(cfg.Width), Height: uint32(cfg.Height)}, nil
}

type waitArgs struct {
	PageID      string `json:"page_id"`
	Text        string `json:"text"`
	TextGone    string `json:"text_gone"`
	URLContains string `json:"url_contains"`
	Loaded      bool   `json:"loaded"`
	HandedBack  bool   `json:"handed_back"`
	TimeoutMs   int    `json:"timeout_ms"`
}

// agentWait returns as soon as the condition holds (or something the agent must know happens), else at the timeout.
func (h *Handler) agentWait(ctx context.Context, ps *pageSession, a waitArgs) (string, error) {
	// Waiting on the page is the agent's step in progress (L19 U3): the pill says 「正在操作」 and the frame breathes
	// until it returns, like any other browser tool. (While the user operates the page the pill shows that instead.)
	defer h.agentBusyBegin(ps)()
	timeout := time.Duration(clampInt(a.TimeoutMs, 10000, 100, 30000)) * time.Millisecond
	start := time.Now()
	deadline := start.Add(timeout)
	hasCond := a.Text != "" || a.TextGone != "" || a.URLContains != "" || a.Loaded || a.HandedBack
	if !hasCond {
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(timeout):
		}
		return fmt.Sprintf("Waited %s.", timeout), nil
	}
	took := func() string { return time.Since(start).Round(100 * time.Millisecond).String() }
	for {
		ps.mu.Lock()
		control, crashed, released := ps.control, ps.crashed, ps.agentReleased
		url, loading := ps.url, ps.loading
		ps.mu.Unlock()
		switch {
		case released:
			return "", agentErr("Page %s was taken back by the user while you waited.", ps.id)
		case crashed:
			return "", agentErr("Page %s crashed while you waited. Recover it with vantaloom_browser_navigate(action=\"reload\").", ps.id)
		}
		if err := agentDialogBlock(ps); err != nil {
			return "", err
		}
		met := ""
		switch {
		case a.HandedBack && control == browserv1.BrowserControlOwner_BROWSER_CONTROL_OWNER_AGENT:
			met = "the page is yours to control"
		case a.URLContains != "" && strings.Contains(url, a.URLContains):
			met = "the URL is now " + url
		case a.Loaded && !loading:
			met = "the page finished loading"
		case (a.Text != "" || a.TextGone != "") && !loading:
			if br, sid, err := h.agentLive(ps); err == nil && sid != "" {
				var text string
				eCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
				err := h.evalIsolatedJSON(eCtx, br, ps, "window.__vtlAgentPageText()", &text)
				cancel()
				if err == nil {
					low := strings.ToLower(text)
					if a.Text != "" && strings.Contains(low, strings.ToLower(a.Text)) {
						met = fmt.Sprintf("text %q is on the page", a.Text)
					} else if a.TextGone != "" && !strings.Contains(low, strings.ToLower(a.TextGone)) {
						met = fmt.Sprintf("text %q is gone", a.TextGone)
					}
				}
			}
		}
		if met != "" {
			if a.HandedBack {
				ps.mu.Lock()
				ps.agentAwaitHandback = false
				ps.mu.Unlock()
			}
			return fmt.Sprintf("Condition met after %s: %s.", took(), met), nil
		}
		if time.Now().After(deadline) {
			return fmt.Sprintf("Timed out after %s; the condition did not hold (url %s%s).", took(), url, map[bool]string{true: ", still loading", false: ""}[loading]), nil
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
}

// agentPagesText lists the conversation's agent pages and its recent downloads.
func (h *Handler) agentPagesText(convID string) string {
	pages := h.agentConvPages(convID)
	h.agent.mu.Lock()
	last := h.agent.lastPage[convID]
	h.agent.mu.Unlock()
	var b strings.Builder
	if len(pages) == 0 {
		b.WriteString("You have no browser pages in this conversation. Open one with vantaloom_browser_open.")
	} else {
		fmt.Fprintf(&b, "Your pages (%d):", len(pages))
		for _, ps := range pages {
			ps.mu.Lock()
			state := "yours"
			switch {
			case ps.agentReleased:
				state = "released (the user's now; you can't use it)"
			case ps.crashed:
				state = "crashed (navigate action=reload recovers it)"
			case ps.control == browserv1.BrowserControlOwner_BROWSER_CONTROL_OWNER_HUMAN:
				state = "the user is operating it (your actions wait for the hand-back)"
			}
			line := fmt.Sprintf("\n- %s %q %s · %s", ps.id, ps.title, ps.url, state)
			if ps.loading {
				line += " · loading"
			}
			if ps.id == last {
				line += " · current (default page_id)"
			}
			for _, p := range ps.popups {
				line += "\n    ! " + describePopupForAgent(p.item)
			}
			ps.mu.Unlock()
			b.WriteString(line)
		}
	}
	// H5: the user's own pages of this conversation — usable after the user agrees (agent_user_pages.go).
	if users := h.userPagesOf(convID); len(users) > 0 {
		fmt.Fprintf(&b, "\nThe user's pages (%d) — naming one in a call asks the user first:", len(users))
		for _, ps := range users {
			ps.mu.Lock()
			fmt.Fprintf(&b, "\n- %s %q %s", ps.id, ps.title, ps.url)
			ps.mu.Unlock()
		}
	}
	h.mu.RLock()
	var dls []*browserv1.BrowserDownloadInfo
	for _, id := range h.downloadOrder {
		if d := h.downloads[id]; d != nil && d.info.GetConversationId() == convID {
			dls = append(dls, d.info.CloneVT())
		}
		if len(dls) >= 10 {
			break
		}
	}
	h.mu.RUnlock()
	if len(dls) > 0 {
		b.WriteString("\nDownloads (newest first):")
		for _, d := range dls {
			status := strings.ToLower(strings.TrimPrefix(d.GetStatus().String(), "BROWSER_DOWNLOAD_STATUS_"))
			fmt.Fprintf(&b, "\n- %s · %s · %d bytes · %s", d.GetFileName(), status, d.GetReceivedBytes(), d.GetPath())
		}
	}
	return b.String()
}

type consoleEntry struct {
	at    time.Time
	level string
	text  string
	where string
}

const maxConsoleEntries = 100

func (ps *pageSession) appendConsoleLocked(e consoleEntry) {
	ps.console = append(ps.console, e)
	if len(ps.console) > maxConsoleEntries {
		ps.console = ps.console[len(ps.console)-maxConsoleEntries:]
	}
}

type consoleArgs struct {
	PageID string `json:"page_id"`
	Clear  bool   `json:"clear"`
	// Expression: JavaScript to run in the page (agent_page_eval.go); empty = only read the console.
	Expression string `json:"expression"`
}

func (h *Handler) agentConsoleText(ps *pageSession, a consoleArgs) string {
	ps.mu.Lock()
	entries := append([]consoleEntry(nil), ps.console...)
	if a.Clear {
		ps.console = nil
	}
	id := ps.id
	ps.mu.Unlock()
	if len(entries) == 0 {
		return fmt.Sprintf("Page %s: no console output or uncaught errors recorded (since the page was opened or last cleared).", id)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Page %s console (%d, oldest first):", id, len(entries))
	for _, e := range entries {
		fmt.Fprintf(&b, "\n[%s %s] %s", e.at.Format("15:04:05.000"), e.level, clipRunes(e.text, 800))
		if e.where != "" {
			b.WriteString("  (" + e.where + ")")
		}
	}
	if a.Clear {
		b.WriteString("\n(cleared)")
	}
	return b.String()
}

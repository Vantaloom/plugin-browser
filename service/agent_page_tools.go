package service

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"strings"
	"time"

	"connectrpc.com/connect"

	browserv1 "vantaloom.dev/proto/gen/vantaloom/plugins/browser/v1"
)

// Page-level tools: open, navigate, close, dialog, request_login.

var builtinSearchEngines = map[string]string{
	"bing":       "https://cn.bing.com/search?q=%s",
	"baidu":      "https://www.baidu.com/s?wd=%s",
	"google":     "https://www.google.com/search?q=%s",
	"duckduckgo": "https://duckduckgo.com/?q=%s",
}

// searchURLFor uses the browser's default search engine (Settings → Browser), like the address bar.
func (h *Handler) searchURLFor(query string) string {
	st, _ := h.stores.settings.Get()
	tpl := builtinSearchEngines[st.SearchEngine]
	for _, ce := range st.CustomEngines {
		if ce.ID == st.SearchEngine {
			tpl = ce.URL
		}
	}
	if tpl == "" {
		tpl = builtinSearchEngines["bing"]
	}
	return strings.ReplaceAll(tpl, "%s", url.QueryEscape(query))
}

// normalizeAgentURL accepts http(s) URLs (scheme optional) and about:blank. Other schemes (file:, chrome:,
// javascript:, data:…) would let a page reach outside the web the agent is meant to browse.
func normalizeAgentURL(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", agentErr("url is empty.")
	}
	if strings.EqualFold(s, "about:blank") {
		return "about:blank", nil
	}
	if !strings.Contains(s, "://") {
		if strings.ContainsAny(s, " \t") {
			return "", agentErr("%q is not a URL; pass it as query to search for it.", s)
		}
		host := s
		if i := strings.IndexAny(host, "/?#"); i >= 0 {
			host = host[:i]
		}
		hn := host
		if hh, _, err := net.SplitHostPort(host); err == nil {
			hn = hh
		}
		switch {
		case hn == "localhost" || net.ParseIP(hn) != nil:
			s = "http://" + s
		case strings.Contains(hn, "."):
			s = "https://" + s
		default:
			return "", agentErr("%q is not a URL; pass it as query to search for it.", raw)
		}
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return "", agentErr("%q is not a valid URL.", raw)
	}
	if sc := strings.ToLower(u.Scheme); sc != "http" && sc != "https" {
		return "", agentErr("Only http and https pages can be opened (not %s:).", u.Scheme)
	}
	return u.String(), nil
}

type openArgs struct {
	URL   string `json:"url"`
	Query string `json:"query"`
}

func (h *Handler) agentOpen(ctx context.Context, convID string, a openArgs) (string, error) {
	var target string
	switch {
	case strings.TrimSpace(a.URL) != "" && strings.TrimSpace(a.Query) != "":
		return "", agentErr("Give url or query, not both.")
	case strings.TrimSpace(a.URL) != "":
		u, err := normalizeAgentURL(a.URL)
		if err != nil {
			return "", err
		}
		target = u
	case strings.TrimSpace(a.Query) != "":
		target = h.searchURLFor(strings.TrimSpace(a.Query))
	default:
		return "", agentErr("Give url (a web address) or query (words to search for).")
	}
	name := h.agentNameFor(ctx, convID)
	ps, err := h.agentOpenPage(ctx, convID, name, target)
	if err != nil {
		return "", fmt.Errorf("open %s: %w", target, err)
	}
	h.agentWaitLoaded(ctx, ps, 15*time.Second)
	return h.agentLanding(ctx, ps, fmt.Sprintf("Opened page %s (the user sees it in a browser tab; it is yours until you close it or the user takes it back).", ps.id)), nil
}

// agentLanding is the result of open / navigate: what page we are on and a compact tree to act on.
func (h *Handler) agentLanding(ctx context.Context, ps *pageSession, first string) string {
	tree, err := h.agentSnapshotText(ctx, ps, inspectArgs{MaxNodes: 150})
	if err != nil {
		ps.mu.Lock()
		line := fmt.Sprintf("Page %s %q %s", ps.id, ps.title, ps.url)
		ps.mu.Unlock()
		return first + "\n" + line + "\n(could not read the page yet: " + err.Error() + ")"
	}
	return first + "\n" + tree
}

type navigateArgs struct {
	PageID string `json:"page_id"`
	URL    string `json:"url"`
	Action string `json:"action"`
}

func (h *Handler) agentNavigate(ctx context.Context, convID string, a navigateArgs) (string, bool, error) {
	action := strings.ToLower(strings.TrimSpace(a.Action))
	if (a.URL == "") == (action == "") {
		return "", false, agentErr("Give either url or action (back, forward, reload).")
	}
	var target string
	if a.URL != "" {
		u, err := normalizeAgentURL(a.URL)
		if err != nil {
			return "", false, err
		}
		target = u
	} else if action != "back" && action != "forward" && action != "reload" {
		return "", false, agentErr("action is back, forward or reload.")
	}
	ps, err := h.agentPage(convID, a.PageID)
	if err != nil {
		return "", false, err
	}
	recovering := target != "" || action == "reload"
	release, waited, err := h.agentAcquire(ctx, ps, recovering)
	if err == errAgentPaused {
		return pausedMessage(ps), true, nil
	}
	if err != nil {
		return "", false, err
	}
	defer release()
	h.setAgentLastPage(convID, ps.id)
	if err := agentDialogBlock(ps); err != nil && action != "reload" {
		return "", false, err
	}
	ps.mu.Lock()
	wasDead := ps.crashed
	canBack, canFwd := ps.canGoBack, ps.canGoForward
	ps.mu.Unlock()

	what := ""
	switch {
	case target != "":
		if err := h.ensurePageTargetAndNavigate(ctx, ps, target); err != nil {
			return "", false, fmt.Errorf("navigate to %s: %w", target, err)
		}
		what = "Navigated to " + target
	case action == "back" && !canBack:
		return "", false, agentErr("Page %s has no earlier page in its history.", ps.id)
	case action == "forward" && !canFwd:
		return "", false, agentErr("Page %s has no later page in its history.", ps.id)
	default:
		op := map[string]browserv1.BrowserNavigateOp{
			"back":    browserv1.BrowserNavigateOp_BROWSER_NAVIGATE_OP_BACK,
			"forward": browserv1.BrowserNavigateOp_BROWSER_NAVIGATE_OP_FORWARD,
			"reload":  browserv1.BrowserNavigateOp_BROWSER_NAVIGATE_OP_RELOAD,
		}[action]
		if _, err := h.NavigateBrowserPage(ctx, connect.NewRequest(&browserv1.NavigateBrowserPageRequest{PageId: ps.id, Op: op})); err != nil {
			return "", false, fmt.Errorf("%s: %w", action, err)
		}
		what = map[string]string{"back": "Went back", "forward": "Went forward", "reload": "Reloaded"}[action]
	}
	if wasDead {
		h.agentRetake(ps, h.agentNameFor(ctx, convID))
		what += " (the page was dead and is recovered: a new document, earlier refs expired)"
	}
	if waited > time.Second {
		what = fmt.Sprintf("(waited %s for the user to hand the page back) ", waited.Round(time.Second)) + what
	}
	time.Sleep(150 * time.Millisecond)
	h.agentWaitLoaded(ctx, ps, 15*time.Second)
	return h.agentLanding(ctx, ps, what+"."), false, nil
}

type closeArgs struct {
	PageID   string `json:"page_id"`
	KeepOpen bool   `json:"keep_open"`
}

func (h *Handler) agentClose(ctx context.Context, convID string, a closeArgs) (string, bool, error) {
	if strings.TrimSpace(a.PageID) == "" {
		return "", false, agentErr("page_id is required (see vantaloom_browser_pages).")
	}
	ps, err := h.agentPage(convID, a.PageID)
	if err != nil {
		return "", false, err
	}
	ps.mu.Lock()
	released := ps.agentReleased
	ps.mu.Unlock()
	if released {
		return "", false, agentErr("Page %s is no longer yours (the user took it back or you let it go); only the user can close it.", ps.id)
	}
	release, _, err := h.agentAcquire(ctx, ps, true)
	if err == errAgentPaused {
		return pausedMessage(ps), true, nil
	}
	if err != nil {
		return "", false, err
	}
	if a.KeepOpen {
		release()
		h.agentLetGo(ps)
		return fmt.Sprintf("Page %s is left open for the user; it is theirs now and you can't use it any more.", ps.id), false, nil
	}
	release()
	if _, err := h.CloseBrowserPage(ctx, connect.NewRequest(&browserv1.CloseBrowserPageRequest{PageId: ps.id, Force: true})); err != nil {
		return "", false, fmt.Errorf("close page %s: %w", ps.id, err)
	}
	return fmt.Sprintf("Closed page %s.", ps.id), false, nil
}

type dialogArgs struct {
	PageID string `json:"page_id"`
	Accept *bool  `json:"accept"`
	Text   string `json:"text"`
}

func (h *Handler) agentAnswerDialog(ctx context.Context, convID string, a dialogArgs) (string, bool, error) {
	if a.Accept == nil {
		return "", false, agentErr("accept is required: true = OK / leave, false = Cancel / stay.")
	}
	ps, err := h.agentPage(convID, a.PageID)
	if err != nil {
		return "", false, err
	}
	release, _, err := h.agentAcquire(ctx, ps, false)
	if err == errAgentPaused {
		return pausedMessage(ps), true, nil
	}
	if err != nil {
		return "", false, err
	}
	defer release()
	ps.mu.Lock()
	var dlg *browserv1.BrowserPopupItem
	for _, p := range ps.popups {
		if p.item.Kind == browserv1.BrowserPopupKind_BROWSER_POPUP_KIND_DIALOG {
			dlg = p.item.CloneVT()
			break
		}
	}
	ps.mu.Unlock()
	if dlg == nil {
		return "", false, agentErr("No JavaScript dialog is open on page %s (the user may have answered it).", ps.id)
	}
	before := h.snapshotEffects(ps, convID)
	if _, err := h.AnswerBrowserPopup(ctx, connect.NewRequest(&browserv1.AnswerBrowserPopupRequest{
		PageId: ps.id, PopupId: dlg.Id, Accept: *a.Accept, Value: a.Text,
	})); err != nil {
		return "", false, fmt.Errorf("answer the dialog: %w", err)
	}
	h.settleAfter(ctx, ps, before)
	answer := "dismissed"
	if *a.Accept {
		answer = "accepted"
		if dlg.DialogType == "prompt" {
			answer += fmt.Sprintf(" with %q", a.Text)
		}
	}
	line := fmt.Sprintf("The %s dialog %q was %s.", dlg.DialogType, clipRunes(dlg.Message, 120), answer)
	if notes, _ := h.describeEffects(ps, convID, before, nil); len(notes) > 0 {
		line += "\n" + strings.Join(notes, "\n")
	}
	return line, false, nil
}

type loginArgs struct {
	Site   string `json:"site"`
	Reason string `json:"reason"`
	PageID string `json:"page_id"`
}

func normalizeSite(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if strings.Contains(s, "://") {
		if u, err := url.Parse(s); err == nil {
			s = u.Hostname()
		}
	}
	if i := strings.IndexAny(s, "/?#:"); i >= 0 {
		s = s[:i]
	}
	s = strings.TrimPrefix(s, "www.")
	if !strings.Contains(s, ".") || strings.ContainsAny(s, " \t") {
		return ""
	}
	return s
}

// agentRequestLogin asks the user to share their login for a site — through the approval gate (H5), waiting for the
// answer; nothing is asked when it is already shared.
func (h *Handler) agentRequestLogin(ctx context.Context, convID, modeID string, a loginArgs) (string, bool, error) {
	site := normalizeSite(a.Site)
	if site == "" {
		return "", false, agentErr("site must be a website like github.com (got %q).", a.Site)
	}
	if strings.TrimSpace(a.Reason) == "" {
		return "", false, agentErr("reason is required: one sentence for the user on why you need their login.")
	}
	owner := h.browsingOwner(ctx, convID)
	shares, _ := h.stores.shares.Get()
	for _, sh := range shares.Shares {
		if sh.ConversationID == owner && sh.Site == site {
			return fmt.Sprintf("The user's %s login is already shared with you (pages on that site use it).", site), false, nil
		}
	}
	// H5: through the approval gate (agent_user_pages.go), waiting for the answer.
	return h.agentShareLogin(ctx, convID, modeID, site, clipRunes(strings.TrimSpace(a.Reason), 200))
}

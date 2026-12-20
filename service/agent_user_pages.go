package service

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"connectrpc.com/connect"

	commonv1 "vantaloom.dev/proto/gen/vantaloom/common/v1"
	harnessv1 "vantaloom.dev/proto/gen/vantaloom/harness/v1"
	browserv1 "vantaloom.dev/proto/gen/vantaloom/plugins/browser/v1"
	"vantaloom.dev/sdk/go/node"
)

// H5 (user decision 2026-12-11): what the agent needs the user's consent for goes through the approval gate — harness
// CheckActionGrant, the same approval card (and later the same auto mode) as any risky tool call — not a bubble of its
// own. Two such things in the browser:
//   - using a page the user opened in this conversation (reading it too: it is the user's session): the first use asks;
//     on approval the page becomes the agent's like one it opened (cursor, take-over, take-back); taken back, the next
//     use asks again;
//   - sharing the user's login of a site (vantaloom_browser_request_login).
// The gate decides by the turn's permission mode (approval mode asks, the unrestricted mode lets it through).

const (
	grantScopeUserPage   = "vantaloom_browser_user_page"
	grantScopeShareLogin = "vantaloom_browser_share_login"
)

var errNoApprovalGate = errors.New("the approval gate (core.harness) is unavailable")

type browserCallerNodeKey struct{}

func withBrowserCallerNode(ctx context.Context, callerNodeID string) context.Context {
	clean := strings.TrimSpace(callerNodeID)
	if clean == "" {
		return ctx
	}
	return context.WithValue(ctx, browserCallerNodeKey{}, clean)
}

func browserCallerNodeFrom(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	v, _ := ctx.Value(browserCallerNodeKey{}).(string)
	return v
}

// askGrant asks the approval gate; false with the user's reason when declined.
func (h *Handler) askGrant(ctx context.Context, convID, modeID, scope, title, detail string) (bool, string, error) {
	if h.harness == nil {
		return false, "", errNoApprovalGate
	}
	selfID := h.env.EffectiveNodeID()
	callerNode := browserCallerNodeFrom(ctx)
	callCtx := ctx
	metaTarget := "local"
	targetNode := ""
	if callerNode != "" && !node.IsLocal(callerNode, selfID) {
		callerNode = node.NormalizeID(callerNode)
		callCtx = node.WithTargetNode(ctx, callerNode)
		metaTarget = callerNode
		targetNode = selfID
	}
	res, err := h.harness.CheckActionGrant(callCtx, connect.NewRequest(&harnessv1.CheckActionGrantRequest{
		Meta:           &commonv1.CommandMeta{TargetNodeId: metaTarget},
		ConversationId: convID,
		ScopeKey:       scope,
		Title:          title,
		Detail:         detail,
		RiskLevel:      harnessv1.CapabilityRiskLevel_CAPABILITY_RISK_LEVEL_EXTERNAL_NETWORK,
		ModeId:         modeID,
		TargetNodeId:   targetNode,
	}))
	if err != nil {
		return false, "", err
	}
	return res.Msg.GetAllowed(), strings.TrimSpace(res.Msg.GetReason()), nil
}

// userPageOf: the page is the user's own page in this conversation (opened by the user, or one the agent gave back).
func userPageOf(ps *pageSession, convID string) bool {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	return ps.conversationID == convID && (ps.agentConv == "" || (ps.agentConv == convID && ps.agentReleased))
}

// claimUserPage: a call naming a page the user opened in this conversation first asks the user (approval gate); on
// approval the page is handed to the agent. Calls naming no page, or the agent's own pages, pass through.
func (h *Handler) claimUserPage(ctx context.Context, convID, modeID string, raw []byte) error {
	var args struct {
		PageID string `json:"page_id"`
	}
	if json.Unmarshal(raw, &args) != nil || strings.TrimSpace(args.PageID) == "" {
		return nil
	}
	h.mu.RLock()
	ps := h.pages[strings.TrimSpace(args.PageID)]
	h.mu.RUnlock()
	if ps == nil || !userPageOf(ps, convID) {
		return nil
	}
	ps.mu.Lock()
	title, url := ps.title, ps.url
	ps.mu.Unlock()
	// The card: the page's title over its address (the address alone when it has no title).
	ok, reason, err := h.askGrant(ctx, convID, modeID, grantScopeUserPage, "操作你打开的网页 · "+cmp.Or(strings.TrimSpace(title), url), url)
	if err != nil {
		return fmt.Errorf("ask the user for page %s: %w", ps.id, err)
	}
	if !ok {
		msg := fmt.Sprintf("The user did not let you use their page %s (%s).", ps.id, pageLabel(title, url))
		if reason != "" {
			msg += " " + reason
		}
		return agentErr("%s Open your own page with vantaloom_browser_open instead.", msg)
	}
	name := h.agentNameFor(ctx, convID)
	ps.mu.Lock()
	ps.agentConv = convID
	ps.agentReleased = false
	ps.agentName = name
	ps.control = browserv1.BrowserControlOwner_BROWSER_CONTROL_OWNER_AGENT
	ps.revision++
	info := ps.cloneProtoLocked()
	ps.mu.Unlock()
	h.savePersistedLease(ps)
	h.setAgentLastPage(convID, ps.id)
	h.broadcast(&browserv1.StreamBrowserEventsResponse{Kind: browserv1.BrowserEventKind_BROWSER_EVENT_KIND_PAGE_UPDATED, Page: info})
	return nil
}

// userPagesOf lists the user's own pages of this conversation (for vantaloom_browser_pages).
func (h *Handler) userPagesOf(convID string) []*pageSession {
	h.mu.RLock()
	defer h.mu.RUnlock()
	var out []*pageSession
	for _, id := range h.pageOrder {
		if ps := h.pages[id]; ps != nil && userPageOf(ps, convID) {
			out = append(out, ps)
		}
	}
	return out
}

// agentShareLogin: the agent asks for the user's login of a site — through the approval gate; on approval the site's
// cookies are shared with this conversation's browsing data, as the old bubble's "allow" did.
func (h *Handler) agentShareLogin(ctx context.Context, convID, modeID, site, why string) (string, bool, error) {
	detail := site
	if why != "" {
		detail += "\n" + why
	}
	askCtx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	ok, reason, err := h.askGrant(askCtx, convID, modeID, grantScopeShareLogin, "把 "+site+" 的登录共享给智能体", detail)
	if err != nil {
		return "", false, fmt.Errorf("ask the user to share %s: %w", site, err)
	}
	if !ok {
		msg := fmt.Sprintf("The user did not share their %s login.", site)
		if reason != "" {
			msg += " " + reason
		}
		return msg + " Don't ask again for this site in this conversation unless they tell you to.", true, nil
	}
	if _, _, err := h.grantShareInternal(ctx, h.browsingOwner(ctx, convID), site, "agent"); err != nil {
		return "", false, err
	}
	return fmt.Sprintf("The user shared their %s login: your pages of this conversation now use it (reload a page that was already open on %s).", site, site), false, nil
}

package service

import (
	"context"
	"fmt"
	"strings"

	"connectrpc.com/connect"

	acphostv1 "vantaloom.dev/proto/gen/vantaloom/plugins/acp_host/v1"
	"vantaloom.dev/proto/gen/vantaloom/plugins/acp_host/v1/acp_hostv1connect"
	browserv1 "vantaloom.dev/proto/gen/vantaloom/plugins/browser/v1"
)

// TurnContext implements `agent.turn-context.browser` (L94): when the user starts a new turn while this conversation
// still holds one or more taken-over browser pages in side-tabs, it appends a concise per-turn reminder (`TurnText`)
// listing those pages so the agent either reuses them or closes / releases takeover (`keep_open=true`).
type TurnContext struct {
	acp_hostv1connect.UnimplementedAgentTurnContextServiceHandler
	h *Handler
}

// NewTurnContext returns the `agent.turn-context.browser` Connect handler backed by `h`.
func NewTurnContext(h *Handler) *TurnContext {
	return &TurnContext{h: h}
}

type heldPageSummary struct {
	id      string
	title   string
	url     string
	control browserv1.BrowserControlOwner
}

// ProvideTurnContext reports active browser pages held by `req.ConversationId` as per-turn `TurnText`.
func (tc *TurnContext) ProvideTurnContext(
	_ context.Context,
	req *connect.Request[acphostv1.ProvideTurnContextRequest],
) (*connect.Response[acphostv1.ProvideTurnContextResponse], error) {
	convID := strings.TrimSpace(req.Msg.GetConversationId())
	if convID == "" || tc.h == nil {
		return connect.NewResponse(&acphostv1.ProvideTurnContextResponse{}), nil
	}
	pages := tc.h.agentConvPages(convID)
	if len(pages) == 0 {
		return connect.NewResponse(&acphostv1.ProvideTurnContextResponse{}), nil
	}

	var held []heldPageSummary
	for _, ps := range pages {
		ps.mu.Lock()
		released := ps.agentReleased
		ctrl := ps.control
		item := heldPageSummary{
			id:      ps.id,
			title:   strings.TrimSpace(ps.title),
			url:     strings.TrimSpace(ps.url),
			control: ctrl,
		}
		ps.mu.Unlock()
		if released || (ctrl != browserv1.BrowserControlOwner_BROWSER_CONTROL_OWNER_AGENT &&
			ctrl != browserv1.BrowserControlOwner_BROWSER_CONTROL_OWNER_HUMAN) {
			continue
		}
		held = append(held, item)
	}
	if len(held) == 0 {
		return connect.NewResponse(&acphostv1.ProvideTurnContextResponse{}), nil
	}

	var b strings.Builder
	b.WriteString("<vantaloom_browser_takeover>\n")
	b.WriteString("Browser pages currently under your takeover in this conversation's side-tabs:\n")
	for _, p := range held {
		state := "controlled by you; locked from user tab-close while held"
		if p.control == browserv1.BrowserControlOwner_BROWSER_CONTROL_OWNER_HUMAN {
			state = "temporarily operated by the user; takeover still active"
		}
		label := pageLabel(p.title, p.url)
		if strings.TrimSpace(label) == "" {
			label = "(blank page)"
		}
		fmt.Fprintf(&b, "- %s %s (%s)\n", p.id, label, state)
	}
	b.WriteString("If you still need a page for this message, reuse it. If you no longer need it, close it with ")
	b.WriteString("vantaloom_browser_close(page_id=\"...\") or release takeover with vantaloom_browser_close(page_id=\"...\", keep_open=true).")
	b.WriteString("\n</vantaloom_browser_takeover>")

	return connect.NewResponse(&acphostv1.ProvideTurnContextResponse{
		TurnText: b.String(),
	}), nil
}

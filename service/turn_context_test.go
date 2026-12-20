package service

import (
	"context"
	"strings"
	"testing"

	"connectrpc.com/connect"

	acphostv1 "vantaloom.dev/proto/gen/vantaloom/plugins/acp_host/v1"
	browserv1 "vantaloom.dev/proto/gen/vantaloom/plugins/browser/v1"
)

func TestBrowserTurnContext_LingeringTakeoverReminder(t *testing.T) {
	h := newTestUnitHandler(t, nil)
	tc := NewTurnContext(h)
	ctx := context.Background()

	// 1. No pages -> empty TurnText.
	res0, err := tc.ProvideTurnContext(ctx, connect.NewRequest(&acphostv1.ProvideTurnContextRequest{
		ConversationId: "conv-a",
	}))
	if err != nil || res0.Msg.GetTurnText() != "" {
		t.Fatalf("expected empty TurnText with 0 pages, err=%v text=%q", err, res0.Msg.GetTurnText())
	}

	// 2. Seed an active agent-held page, a human-operated takeover page, a released page, and another conversation's page.
	h.mu.Lock()
	h.pages["page-1"] = &pageSession{
		id:             "page-1",
		conversationID: "conv-a",
		agentConv:      "conv-a",
		url:            "https://image.baidu.com/",
		title:          "百度图片",
		control:        browserv1.BrowserControlOwner_BROWSER_CONTROL_OWNER_AGENT,
	}
	h.pages["page-2"] = &pageSession{
		id:             "page-2",
		conversationID: "conv-a",
		agentConv:      "conv-a",
		url:            "https://example.com/login",
		title:          "Example Login",
		control:        browserv1.BrowserControlOwner_BROWSER_CONTROL_OWNER_HUMAN,
	}
	h.pages["page-3"] = &pageSession{
		id:             "page-3",
		conversationID: "conv-a",
		agentConv:      "conv-a",
		agentReleased:  true,
		url:            "https://released.example.com",
		control:        browserv1.BrowserControlOwner_BROWSER_CONTROL_OWNER_IDLE,
	}
	h.pages["page-other"] = &pageSession{
		id:             "page-other",
		conversationID: "conv-b",
		agentConv:      "conv-b",
		url:            "https://other.example.com",
		control:        browserv1.BrowserControlOwner_BROWSER_CONTROL_OWNER_AGENT,
	}
	h.pageOrder = []string{"page-1", "page-2", "page-3", "page-other"}
	h.mu.Unlock()

	res1, err := tc.ProvideTurnContext(ctx, connect.NewRequest(&acphostv1.ProvideTurnContextRequest{
		ConversationId: "conv-a",
	}))
	if err != nil {
		t.Fatalf("ProvideTurnContext: %v", err)
	}
	got := res1.Msg.GetTurnText()
	for _, want := range []string{
		"<vantaloom_browser_takeover>",
		`page-1 "百度图片" https://image.baidu.com/ (controlled by you`,
		`page-2 "Example Login" https://example.com/login (temporarily operated by the user`,
		"vantaloom_browser_close",
		"keep_open=true",
		"</vantaloom_browser_takeover>",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("TurnText missing %q:\n%s", want, got)
		}
	}
	for _, unwanted := range []string{"page-3", "page-other", "released.example.com", "other.example.com"} {
		if strings.Contains(got, unwanted) {
			t.Fatalf("TurnText leaked %q:\n%s", unwanted, got)
		}
	}
}

package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"connectrpc.com/connect"

	harnessv1 "vantaloom.dev/proto/gen/vantaloom/harness/v1"
	"vantaloom.dev/proto/gen/vantaloom/harness/v1/harnessv1connect"
)

// AgentTools serves the browser tools to the harness (`harness.capability.browser`): every agent that has the
// Vantaloom MCP mount gets them, on equal terms with the other capability plugins.
type AgentTools struct {
	harnessv1connect.UnimplementedHarnessCapabilityServiceHandler
	h *Handler
}

func NewAgentTools(h *Handler) *AgentTools {
	return &AgentTools{h: h}
}

func (t *AgentTools) DescribeCapabilities(
	_ context.Context,
	_ *connect.Request[harnessv1.DescribeCapabilitiesRequest],
) (*connect.Response[harnessv1.DescribeCapabilitiesResponse], error) {
	return connect.NewResponse(&harnessv1.DescribeCapabilitiesResponse{
		PluginId:      agentToolsOwner,
		PluginVersion: "3.1.0",
		Tools:         agentToolDescriptors(),
	}), nil
}

func (t *AgentTools) InvokeCapabilityTool(
	ctx context.Context,
	req *connect.Request[harnessv1.InvokeCapabilityToolRequest],
) (*connect.Response[harnessv1.InvokeCapabilityToolResponse], error) {
	msg := req.Msg
	conv := strings.TrimSpace(msg.GetConversationId())
	if conv == "" {
		return connect.NewResponse(&harnessv1.InvokeCapabilityToolResponse{
			ContentText: "The browser tools work inside a conversation (none was given).",
			IsError:     true,
		}), nil
	}
	raw := bytes.TrimSpace([]byte(msg.GetArgumentsJson()))
	if len(raw) == 0 {
		raw = []byte(`{}`)
	}
	notices := t.h.takeAgentNotices(conv)
	callCtx := withBrowserCallerNode(ctx, msg.GetCallerNodeId())
	text, img, isErr := t.h.runAgentTool(callCtx, conv, strings.TrimSpace(msg.GetModeId()), msg.GetToolName(), raw)
	if len(notices) > 0 {
		var b strings.Builder
		b.WriteString("Browser notices since your last browser call:")
		for _, n := range notices {
			b.WriteString("\n- " + strings.ReplaceAll(n, "\n", "\n  "))
		}
		b.WriteString("\n\n")
		b.WriteString(text)
		text = b.String()
	}
	resp := &harnessv1.InvokeCapabilityToolResponse{ContentText: text, IsError: isErr}
	if img != nil {
		resp.Images = []*harnessv1.CapabilityToolImage{img}
	}
	return connect.NewResponse(resp), nil
}

func decodeArgs(raw []byte, dst any) error {
	if err := json.Unmarshal(raw, dst); err != nil {
		return agentErr("invalid arguments: %v", err)
	}
	return nil
}

// runAgentTool runs one browser tool; errors become the result text the agent reads.
func (h *Handler) runAgentTool(ctx context.Context, conv, mode, name string, raw []byte) (string, *harnessv1.CapabilityToolImage, bool) {
	text, img, isErr, err := h.dispatchAgentTool(ctx, conv, mode, name, raw)
	if err != nil {
		var ae *agentToolError
		switch {
		case errors.As(err, &ae):
			return ae.msg, nil, true
		case errors.Is(err, context.Canceled) || ctx.Err() != nil:
			return "Cancelled: the turn was stopped; nothing more is done on the page.", nil, true
		default:
			return "Browser error: " + err.Error(), nil, true
		}
	}
	return text, img, isErr
}

func (h *Handler) dispatchAgentTool(ctx context.Context, conv, mode, name string, raw []byte) (string, *harnessv1.CapabilityToolImage, bool, error) {
	// A page the user opened is the agent's only after the user agrees (approval gate, agent_user_pages.go).
	if err := h.claimUserPage(ctx, conv, mode, raw); err != nil {
		return "", nil, false, err
	}
	switch name {
	case "vantaloom_browser_open":
		var a openArgs
		if err := decodeArgs(raw, &a); err != nil {
			return "", nil, false, err
		}
		text, err := h.agentOpen(ctx, conv, a)
		return text, nil, false, err

	case "vantaloom_browser_navigate":
		var a navigateArgs
		if err := decodeArgs(raw, &a); err != nil {
			return "", nil, false, err
		}
		text, isErr, err := h.agentNavigate(ctx, conv, a)
		return text, nil, isErr, err

	case "vantaloom_browser_inspect":
		var a inspectArgs
		if err := decodeArgs(raw, &a); err != nil {
			return "", nil, false, err
		}
		ps, err := h.agentPage(conv, a.PageID)
		if err != nil {
			return "", nil, false, err
		}
		if err := h.agentReadable(ps); err != nil {
			return "", nil, false, err
		}
		h.setAgentLastPage(conv, ps.id)
		text, err := h.agentSnapshotText(ctx, ps, a)
		return text, nil, false, err

	case "vantaloom_browser_act":
		var a actArgs
		if err := decodeArgs(raw, &a); err != nil {
			return "", nil, false, err
		}
		text, isErr, err := h.agentAct(ctx, conv, a)
		return text, nil, isErr, err

	case "vantaloom_browser_input":
		var a inputArgs
		if err := decodeArgs(raw, &a); err != nil {
			return "", nil, false, err
		}
		return h.agentInput(ctx, conv, a)

	case "vantaloom_browser_screenshot":
		var a screenshotArgs
		if err := decodeArgs(raw, &a); err != nil {
			return "", nil, false, err
		}
		ps, err := h.agentPage(conv, a.PageID)
		if err != nil {
			return "", nil, false, err
		}
		if err := h.agentReadable(ps); err != nil {
			return "", nil, false, err
		}
		h.setAgentLastPage(conv, ps.id)
		text, img, err := h.agentScreenshot(ctx, ps, a)
		return text, img, false, err

	case "vantaloom_browser_wait":
		var a waitArgs
		if err := decodeArgs(raw, &a); err != nil {
			return "", nil, false, err
		}
		ps, err := h.agentPage(conv, a.PageID)
		if err != nil {
			return "", nil, false, err
		}
		if err := h.agentReadable(ps); err != nil {
			return "", nil, false, err
		}
		text, err := h.agentWait(ctx, ps, a)
		return text, nil, false, err

	case "vantaloom_browser_dialog":
		var a dialogArgs
		if err := decodeArgs(raw, &a); err != nil {
			return "", nil, false, err
		}
		text, isErr, err := h.agentAnswerDialog(ctx, conv, a)
		return text, nil, isErr, err

	case "vantaloom_browser_pages":
		return h.agentPagesText(conv), nil, false, nil

	case "vantaloom_browser_close":
		var a closeArgs
		if err := decodeArgs(raw, &a); err != nil {
			return "", nil, false, err
		}
		text, isErr, err := h.agentClose(ctx, conv, a)
		return text, nil, isErr, err

	case "vantaloom_browser_request_login":
		var a loginArgs
		if err := decodeArgs(raw, &a); err != nil {
			return "", nil, false, err
		}
		text, isErr, err := h.agentRequestLogin(ctx, conv, mode, a)
		return text, nil, isErr, err

	case "vantaloom_browser_console":
		var a consoleArgs
		if err := decodeArgs(raw, &a); err != nil {
			return "", nil, false, err
		}
		if strings.TrimSpace(a.Expression) != "" {
			text, isErr, err := h.agentEval(ctx, conv, a)
			return text, nil, isErr, err
		}
		ps, err := h.agentPage(conv, a.PageID)
		if err != nil {
			return "", nil, false, err
		}
		if err := h.agentReadable(ps); err != nil {
			return "", nil, false, err
		}
		return h.agentConsoleText(ps, a), nil, false, nil
	}
	return "", nil, false, fmt.Errorf("unknown browser tool %q", name)
}

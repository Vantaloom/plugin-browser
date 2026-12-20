package service

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// Running JavaScript in one of the agent's pages (H4, user decision 2026-12-11: allowed — the agent's browsing is not
// complete without it; safety is for later). `vantaloom_browser_console` with `expression` evaluates it in the page's
// own world (top-level await allowed), like typing it into DevTools, and returns the value and what it logged. It
// takes control of the page the way act does (waits while the user drives it).

const (
	evalTimeout     = 30 * time.Second
	maxEvalResultCh = 8000
)

func (h *Handler) agentEval(ctx context.Context, convID string, a consoleArgs) (string, bool, error) {
	ps, err := h.agentPage(convID, a.PageID)
	if err != nil {
		return "", false, err
	}
	if err := h.agentReadable(ps); err != nil {
		return "", false, err
	}
	if err := agentDialogBlock(ps); err != nil {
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
	br, sid, err := h.agentLive(ps)
	if err != nil {
		return "", false, err
	}

	ps.mu.Lock()
	logged := len(ps.console)
	ps.mu.Unlock()

	var res struct {
		Result struct {
			Type                string          `json:"type"`
			Subtype             string          `json:"subtype"`
			Value               json.RawMessage `json:"value"`
			UnserializableValue string          `json:"unserializableValue"`
			Description         string          `json:"description"`
		} `json:"result"`
		ExceptionDetails *struct {
			Text      string `json:"text"`
			Exception *struct {
				Description string `json:"description"`
			} `json:"exception"`
		} `json:"exceptionDetails"`
	}
	eCtx, cancel := context.WithTimeout(ctx, evalTimeout)
	defer cancel()
	callErr := br.Call(eCtx, sid, "Runtime.evaluate", map[string]any{
		"expression":    a.Expression,
		"awaitPromise":  true,
		"returnByValue": true,
		"userGesture":   true,
		"replMode":      true,
	}, &res)

	var b strings.Builder
	if waited > time.Second {
		fmt.Fprintf(&b, "(waited %s for the user to hand the page back)\n", waited.Round(time.Second))
	}
	isErr := false
	switch {
	case callErr != nil && eCtx.Err() != nil:
		isErr = true
		fmt.Fprintf(&b, "Page %s: the expression did not finish within %s.", ps.id, evalTimeout)
	case callErr != nil:
		return "", false, callErr
	case res.ExceptionDetails != nil:
		isErr = true
		msg := res.ExceptionDetails.Text
		if res.ExceptionDetails.Exception != nil && res.ExceptionDetails.Exception.Description != "" {
			msg = res.ExceptionDetails.Exception.Description
		}
		fmt.Fprintf(&b, "Page %s: the expression threw:\n%s", ps.id, clipRunes(msg, maxEvalResultCh))
	default:
		fmt.Fprintf(&b, "Page %s: %s", ps.id, evalResultText(res.Result.Type, res.Result.Subtype, res.Result.Value, res.Result.UnserializableValue, res.Result.Description))
	}

	ps.mu.Lock()
	var fresh []consoleEntry
	if logged < len(ps.console) {
		fresh = append(fresh, ps.console[logged:]...)
	}
	ps.mu.Unlock()
	if len(fresh) > 0 {
		b.WriteString("\nConsole during the call:")
		for _, e := range fresh {
			fmt.Fprintf(&b, "\n[%s] %s", e.level, clipRunes(e.text, 800))
		}
	}
	return b.String(), isErr, nil
}

// evalResultText: the value as JSON (clipped), or what the page says it is when it cannot be serialised.
func evalResultText(typ, subtype string, value json.RawMessage, unserializable, description string) string {
	switch {
	case typ == "undefined":
		return "undefined"
	case unserializable != "":
		return unserializable
	case len(value) > 0:
		return clipRunes(string(value), maxEvalResultCh)
	case description != "":
		return fmt.Sprintf("%s (%s, not serialisable)", clipRunes(description, maxEvalResultCh), strings.TrimSpace(typ+" "+subtype))
	default:
		return typ
	}
}

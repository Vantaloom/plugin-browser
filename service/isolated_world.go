package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"vantaloom.dev/plugins/browser/cdp"
)

func jsQuote(s string) string {
	enc, err := json.Marshal(s)
	if err != nil {
		return `""`
	}
	return string(enc)
}

func (h *Handler) ensureIsolatedWorld(ctx context.Context, br *cdp.Browser, ps *pageSession) (int64, error) {
	return h.ensureFrameIsolatedWorld(ctx, br, ps, "")
}

// ensureFrameIsolatedWorld returns (or creates and installs helpers into) the plugin's isolated execution context
// for a specific frameID. An empty frameID or ps.mainFrameID resolves the top-level main frame's isolated world,
// guaranteeing child iframes never clobber or masquerade as the main frame's executionContextId.
func (h *Handler) ensureFrameIsolatedWorld(ctx context.Context, br *cdp.Browser, ps *pageSession, frameID string) (int64, error) {
	ps.worldMu.Lock()
	defer ps.worldMu.Unlock()

	ps.mu.Lock()
	sid := ps.sessionID
	mainID := ps.mainFrameID
	isMain := frameID == "" || (mainID != "" && frameID == mainID)
	var cached int64
	if isMain {
		cached = ps.isolatedCtxID
	} else if ps.frameWorlds != nil {
		cached = ps.frameWorlds[frameID]
	}
	ps.mu.Unlock()

	if sid == "" {
		return 0, fmt.Errorf("page has no active CDP session")
	}
	if cached != 0 {
		return cached, nil
	}

	targetFrameID := frameID
	if isMain {
		var treeRes struct {
			FrameTree struct {
				Frame struct {
					ID string `json:"id"`
				} `json:"frame"`
			} `json:"frameTree"`
		}
		if err := br.Call(ctx, sid, "Page.getFrameTree", nil, &treeRes); err != nil {
			return 0, err
		}
		targetFrameID = treeRes.FrameTree.Frame.ID
		if targetFrameID != "" {
			ps.mu.Lock()
			ps.mainFrameID = targetFrameID
			ps.mu.Unlock()
		}
	}

	var worldRes struct {
		ExecutionContextID int64 `json:"executionContextId"`
	}
	if err := br.Call(ctx, sid, "Page.createIsolatedWorld", map[string]any{
		"frameId":             targetFrameID,
		"worldName":           cdp.IsolatedWorldName,
		"grantUniveralAccess": true,
	}, &worldRes); err != nil {
		return 0, err
	}

	script := cdp.AgentHelperScript
	if isMain {
		script = cdp.InjectedHelperScript + "\n" + cdp.IsolatedPermissionRelayScript + "\n" + cdp.AgentHelperScript
	}
	if err := br.Call(ctx, sid, "Runtime.evaluate", map[string]any{
		"contextId":  worldRes.ExecutionContextID,
		"expression": script,
	}, nil); err != nil {
		return 0, err
	}

	ps.mu.Lock()
	if isMain {
		ps.isolatedCtxID = worldRes.ExecutionContextID
	} else {
		if ps.frameWorlds == nil {
			ps.frameWorlds = map[string]int64{}
		}
		ps.frameWorlds[targetFrameID] = worldRes.ExecutionContextID
	}
	ps.mu.Unlock()
	return worldRes.ExecutionContextID, nil
}

func (h *Handler) invalidateFrameIsolatedWorld(ps *pageSession, frameID string) {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	if frameID == "" || frameID == ps.mainFrameID {
		ps.isolatedCtxID = 0
		return
	}
	if ps.frameWorlds != nil {
		delete(ps.frameWorlds, frameID)
	}
}

func (h *Handler) evalIsolatedJSON(ctx context.Context, br *cdp.Browser, ps *pageSession, expression string, dst any) error {
	ctxID, err := h.ensureIsolatedWorld(ctx, br, ps)
	if err != nil {
		return err
	}
	ps.mu.Lock()
	sid := ps.sessionID
	ps.mu.Unlock()
	if sid == "" {
		return errors.New("page has no active CDP session")
	}

	var evalRes struct {
		Result struct {
			Value json.RawMessage `json:"value"`
		} `json:"result"`
		ExceptionDetails *struct {
			Text string `json:"text"`
		} `json:"exceptionDetails"`
	}
	if err := br.Call(ctx, sid, "Runtime.evaluate", map[string]any{
		"contextId":     ctxID,
		"expression":    expression,
		"returnByValue": true,
		"awaitPromise":  true,
	}, &evalRes); err != nil {
		h.invalidateFrameIsolatedWorld(ps, "")
		ctxID2, err2 := h.ensureIsolatedWorld(ctx, br, ps)
		if err2 != nil {
			return err
		}
		if err := br.Call(ctx, sid, "Runtime.evaluate", map[string]any{
			"contextId":     ctxID2,
			"expression":    expression,
			"returnByValue": true,
			"awaitPromise":  true,
		}, &evalRes); err != nil {
			return err
		}
	}
	if evalRes.ExceptionDetails != nil {
		return fmt.Errorf("isolated evaluation error: %s", evalRes.ExceptionDetails.Text)
	}
	if dst != nil && len(evalRes.Result.Value) > 0 {
		return json.Unmarshal(evalRes.Result.Value, dst)
	}
	return nil
}

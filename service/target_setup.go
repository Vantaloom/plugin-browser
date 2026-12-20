package service

import (
	"context"

	"vantaloom.dev/plugins/browser/cdp"
)

func (h *Handler) attachAndSetupTarget(ctx context.Context, br *cdp.Browser, ps *pageSession, targetID string, initialURL string) error {
	var attachRes struct {
		SessionID string `json:"sessionId"`
	}
	if err := br.Call(ctx, "", "Target.attachToTarget", map[string]any{
		"targetId": targetID,
		"flatten":  true,
	}, &attachRes); err != nil {
		return err
	}
	sid := attachRes.SessionID

	ps.mu.Lock()
	ps.initConcurrencyGuards()
	ps.ensureScreencastWorkerLocked(h)
	ps.targetID = targetID
	ps.sessionID = sid
	ps.isolatedCtxID = 0
	ps.frameWorlds = nil
	ps.docGen++
	ps.screencasting = false
	w, ht, dpr, zoom, vis := ps.viewportWidth, ps.viewportHeight, ps.viewportDPR, ps.zoom, ps.visible
	ps.mu.Unlock()

	h.mu.Lock()
	h.bySessionID[sid] = ps
	h.byTargetID[targetID] = ps
	h.mu.Unlock()

	cleanupOnFail := func() {
		ps.closeScreencast()
		ps.mu.Lock()
		ps.sessionID = ""
		ps.targetID = ""
		ps.isolatedCtxID = 0
		ps.frameWorlds = nil
		ps.mu.Unlock()
		h.mu.Lock()
		delete(h.bySessionID, sid)
		delete(h.byTargetID, targetID)
		h.mu.Unlock()
	}

	for _, domain := range []string{"Page.enable", "Runtime.enable", "DOM.enable", "Network.enable"} {
		if err := br.Call(ctx, sid, domain, nil, nil); err != nil {
			cleanupOnFail()
			return err
		}
	}
	if ua := br.CleanUserAgent(); ua != "" {
		_ = br.Call(ctx, sid, "Emulation.setUserAgentOverride", map[string]any{
			"userAgent":      ua,
			"acceptLanguage": "zh-CN,zh;q=0.9,en;q=0.8",
		}, nil)
	}
	var treeRes struct {
		FrameTree struct {
			Frame struct {
				ID string `json:"id"`
			} `json:"frame"`
		} `json:"frameTree"`
	}
	if br.Call(ctx, sid, "Page.getFrameTree", nil, &treeRes) == nil && treeRes.FrameTree.Frame.ID != "" {
		ps.mu.Lock()
		ps.mainFrameID = treeRes.FrameTree.Frame.ID
		ps.mu.Unlock()
	}
	_ = br.Call(ctx, sid, "Page.setLifecycleEventsEnabled", map[string]any{"enabled": true}, nil)
	_ = br.Call(ctx, sid, "Page.setInterceptFileChooserDialog", map[string]any{"enabled": true}, nil)

	_ = br.Call(ctx, sid, "Runtime.addBinding", map[string]any{
		"name":                 cdp.BindingName,
		"executionContextName": cdp.IsolatedWorldName,
	}, nil)
	_ = br.Call(ctx, sid, "Page.addScriptToEvaluateOnNewDocument", map[string]any{
		"source":    cdp.InjectedHelperScript + "\n" + cdp.IsolatedPermissionRelayScript + "\n" + cdp.AgentHelperScript,
		"worldName": cdp.IsolatedWorldName,
	}, nil)
	_ = br.Call(ctx, sid, "Page.addScriptToEvaluateOnNewDocument", map[string]any{
		"source": cdp.MainWorldPermissionBridgeScript,
	}, nil)

	if err := h.applyViewportAndZoom(ctx, br, ps, w, ht, dpr, zoom); err != nil {
		cleanupOnFail()
		return err
	}

	if initialURL != "" {
		if err := h.navigateTargetURL(ctx, br, ps, initialURL); err != nil {
			cleanupOnFail()
			return err
		}
	} else {
		if vis {
			h.syncScreencast(ctx, br, ps)
		}
		_, _ = h.ensureIsolatedWorld(ctx, br, ps)
		h.refreshNavState(ctx, br, ps)
	}
	return nil
}

package service

import (
	"encoding/json"
	"testing"

	"vantaloom.dev/plugins/browser/cdp"
	browserv1 "vantaloom.dev/proto/gen/vantaloom/plugins/browser/v1"
)

func TestChildIframeExecutionContextNeverClobbersMainFrameIsolatedWorld(t *testing.T) {
	h := &Handler{
		pages:       map[string]*pageSession{},
		bySessionID: map[string]*pageSession{},
		byTargetID:  map[string]*pageSession{},
		subs:        map[uint64]chan *browserv1.StreamBrowserEventsResponse{},
	}
	ps := &pageSession{
		id:            "page-1",
		sessionID:     "sid-1",
		targetID:      "tid-1",
		mainFrameID:   "frame-main",
		isolatedCtxID: 101,
	}
	h.pages[ps.id] = ps
	h.bySessionID[ps.sessionID] = ps
	h.byTargetID[ps.targetID] = ps

	// Simulate an ad/login child iframe firing Runtime.executionContextCreated for IsolatedWorldName ("vantaloom_ui").
	childPayload, _ := json.Marshal(map[string]any{
		"context": map[string]any{
			"id":   777,
			"name": cdp.IsolatedWorldName,
			"auxData": map[string]any{
				"frameId":   "frame-child-ad",
				"isDefault": false,
			},
		},
	})
	h.handleCDPEvent(nil, cdp.Event{
		SessionID: "sid-1",
		Method:    "Runtime.executionContextCreated",
		Params:    childPayload,
	})

	if ps.isolatedCtxID != 101 {
		t.Fatalf("main frame isolatedCtxID was clobbered by child iframe: got %d, want 101", ps.isolatedCtxID)
	}
	if got := ps.frameWorlds["frame-child-ad"]; got != 777 {
		t.Fatalf("child frame world not tracked separately: got %d, want 777", got)
	}

	// Destroying the child frame's context removes only the child entry, keeping main frame intact.
	destroyChild, _ := json.Marshal(map[string]any{"executionContextId": 777})
	h.handleCDPEvent(nil, cdp.Event{
		SessionID: "sid-1",
		Method:    "Runtime.executionContextDestroyed",
		Params:    destroyChild,
	})
	if ps.isolatedCtxID != 101 {
		t.Fatalf("destroying child context touched main isolatedCtxID: got %d", ps.isolatedCtxID)
	}
	if _, exists := ps.frameWorlds["frame-child-ad"]; exists {
		t.Fatalf("destroyed child frame context still cached")
	}
}

func TestTargetDestroyedBroadcastsPageClosedAndRemovesSession(t *testing.T) {
	stores, err := openStores(t.TempDir())
	if err != nil {
		t.Fatalf("openStores: %v", err)
	}
	subCh := make(chan *browserv1.StreamBrowserEventsResponse, 8)
	h := &Handler{
		stores:         stores,
		pages:          map[string]*pageSession{},
		bySessionID:    map[string]*pageSession{},
		byTargetID:     map[string]*pageSession{},
		ignoredTargets: map[string]struct{}{},
		subs:           map[uint64]chan *browserv1.StreamBrowserEventsResponse{1: subCh},
		agent:          newAgentState(),
	}

	ps := &pageSession{
		id:        "page-pop-9",
		sessionID: "sid-9",
		targetID:  "tid-9",
	}
	h.mu.Lock()
	h.pages[ps.id] = ps
	h.pageOrder = []string{ps.id}
	h.bySessionID[ps.sessionID] = ps
	h.byTargetID[ps.targetID] = ps
	h.mu.Unlock()

	payload, _ := json.Marshal(map[string]any{"targetId": "tid-9"})
	h.handleCDPEvent(nil, cdp.Event{
		Method: "Target.targetDestroyed",
		Params: payload,
	})

	if _, exists := h.pages["page-pop-9"]; exists {
		t.Fatalf("expected page-pop-9 removed from h.pages after Target.targetDestroyed")
	}
	foundClosed := false
	for len(subCh) > 0 {
		ev := <-subCh
		if ev.GetKind() == browserv1.BrowserEventKind_BROWSER_EVENT_KIND_PAGE_CLOSED && ev.GetClosedPageId() == "page-pop-9" {
			foundClosed = true
			break
		}
	}
	if !foundClosed {
		t.Fatalf("expected PAGE_CLOSED broadcast when target closes itself via window.close()")
	}
}

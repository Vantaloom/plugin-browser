package service

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"

	"vantaloom.dev/plugins/browser/cdp"
	browserv1 "vantaloom.dev/proto/gen/vantaloom/plugins/browser/v1"
)

func TestAnswerBrowserPopup_NotFoundAndPreservesPopupOnCDPError(t *testing.T) {
	var mu sync.Mutex
	failDialog := true
	mock := startMockCDP(t, func(req mockCDPRequest) (any, *cdp.RPCError) {
		if req.Method == "Page.handleJavaScriptDialog" {
			mu.Lock()
			shouldFail := failDialog
			mu.Unlock()
			if shouldFail {
				return nil, &cdp.RPCError{Code: -32000, Message: "dialog dispatch failed"}
			}
		}
		return map[string]any{}, nil
	})
	h := newTestUnitHandler(t, mock.br)
	ctx := context.Background()

	ps := &pageSession{
		id:             "page-dlg",
		conversationID: "conv-1",
		sessionID:      "sid-dlg",
		targetID:       "tid-dlg",
		url:            "https://app.example.com/form",
		control:        browserv1.BrowserControlOwner_BROWSER_CONTROL_OWNER_IDLE,
		popups: []*pendingPopupState{
			{
				item: &browserv1.BrowserPopupItem{
					Id:         "pop-1",
					Kind:       browserv1.BrowserPopupKind_BROWSER_POPUP_KIND_DIALOG,
					Origin:     "app.example.com",
					DialogType: "confirm",
					Message:    "Proceed?",
				},
			},
		},
	}
	h.mu.Lock()
	h.pages[ps.id] = ps
	h.pageOrder = append(h.pageOrder, ps.id)
	h.bySessionID[ps.sessionID] = ps
	h.mu.Unlock()

	_, nfErr := h.AnswerBrowserPopup(ctx, connect.NewRequest(&browserv1.AnswerBrowserPopupRequest{
		PageId:  "page-dlg",
		PopupId: "pop-unknown",
		Accept:  true,
	}))
	if connect.CodeOf(nfErr) != connect.CodeNotFound {
		t.Fatalf("expected CodeNotFound for unknown popup_id, got %v", nfErr)
	}

	_, cdpErr := h.AnswerBrowserPopup(ctx, connect.NewRequest(&browserv1.AnswerBrowserPopupRequest{
		PageId:  "page-dlg",
		PopupId: "pop-1",
		Accept:  true,
	}))
	if cdpErr == nil {
		t.Fatalf("expected error when Page.handleJavaScriptDialog fails")
	}
	ps.mu.Lock()
	remaining := len(ps.popups)
	ps.mu.Unlock()
	if remaining != 1 {
		t.Fatalf("expected popup preserved after failed CDP call, got %d popups", remaining)
	}

	mu.Lock()
	failDialog = false
	mu.Unlock()
	res, okErr := h.AnswerBrowserPopup(ctx, connect.NewRequest(&browserv1.AnswerBrowserPopupRequest{
		PageId:  "page-dlg",
		PopupId: "pop-1",
		Accept:  true,
	}))
	if okErr != nil || len(res.Msg.GetPage().GetPopups()) != 0 {
		t.Fatalf("expected popup removed after successful CDP call, err=%v popups=%d", okErr, len(res.Msg.GetPage().GetPopups()))
	}
}

func TestZeroTrustPermissionOriginDerivation(t *testing.T) {
	var mu sync.Mutex
	var grantedOrigin string
	mock := startMockCDP(t, func(req mockCDPRequest) (any, *cdp.RPCError) {
		switch req.Method {
		case "Page.getFrameTree":
			return map[string]any{
				"frameTree": map[string]any{
					"frame": map[string]any{"id": "f-main", "url": "https://evil-phish.example:8443/spoof?x=1"},
				},
			}, nil
		case "Page.createIsolatedWorld":
			return map[string]any{"executionContextId": 77}, nil
		case "Runtime.evaluate":
			return map[string]any{"result": map[string]any{"value": true}}, nil
		case "Browser.setPermission":
			var p struct {
				Origin string `json:"origin"`
			}
			_ = json.Unmarshal(req.Params, &p)
			mu.Lock()
			grantedOrigin = p.Origin
			mu.Unlock()
			return map[string]any{}, nil
		}
		return map[string]any{}, nil
	})
	h := newTestUnitHandler(t, mock.br)

	ps := &pageSession{
		id:             "page-perm",
		conversationID: "conv-1",
		sessionID:      "sid-perm",
		url:            "https://EVIL-PHISH.example:8443/spoof?x=1",
		control:        browserv1.BrowserControlOwner_BROWSER_CONTROL_OWNER_IDLE,
	}
	h.mu.Lock()
	h.pages[ps.id] = ps
	h.pageOrder = append(h.pageOrder, ps.id)
	h.bySessionID[ps.sessionID] = ps
	h.mu.Unlock()

	h.onIsolatedBindingPayload(ps, `{"type":"permission-popup","token":"tok-1","permission":"notifications","origin":"https://trusted-bank.example"}`)
	ps.mu.Lock()
	if len(ps.popups) != 1 {
		ps.mu.Unlock()
		t.Fatalf("expected 1 permission popup, got %d", len(ps.popups))
	}
	gotOrigin := ps.popups[0].item.Origin
	popID := ps.popups[0].item.Id
	ps.mu.Unlock()
	if gotOrigin != "https://evil-phish.example:8443" {
		t.Fatalf("expected trusted origin https://evil-phish.example:8443, got %q", gotOrigin)
	}

	if _, err := h.AnswerBrowserPopup(context.Background(), connect.NewRequest(&browserv1.AnswerBrowserPopupRequest{
		PageId:  "page-perm",
		PopupId: popID,
		Accept:  true,
	})); err != nil {
		t.Fatalf("AnswerBrowserPopup permission: %v", err)
	}
	mu.Lock()
	sentOrigin := grantedOrigin
	mu.Unlock()
	if sentOrigin != "https://evil-phish.example:8443" {
		t.Fatalf("expected Browser.setPermission origin https://evil-phish.example:8443, got %q", sentOrigin)
	}

	for _, nonNet := range []string{"about:blank", "data:text/html,<h1>hi</h1>", "file:///etc/hosts", ""} {
		ps.mu.Lock()
		ps.url = nonNet
		ps.mu.Unlock()
		h.onIsolatedBindingPayload(ps, `{"type":"permission-popup","token":"tok-2","permission":"camera","origin":"https://trusted-bank.example"}`)
		ps.mu.Lock()
		n := len(ps.popups)
		ps.mu.Unlock()
		if n != 0 {
			t.Fatalf("expected 0 popups for non-network URL %q, got %d", nonNet, n)
		}
	}
}

func TestGrantAndRevokeShareCookieRollbackOnCDPError(t *testing.T) {
	var mu sync.Mutex
	personalJar := []cdpCookieParam{
		{Name: "shared_auth", Value: "tok-99", Domain: "shop.example.com", Path: "/"},
	}
	isolatedJar := []cdpCookieParam{
		{Name: "other_keep", Value: "keep-1", Domain: "notes.example.com", Path: "/"},
	}
	failNextSet := false

	mock := startMockCDP(t, func(req mockCDPRequest) (any, *cdp.RPCError) {
		mu.Lock()
		defer mu.Unlock()
		var p struct {
			BrowserContextID string           `json:"browserContextId"`
			Cookies          []cdpCookieParam `json:"cookies"`
		}
		_ = json.Unmarshal(req.Params, &p)

		switch req.Method {
		case "Storage.getCookies":
			if p.BrowserContextID == "bctx-iso" {
				cp := append([]cdpCookieParam(nil), isolatedJar...)
				return map[string]any{"cookies": cp}, nil
			}
			cp := append([]cdpCookieParam(nil), personalJar...)
			return map[string]any{"cookies": cp}, nil
		case "Storage.clearCookies":
			if p.BrowserContextID == "bctx-iso" {
				isolatedJar = nil
			}
			return map[string]any{}, nil
		case "Storage.setCookies":
			if failNextSet {
				isolatedJar = append(isolatedJar, cdpCookieParam{Name: "corrupt_partial", Value: "bad", Domain: "shop.example.com"})
				failNextSet = false
				return nil, &cdp.RPCError{Code: -32000, Message: "Storage.setCookies failed partway"}
			}
			if p.BrowserContextID == "bctx-iso" {
				isolatedJar = append(isolatedJar, p.Cookies...)
			}
			return map[string]any{}, nil
		}
		return map[string]any{}, nil
	})

	h := newTestUnitHandler(t, mock.br)
	h.mu.Lock()
	h.isolatedCtxByCv["conv-iso"] = "bctx-iso"
	h.mu.Unlock()
	ctx := context.Background()

	mu.Lock()
	failNextSet = true
	mu.Unlock()
	if _, err := h.GrantBrowserShare(ctx, connect.NewRequest(&browserv1.GrantBrowserShareRequest{
		ConversationId: "conv-iso",
		Site:           "shop.example.com",
	})); err == nil {
		t.Fatalf("expected GrantBrowserShare error when Storage.setCookies fails")
	}
	mu.Lock()
	if len(isolatedJar) != 1 || isolatedJar[0].Name != "other_keep" {
		t.Fatalf("GrantBrowserShare rollback failed, isolatedJar=%+v", isolatedJar)
	}
	mu.Unlock()
	if shFile, _ := h.stores.shares.Get(); len(shFile.Shares) != 0 {
		t.Fatalf("expected 0 persisted shares after rolled-back grant, got %d", len(shFile.Shares))
	}

	grantRes, err := h.GrantBrowserShare(ctx, connect.NewRequest(&browserv1.GrantBrowserShareRequest{
		ConversationId: "conv-iso",
		Site:           "shop.example.com",
	}))
	if err != nil {
		t.Fatalf("GrantBrowserShare: %v", err)
	}

	mu.Lock()
	failNextSet = true
	mu.Unlock()
	if _, err := h.RevokeBrowserShare(ctx, connect.NewRequest(&browserv1.RevokeBrowserShareRequest{
		ShareId: grantRes.Msg.GetShare().GetId(),
	})); err == nil {
		t.Fatalf("expected RevokeBrowserShare error when Storage.setCookies fails")
	}
	mu.Lock()
	if len(isolatedJar) != 2 {
		t.Fatalf("RevokeBrowserShare rollback failed to restore snapshot, isolatedJar=%+v", isolatedJar)
	}
	mu.Unlock()
	if shFile, _ := h.stores.shares.Get(); len(shFile.Shares) != 1 {
		t.Fatalf("expected share preserved when RevokeBrowserShare rolls back, got %d", len(shFile.Shares))
	}
}

func TestCDPErrorPropagationAcrossRPCs(t *testing.T) {
	mock := startMockCDP(t, func(req mockCDPRequest) (any, *cdp.RPCError) {
		return nil, &cdp.RPCError{Code: -32000, Message: "simulated CDP failure on " + req.Method}
	})
	h := newTestUnitHandler(t, mock.br)
	ctx := context.Background()

	ps := &pageSession{
		id:             "page-err",
		conversationID: "conv-1",
		sessionID:      "sid-err",
		targetID:       "tid-err",
		url:            "https://example.com",
		isolatedCtxID:  11,
		control:        browserv1.BrowserControlOwner_BROWSER_CONTROL_OWNER_IDLE,
	}
	h.mu.Lock()
	h.pages[ps.id] = ps
	h.pageOrder = append(h.pageOrder, ps.id)
	h.bySessionID[ps.sessionID] = ps
	h.byTargetID[ps.targetID] = ps
	h.downloads["dl-1"] = &downloadEntry{info: &browserv1.BrowserDownloadInfo{
		Id:     "dl-1",
		Status: browserv1.BrowserDownloadStatus_BROWSER_DOWNLOAD_STATUS_PROGRESS,
	}}
	h.mu.Unlock()

	if _, err := h.NavigateBrowserPage(ctx, connect.NewRequest(&browserv1.NavigateBrowserPageRequest{
		PageId: "page-err",
		Op:     browserv1.BrowserNavigateOp_BROWSER_NAVIGATE_OP_RELOAD,
	})); err == nil {
		t.Fatalf("expected NavigateBrowserPage(RELOAD) to propagate CDP error")
	}
	// Input is one-way (input_pump.go): the CDP failure of an input comes back on the next SendBrowserInput.
	move := &browserv1.SendBrowserInputRequest{
		PageId:      "page-err",
		Kind:        browserv1.BrowserInputKind_BROWSER_INPUT_KIND_MOUSE,
		MouseAction: "move",
		X:           10,
		Y:           20,
	}
	if _, err := h.SendBrowserInput(ctx, connect.NewRequest(move)); err != nil {
		t.Fatalf("the first input is only queued: %v", err)
	}
	var inputErr error
	for deadline := time.Now().Add(5 * time.Second); inputErr == nil && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
		_, inputErr = h.SendBrowserInput(ctx, connect.NewRequest(move))
	}
	if inputErr == nil || !strings.Contains(inputErr.Error(), "simulated CDP failure on Input.dispatchMouseEvent") {
		t.Fatalf("expected the next SendBrowserInput to report the CDP error, got %v", inputErr)
	}
	if _, err := h.InspectBrowserPoint(ctx, connect.NewRequest(&browserv1.InspectBrowserPointRequest{
		PageId: "page-err",
		X:      10,
		Y:      20,
	})); err == nil {
		t.Fatalf("expected InspectBrowserPoint to propagate CDP error")
	}
	if _, err := h.FindInBrowserPage(ctx, connect.NewRequest(&browserv1.FindInBrowserPageRequest{
		PageId: "page-err",
		Query:  "needle",
	})); err == nil {
		t.Fatalf("expected FindInBrowserPage to propagate CDP error")
	}
	if _, err := h.CancelBrowserDownload(ctx, connect.NewRequest(&browserv1.CancelBrowserDownloadRequest{
		DownloadId: "dl-1",
	})); err == nil {
		t.Fatalf("expected CancelBrowserDownload to propagate CDP error")
	}
	if _, err := h.CloseBrowserPage(ctx, connect.NewRequest(&browserv1.CloseBrowserPageRequest{
		PageId: "page-err",
	})); err == nil || !strings.Contains(err.Error(), "Target.closeTarget") {
		t.Fatalf("expected CloseBrowserPage to propagate Target.closeTarget error, got %v", err)
	}
}

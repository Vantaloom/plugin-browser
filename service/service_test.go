package service_test

import (
	"bytes"
	"context"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"connectrpc.com/connect"

	"vantaloom.dev/plugins/browser/locator"
	"vantaloom.dev/plugins/browser/service"
	commonv1 "vantaloom.dev/proto/gen/vantaloom/common/v1"
	browserv1 "vantaloom.dev/proto/gen/vantaloom/plugins/browser/v1"
	"vantaloom.dev/proto/gen/vantaloom/plugins/browser/v1/browserv1connect"
	"vantaloom.dev/sdk/go/transport"
)

func TestParseMissingLibsOutput(t *testing.T) {
	sample := `
	linux-vdso.so.1 (0x00007fff)
	libnss3.so => not found
	libgbm.so.1 => not found
	libc.so.6 => /lib/x86_64-linux-gnu/libc.so.6 (0x00007f)
`
	mErr := locator.ParseMissingLibsOutput(sample)
	if mErr == nil {
		t.Fatalf("expected MissingLibsError")
	}
	if len(mErr.Libraries) != 2 || mErr.Libraries[0] != "libnss3.so" || mErr.Libraries[1] != "libgbm.so.1" {
		t.Fatalf("unexpected libraries: %+v", mErr.Libraries)
	}
	if mErr.Command == "" {
		t.Fatalf("expected non-empty install command")
	}
}

func TestRealBrowserCDPEndToEnd(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	defer cancel()

	sharedCache := filepath.Join(os.TempDir(), "vantaloom-cft-shared")
	rk, err := locator.Discover(ctx, sharedCache, "")
	if err == nil && rk == nil {
		rk, err = locator.DownloadChromeForTesting(ctx, sharedCache, nil)
	}
	if err != nil || rk == nil {
		t.Skipf("no runnable or downloadable Chromium on this host (err=%v); skipping live CDP test", err)
	}
	t.Setenv("VTL_BROWSER_EXECUTABLE", rk.Executable)

	var uploadedSummary atomic.Value
	uploadedSummary.Store("")

	// Local test web app exercising inputs, links, <select>, dialogs, file upload, window.open, downloads & cookies!
	siteSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/login":
			http.SetCookie(w, &http.Cookie{
				Name:  "vtl_auth",
				Value: "secret-personal-token-42",
				Path:  "/",
			})
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(`<!doctype html><html><head><title>Signed In</title></head><body><h1>Logged In</h1></body></html>`))

		case "/whoami":
			cookieVal := "anonymous"
			if c, cErr := r.Cookie("vtl_auth"); cErr == nil {
				cookieVal = c.Value
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = fmt.Fprintf(w, `<!doctype html><html><head><title>Auth:%s</title></head><body><div id="who">%s</div></body></html>`, cookieVal, cookieVal)

		case "/popup-child":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(`<!doctype html><html><head><title>Popup Child Window</title></head><body><p>Opened in new tab</p></body></html>`))

		case "/download.txt":
			w.Header().Set("Content-Disposition", `attachment; filename="report-v3.txt"`)
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write(bytes.Repeat([]byte("VantaloomBrowserDownloadTest\n"), 64))

		default:
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(`<!doctype html>
<html>
<head>
  <meta charset="utf-8" />
  <title>Vantaloom Real CDP Workbench</title>
  <style>
    body { font-family: sans-serif; margin: 20px; background: #16181d; color: #f3f4f6; }
    #box { width: 240px; height: 32px; font-size: 16px; }
    #go-link { display: inline-block; margin-top: 12px; color: #60a5fa; }
    #sel { margin-top: 12px; width: 180px; height: 30px; }
  </style>
</head>
<body>
  <h1 id="hdr">UniqueNeedleAlpha NeedleBeta NeedleAlpha</h1>
  <input id="box" type="text" value="" placeholder="Type here" />
  <button id="apply-btn" onclick="document.title = 'Typed:' + document.getElementById('box').value">Apply</button>
  <br/>
  <a id="go-link" href="/popup-child" target="_blank" rel="noopener noreferrer">Open Child Tab</a>
  <br/>
  <select id="sel" onchange="document.title = 'Select:' + this.value">
    <option value="one">Option One</option>
    <option value="two">Option Two</option>
    <option value="three">Option Three</option>
  </select>
  <br/>
  <button id="prompt-btn" onclick="window.__promptOut = prompt('Enter code:', 'init'); document.title = 'Prompt:' + window.__promptOut;">Ask Prompt</button>
  <input id="file-in" type="file" accept=".txt,.md" onchange="document.title = 'File:' + (this.files[0] ? this.files[0].name + ':' + this.files[0].size : 'none')" />
  <a id="dl-link" href="/download.txt">Download Report</a>
</body>
</html>`))
		}
	}))
	defer siteSrv.Close()

	dataDir := t.TempDir()
	svc, err := service.NewHandler(ctx, service.Options{
		DataDir:          dataDir,
		IdleShutdownTime: 30 * time.Second,
	})
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}
	defer svc.Close()

	mux := http.NewServeMux()
	path, h := browserv1connect.NewBrowserServiceHandler(svc, transport.DefaultHandlerOptions()...)
	mux.Handle(path, h)
	rpcSrv := httptest.NewServer(mux)
	defer rpcSrv.Close()

	cli := browserv1connect.NewBrowserServiceClient(rpcSrv.Client(), rpcSrv.URL)

	// Subscribe to real-time BrowserService stream
	streamCtx, streamCancel := context.WithCancel(ctx)
	defer streamCancel()
	stream, err := cli.StreamBrowserEvents(streamCtx, connect.NewRequest(&browserv1.StreamBrowserEventsRequest{
		SubscriberId: "test-sub-1",
	}))
	if err != nil {
		t.Fatalf("StreamBrowserEvents: %v", err)
	}

	framesCh := make(chan *browserv1.BrowserFramePayload, 32)
	pagesCh := make(chan *browserv1.BrowserPageInfo, 64)
	openedCh := make(chan *browserv1.BrowserPageInfo, 16)
	ephemCh := make(chan *browserv1.BrowserEphemeralEvent, 64)
	dlCh := make(chan *browserv1.BrowserDownloadInfo, 16)
	noticeCh := make(chan *browserv1.BrowserAgentNotice, 16)

	go func() {
		for stream.Receive() {
			ev := stream.Msg()
			switch ev.GetKind() {
			case browserv1.BrowserEventKind_BROWSER_EVENT_KIND_FRAME:
				f := ev.GetFrame()
				select {
				case framesCh <- f:
				default:
				}
				_, _ = cli.AckBrowserFrame(context.Background(), connect.NewRequest(&browserv1.AckBrowserFrameRequest{
					PageId:   f.GetPageId(),
					FrameSeq: f.GetFrameSeq(),
				}))
			case browserv1.BrowserEventKind_BROWSER_EVENT_KIND_PAGE_UPDATED:
				select {
				case pagesCh <- ev.GetPage():
				default:
				}
			case browserv1.BrowserEventKind_BROWSER_EVENT_KIND_PAGE_OPENED:
				select {
				case openedCh <- ev.GetPage():
				default:
				}
			case browserv1.BrowserEventKind_BROWSER_EVENT_KIND_PAGE_EPHEMERAL:
				select {
				case ephemCh <- ev.GetEphemeral():
				default:
				}
			case browserv1.BrowserEventKind_BROWSER_EVENT_KIND_DOWNLOAD_UPDATED:
				select {
				case dlCh <- ev.GetDownload():
				default:
				}
			case browserv1.BrowserEventKind_BROWSER_EVENT_KIND_AGENT_NOTICE:
				select {
				case noticeCh <- ev.GetAgentNotice():
				default:
				}
			}
		}
	}()

	waitPage := func(pageID string, pred func(*browserv1.BrowserPageInfo) bool, desc string) *browserv1.BrowserPageInfo {
		t.Helper()
		deadline := time.After(12 * time.Second)
		for {
			snap, sErr := cli.GetBrowserSnapshot(ctx, connect.NewRequest(&browserv1.GetBrowserSnapshotRequest{}))
			if sErr == nil {
				for _, p := range snap.Msg.GetPages() {
					if p.GetId() == pageID && pred(p) {
						return p
					}
				}
			}
			select {
			case p := <-pagesCh:
				if p.GetId() == pageID && pred(p) {
					return p
				}
			case <-time.After(60 * time.Millisecond):
			case <-deadline:
				t.Fatalf("timed out waiting for %s on page %s", desc, pageID)
			}
		}
	}

	// 1. Open personal page & verify real JPEG screencast frame
	openRes, err := cli.OpenBrowserPage(ctx, connect.NewRequest(&browserv1.OpenBrowserPageRequest{
		Meta:           &commonv1.CommandMeta{CommandId: "cmd-open-1"},
		ClientPageId:   "page-main",
		ConversationId: "conv-1",
		Url:            siteSrv.URL + "/",
		Profile:        browserv1.BrowserProfileMode_BROWSER_PROFILE_MODE_PERSONAL,
		Viewport:       &browserv1.BrowserViewportSpec{Width: 900, Height: 640, Dpr: 1.5},
		Visible:        true,
	}))
	if err != nil {
		t.Fatalf("OpenBrowserPage: %v", err)
	}
	if openRes.Msg.GetPage().GetId() != "page-main" {
		t.Fatalf("expected page-main, got %s", openRes.Msg.GetPage().GetId())
	}

	waitPage("page-main", func(p *browserv1.BrowserPageInfo) bool {
		return !p.GetLoading() && p.GetTitle() == "Vantaloom Real CDP Workbench"
	}, "initial page title")

	select {
	case frame := <-framesCh:
		if len(frame.GetImageData()) < 500 {
			t.Fatalf("expected non-trivial frame bytes, got %d", len(frame.GetImageData()))
		}
		cfg, format, jErr := image.DecodeConfig(bytes.NewReader(frame.GetImageData()))
		if jErr != nil || cfg.Width <= 0 || cfg.Height <= 0 || "image/"+format != frame.GetMimeType() {
			t.Fatalf("unexpected frame image: %s w=%d h=%d (mime %q) err=%v", format, cfg.Width, cfg.Height, frame.GetMimeType(), jErr)
		}
		cssW := float64(frame.GetWidth()) / frame.GetDpr()
		if math.Abs(cssW-900.0) > 1.5 {
			t.Fatalf("HiDPI shrink regression: expected CSS display width ~900px at dpr=1.5, got %v (frame w=%d, dpr=%v)", cssW, frame.GetWidth(), frame.GetDpr())
		}
		// L48: the frame is rendered at the screen's density, not stretched from 1x.
		if frame.GetDpr() != 1.5 || cfg.Width != 1350 || cfg.Height != 960 {
			t.Fatalf("frame not at device pixels: %dx%d dpr %v, want 1350x960 at 1.5", cfg.Width, cfg.Height, frame.GetDpr())
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out waiting for real JPEG screencast frame")
	}

	// 2. Hit-test InspectBrowserPoint on #box input & FindInBrowserPage
	ptRes, err := cli.InspectBrowserPoint(ctx, connect.NewRequest(&browserv1.InspectBrowserPointRequest{
		PageId: "page-main",
		X:      80,
		Y:      85,
	}))
	if err != nil {
		t.Fatalf("InspectBrowserPoint: %v", err)
	}
	if !ptRes.Msg.GetEditable() {
		t.Logf("note: (80,85) editable=%v; finding exact input via click+type", ptRes.Msg.GetEditable())
	}

	_, err = cli.FindInBrowserPage(ctx, connect.NewRequest(&browserv1.FindInBrowserPageRequest{
		PageId: "page-main",
		Query:  "NeedleAlpha",
	}))
	if err != nil {
		t.Fatalf("FindInBrowserPage: %v", err)
	}
	var gotFind *browserv1.BrowserEphemeralEvent
	findDeadline := time.After(5 * time.Second)
	for gotFind == nil {
		select {
		case ep := <-ephemCh:
			if ep.GetEventType() == "find" && ep.GetFindQuery() == "NeedleAlpha" {
				gotFind = ep
			}
		case <-findDeadline:
			t.Fatalf("timed out waiting for find ephemeral event")
		}
	}
	if gotFind.GetFindTotal() != 2 || gotFind.GetFindActive() != 1 || len(gotFind.GetFindRects()) != 2 {
		t.Fatalf("unexpected find result: total=%d active=%d rects=%d", gotFind.GetFindTotal(), gotFind.GetFindActive(), len(gotFind.GetFindRects()))
	}

	// 3. Click input, type text via IME insertText, Ctrl+A & CopySelection, then click Apply
	findRectRes, _ := cli.FindInBrowserPage(ctx, connect.NewRequest(&browserv1.FindInBrowserPageRequest{
		PageId: "page-main",
		Query:  "Apply",
	}))
	_ = findRectRes
	var applyRect *browserv1.BrowserRect
	for applyRect == nil {
		select {
		case ep := <-ephemCh:
			if ep.GetEventType() == "find" && ep.GetFindQuery() == "Apply" && len(ep.GetFindRects()) > 0 {
				applyRect = ep.GetFindRects()[0]
			}
		case <-time.After(4 * time.Second):
			t.Fatalf("timed out locating Apply button")
		}
	}
	// Input #box sits directly to the left of #apply-btn on the same line
	inputX := max(30.0, applyRect.GetX()-100)
	inputY := applyRect.GetY() + applyRect.GetHeight()/2

	for _, act := range []string{"down", "up"} {
		_, _ = cli.SendBrowserInput(ctx, connect.NewRequest(&browserv1.SendBrowserInputRequest{
			PageId:      "page-main",
			Kind:        browserv1.BrowserInputKind_BROWSER_INPUT_KIND_MOUSE,
			MouseAction: act,
			X:           inputX,
			Y:           inputY,
			Button:      "left",
			ClickCount:  1,
		}))
	}
	_, _ = cli.SendBrowserInput(ctx, connect.NewRequest(&browserv1.SendBrowserInputRequest{
		PageId: "page-main",
		Kind:   browserv1.BrowserInputKind_BROWSER_INPUT_KIND_TEXT,
		Text:   "HelloVantaloom",
	}))
	// Select all (`Ctrl+A`) and verify CopyBrowserSelection!
	_, _ = cli.SendBrowserInput(ctx, connect.NewRequest(&browserv1.SendBrowserInputRequest{
		PageId:    "page-main",
		Kind:      browserv1.BrowserInputKind_BROWSER_INPUT_KIND_KEY,
		KeyAction: "down",
		Key:       "a",
		Code:      "KeyA",
		Modifiers: 2, // ctrl
	}))
	_, _ = cli.SendBrowserInput(ctx, connect.NewRequest(&browserv1.SendBrowserInputRequest{
		PageId:    "page-main",
		Kind:      browserv1.BrowserInputKind_BROWSER_INPUT_KIND_KEY,
		KeyAction: "up",
		Key:       "a",
		Code:      "KeyA",
		Modifiers: 2,
	}))
	cpRes, err := cli.CopyBrowserSelection(ctx, connect.NewRequest(&browserv1.CopyBrowserSelectionRequest{
		PageId: "page-main",
	}))
	if err != nil || cpRes.Msg.GetText() != "HelloVantaloom" {
		t.Fatalf("CopyBrowserSelection got %q, err=%v", cpRes.Msg.GetText(), err)
	}

	// Click Apply button and verify title updates
	btnX := applyRect.GetX() + applyRect.GetWidth()/2
	btnY := applyRect.GetY() + applyRect.GetHeight()/2
	for _, act := range []string{"down", "up"} {
		_, _ = cli.SendBrowserInput(ctx, connect.NewRequest(&browserv1.SendBrowserInputRequest{
			PageId:      "page-main",
			Kind:        browserv1.BrowserInputKind_BROWSER_INPUT_KIND_MOUSE,
			MouseAction: act,
			X:           btnX,
			Y:           btnY,
			Button:      "left",
			ClickCount:  1,
		}))
	}
	waitPage("page-main", func(p *browserv1.BrowserPageInfo) bool {
		return p.GetTitle() == "Typed:HelloVantaloom"
	}, "Typed title after clicking Apply")

	// 4. Test `<select>` native popup interception & AnswerBrowserPopup
	_, _ = cli.FindInBrowserPage(ctx, connect.NewRequest(&browserv1.FindInBrowserPageRequest{
		PageId: "page-main",
		Query:  "Option One",
	}))
	// Click `<select>` (below Open Child Tab link; let's locate "Open Child Tab" first!)
	_, _ = cli.FindInBrowserPage(ctx, connect.NewRequest(&browserv1.FindInBrowserPageRequest{
		PageId: "page-main",
		Query:  "Open Child Tab",
	}))
	var linkRect *browserv1.BrowserRect
	for linkRect == nil {
		select {
		case ep := <-ephemCh:
			if ep.GetEventType() == "find" && ep.GetFindQuery() == "Open Child Tab" && len(ep.GetFindRects()) > 0 {
				linkRect = ep.GetFindRects()[0]
			}
		case <-time.After(4 * time.Second):
			t.Fatalf("timed out locating Open Child Tab link")
		}
	}

	// Verify InspectBrowserPoint detects `<a href>` link!
	linkInspect, err := cli.InspectBrowserPoint(ctx, connect.NewRequest(&browserv1.InspectBrowserPointRequest{
		PageId: "page-main",
		X:      linkRect.GetX() + 10,
		Y:      linkRect.GetY() + linkRect.GetHeight()/2,
	}))
	if err != nil || !strings.HasSuffix(linkInspect.Msg.GetLink(), "/popup-child") {
		t.Fatalf("expected InspectBrowserPoint link ending in /popup-child, got %q (err=%v)", linkInspect.Msg.GetLink(), err)
	}

	// Click `<select>` positioned ~26px below linkRect
	selX := linkRect.GetX() + 30
	selY := linkRect.GetY() + linkRect.GetHeight() + 24
	for _, act := range []string{"down", "up"} {
		_, _ = cli.SendBrowserInput(ctx, connect.NewRequest(&browserv1.SendBrowserInputRequest{
			PageId:      "page-main",
			Kind:        browserv1.BrowserInputKind_BROWSER_INPUT_KIND_MOUSE,
			MouseAction: act,
			X:           selX,
			Y:           selY,
			Button:      "left",
			ClickCount:  1,
		}))
	}
	withSelect := waitPage("page-main", func(p *browserv1.BrowserPageInfo) bool {
		return len(p.GetPopups()) > 0 && p.GetPopups()[0].GetKind() == browserv1.BrowserPopupKind_BROWSER_POPUP_KIND_SELECT
	}, "select popup")
	selPopup := withSelect.GetPopups()[0]
	if len(selPopup.GetOptions()) != 3 {
		t.Fatalf("expected 3 select options, got %d", len(selPopup.GetOptions()))
	}
	_, err = cli.AnswerBrowserPopup(ctx, connect.NewRequest(&browserv1.AnswerBrowserPopupRequest{
		PageId:  "page-main",
		PopupId: selPopup.GetId(),
		Accept:  true,
		Index:   2, // "three"
	}))
	if err != nil {
		t.Fatalf("AnswerBrowserPopup select: %v", err)
	}
	waitPage("page-main", func(p *browserv1.BrowserPageInfo) bool {
		return p.GetTitle() == "Select:three" && len(p.GetPopups()) == 0
	}, "Select:three title")

	// 5. Test `prompt()` JavaScript dialog interception & AnswerBrowserPopup
	_, _ = cli.FindInBrowserPage(ctx, connect.NewRequest(&browserv1.FindInBrowserPageRequest{
		PageId: "page-main",
		Query:  "Ask Prompt",
	}))
	var promptBtnRect *browserv1.BrowserRect
	for promptBtnRect == nil {
		select {
		case ep := <-ephemCh:
			if ep.GetEventType() == "find" && ep.GetFindQuery() == "Ask Prompt" && len(ep.GetFindRects()) > 0 {
				promptBtnRect = ep.GetFindRects()[0]
			}
		case <-time.After(4 * time.Second):
			t.Fatalf("timed out locating Ask Prompt button")
		}
	}
	// Note: clicking a button that opens a JS dialog blocks CDP `Input.dispatchMouseEvent` until dialog is answered, so run click async!
	go func() {
		_, _ = cli.SendBrowserInput(ctx, connect.NewRequest(&browserv1.SendBrowserInputRequest{
			PageId:      "page-main",
			Kind:        browserv1.BrowserInputKind_BROWSER_INPUT_KIND_MOUSE,
			MouseAction: "down",
			X:           promptBtnRect.GetX() + 10,
			Y:           promptBtnRect.GetY() + promptBtnRect.GetHeight()/2,
			Button:      "left",
			ClickCount:  1,
		}))
		_, _ = cli.SendBrowserInput(ctx, connect.NewRequest(&browserv1.SendBrowserInputRequest{
			PageId:      "page-main",
			Kind:        browserv1.BrowserInputKind_BROWSER_INPUT_KIND_MOUSE,
			MouseAction: "up",
			X:           promptBtnRect.GetX() + 10,
			Y:           promptBtnRect.GetY() + promptBtnRect.GetHeight()/2,
			Button:      "left",
			ClickCount:  1,
		}))
	}()

	withDialog := waitPage("page-main", func(p *browserv1.BrowserPageInfo) bool {
		return len(p.GetPopups()) > 0 && p.GetPopups()[0].GetKind() == browserv1.BrowserPopupKind_BROWSER_POPUP_KIND_DIALOG
	}, "JS prompt dialog")
	dlg := withDialog.GetPopups()[0]
	if dlg.GetDialogType() != "prompt" || dlg.GetMessage() != "Enter code:" {
		t.Fatalf("unexpected dialog: %+v", dlg)
	}
	_, err = cli.AnswerBrowserPopup(ctx, connect.NewRequest(&browserv1.AnswerBrowserPopupRequest{
		PageId:  "page-main",
		PopupId: dlg.GetId(),
		Accept:  true,
		Value:   "7788",
	}))
	if err != nil {
		t.Fatalf("AnswerBrowserPopup dialog: %v", err)
	}
	waitPage("page-main", func(p *browserv1.BrowserPageInfo) bool {
		return p.GetTitle() == "Prompt:7788"
	}, "Prompt:7788 title")

	// 6. Test `target="_blank"` opening a sibling tab (`PAGE_OPENED` with `opener_id == "page-main"`)
	for _, act := range []string{"down", "up"} {
		_, _ = cli.SendBrowserInput(ctx, connect.NewRequest(&browserv1.SendBrowserInputRequest{
			PageId:      "page-main",
			Kind:        browserv1.BrowserInputKind_BROWSER_INPUT_KIND_MOUSE,
			MouseAction: act,
			X:           linkRect.GetX() + 15,
			Y:           linkRect.GetY() + linkRect.GetHeight()/2,
			Button:      "left",
			ClickCount:  1,
		}))
	}
	var childPage *browserv1.BrowserPageInfo
	popupDeadline := time.After(8 * time.Second)
	for childPage == nil {
		select {
		case op := <-openedCh:
			if op.GetOpenerId() == "page-main" {
				childPage = op
			}
		case <-popupDeadline:
			t.Fatalf("timed out waiting for target=_blank PAGE_OPENED")
		}
	}
	waitPage(childPage.GetId(), func(p *browserv1.BrowserPageInfo) bool {
		return p.GetTitle() == "Popup Child Window"
	}, "child popup window title")

	// 7. Test Personal -> Isolated Cookie Isolation, GrantBrowserShare & RevokeBrowserShare!
	_, err = cli.NavigateBrowserPage(ctx, connect.NewRequest(&browserv1.NavigateBrowserPageRequest{
		PageId: "page-main",
		Op:     browserv1.BrowserNavigateOp_BROWSER_NAVIGATE_OP_URL,
		Url:    siteSrv.URL + "/login",
	}))
	if err != nil {
		t.Fatalf("navigate /login: %v", err)
	}
	waitPage("page-main", func(p *browserv1.BrowserPageInfo) bool {
		return p.GetTitle() == "Signed In"
	}, "personal login")

	// Open an ISOLATED page in `conv-agent` on `/whoami` — MUST start anonymous!
	_, err = cli.OpenBrowserPage(ctx, connect.NewRequest(&browserv1.OpenBrowserPageRequest{
		ClientPageId:   "page-iso",
		ConversationId: "conv-agent",
		Url:            siteSrv.URL + "/whoami",
		Profile:        browserv1.BrowserProfileMode_BROWSER_PROFILE_MODE_ISOLATED,
		Viewport:       &browserv1.BrowserViewportSpec{Width: 800, Height: 600, Dpr: 1},
		Visible:        true,
	}))
	if err != nil {
		t.Fatalf("open isolated page: %v", err)
	}
	waitPage("page-iso", func(p *browserv1.BrowserPageInfo) bool {
		return p.GetTitle() == "Auth:anonymous"
	}, "isolated page starts anonymous")

	// Share `127.0.0.1` cookies from personal -> `conv-agent` isolated context!
	shareRes, err := cli.GrantBrowserShare(ctx, connect.NewRequest(&browserv1.GrantBrowserShareRequest{
		ConversationId: "conv-agent",
		Site:           "127.0.0.1",
		Via:            "user",
	}))
	if err != nil {
		t.Fatalf("GrantBrowserShare: %v", err)
	}
	waitPage("page-iso", func(p *browserv1.BrowserPageInfo) bool {
		return p.GetTitle() == "Auth:secret-personal-token-42"
	}, "isolated page receives shared cookie on reload")

	// Revoke share -> isolated page must immediately lose cookie and reload back to anonymous!
	_, err = cli.RevokeBrowserShare(ctx, connect.NewRequest(&browserv1.RevokeBrowserShareRequest{
		ShareId: shareRes.Msg.GetShare().GetId(),
	}))
	if err != nil {
		t.Fatalf("RevokeBrowserShare: %v", err)
	}
	waitPage("page-iso", func(p *browserv1.BrowserPageInfo) bool {
		return p.GetTitle() == "Auth:anonymous"
	}, "isolated page scrubbed back to anonymous after revoke")

	// 8. Test Lease Guard (`ACQUIRE_AGENT` -> close blocked -> `TAKE_OVER` -> `HAND_BACK` -> `RELEASE`)
	_, err = cli.UpdateBrowserLease(ctx, connect.NewRequest(&browserv1.UpdateBrowserLeaseRequest{
		PageId:    "page-iso",
		Op:        browserv1.BrowserLeaseOp_BROWSER_LEASE_OP_ACQUIRE_AGENT,
		AgentName: "Claude",
	}))
	if err != nil {
		t.Fatalf("ACQUIRE_AGENT: %v", err)
	}
	if _, cErr := cli.CloseBrowserPage(ctx, connect.NewRequest(&browserv1.CloseBrowserPageRequest{PageId: "page-iso"})); cErr == nil {
		t.Fatalf("expected CloseBrowserPage to be blocked while agent holds lease")
	}
	_, _ = cli.UpdateBrowserLease(ctx, connect.NewRequest(&browserv1.UpdateBrowserLeaseRequest{
		PageId: "page-iso",
		Op:     browserv1.BrowserLeaseOp_BROWSER_LEASE_OP_TAKE_OVER,
	}))
	waitPage("page-iso", func(p *browserv1.BrowserPageInfo) bool {
		return p.GetControl() == browserv1.BrowserControlOwner_BROWSER_CONTROL_OWNER_HUMAN
	}, "human take over")
	_, _ = cli.UpdateBrowserLease(ctx, connect.NewRequest(&browserv1.UpdateBrowserLeaseRequest{
		PageId: "page-iso",
		Op:     browserv1.BrowserLeaseOp_BROWSER_LEASE_OP_RELEASE,
	}))
	waitPage("page-iso", func(p *browserv1.BrowserPageInfo) bool {
		return p.GetControl() == browserv1.BrowserControlOwner_BROWSER_CONTROL_OWNER_IDLE
	}, "lease released")

	// 9. Verify forbidden `chrome://crash` trigger is rejected & empty isolated `conversation_id` is rejected!
	_, crashErr := cli.NavigateBrowserPage(ctx, connect.NewRequest(&browserv1.NavigateBrowserPageRequest{
		PageId: "page-iso",
		Op:     browserv1.BrowserNavigateOp_BROWSER_NAVIGATE_OP_URL,
		Url:    "chrome://crash",
	}))
	if connect.CodeOf(crashErr) != connect.CodeInvalidArgument {
		t.Fatalf("expected CodeInvalidArgument for chrome://crash, got %v", crashErr)
	}
	waitPage("page-iso", func(p *browserv1.BrowserPageInfo) bool {
		return !p.GetCrashed() && p.GetTitle() == "Auth:anonymous"
	}, "page remains healthy after rejected chrome://crash")

	_, emptyConvErr := cli.OpenBrowserPage(ctx, connect.NewRequest(&browserv1.OpenBrowserPageRequest{
		ClientPageId:   "page-bad-iso",
		ConversationId: "   ",
		Url:            siteSrv.URL + "/whoami",
		Profile:        browserv1.BrowserProfileMode_BROWSER_PROFILE_MODE_ISOLATED,
	}))
	if connect.CodeOf(emptyConvErr) != connect.CodeInvalidArgument {
		t.Fatalf("expected CodeInvalidArgument for empty isolated conversation_id, got %v", emptyConvErr)
	}

	// Close all pages cleanly
	for _, pid := range []string{"page-iso", childPage.GetId(), "page-main"} {
		if _, err := cli.CloseBrowserPage(ctx, connect.NewRequest(&browserv1.CloseBrowserPageRequest{PageId: pid})); err != nil {
			t.Fatalf("CloseBrowserPage(%s): %v", pid, err)
		}
	}
}

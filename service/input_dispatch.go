package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"connectrpc.com/connect"

	browserv1 "vantaloom.dev/proto/gen/vantaloom/plugins/browser/v1"
)

func (h *Handler) yieldToP0Inputs(ctx context.Context) error {
	const p0GraceNs = int64(8 * time.Millisecond)
	for h.activeP0Inputs.Load() > 0 || time.Now().UnixNano()-h.lastP0InputNs.Load() < p0GraceNs {
		select {
		case <-ctx.Done():
			return connect.NewError(connect.CodeCanceled, ctx.Err())
		case <-time.After(2 * time.Millisecond):
		}
	}
	return nil
}

func (h *Handler) ConfigureBrowserPage(
	ctx context.Context,
	req *connect.Request[browserv1.ConfigureBrowserPageRequest],
) (*connect.Response[browserv1.ConfigureBrowserPageResponse], error) {
	ps, err := h.getPage(req.Msg.GetPageId())
	if err != nil {
		return nil, err
	}

	msg := req.Msg
	hasViewport := msg.GetHasViewport() && msg.GetViewport() != nil
	var m deviceMetrics
	if hasViewport {
		vp := msg.GetViewport()
		if m, err = newDeviceMetrics(vp.GetWidth(), vp.GetHeight(), vp.GetDpr()); err != nil {
			return nil, connect.NewError(connect.CodeInvalidArgument, err)
		}
	}

	ps.mu.Lock()
	needMetrics := false
	needScreencast := false
	changedMeta := false

	if msg.GetHasZoom() {
		z := min(3.0, max(0.25, msg.GetZoom()))
		if ps.zoom != z {
			ps.zoom = z
			needMetrics = true
			changedMeta = true
		}
	}
	if hasViewport {
		if ps.viewportWidth != m.cssW || ps.viewportHeight != m.cssH || ps.viewportDPR != m.dpr {
			ps.viewportWidth = m.cssW
			ps.viewportHeight = m.cssH
			ps.viewportDPR = m.dpr
			needMetrics = true
			needScreencast = true
		}
	}
	if msg.GetHasVisible() {
		if ps.visible != msg.GetVisible() || (msg.GetVisible() && !ps.screencasting) {
			ps.visible = msg.GetVisible()
			needScreencast = true
		}
	}
	w, ht, dpr, zoom := ps.viewportWidth, ps.viewportHeight, ps.viewportDPR, ps.zoom
	hasSession := ps.sessionID != "" && !ps.crashed
	if changedMeta {
		ps.revision++
	}
	info := ps.cloneProtoLocked()
	ps.mu.Unlock()

	h.mu.RLock()
	br := h.browser
	h.mu.RUnlock()

	if br != nil && hasSession {
		if needMetrics {
			if err := h.applyViewportAndZoom(ctx, br, ps, w, ht, dpr, zoom); err != nil {
				return nil, toConnectError(err)
			}
		}
		if needScreencast {
			h.syncScreencast(ctx, br, ps)
		}
		if needMetrics {
			go func() {
				sCtx, cancel := context.WithTimeout(h.rootCtx, 2*time.Second)
				defer cancel()
				h.captureCrispKeyframe(sCtx, br, ps)
			}()
		}
	}
	if changedMeta {
		h.broadcast(&browserv1.StreamBrowserEventsResponse{
			Kind: browserv1.BrowserEventKind_BROWSER_EVENT_KIND_PAGE_UPDATED,
			Page: info,
		})
	}
	return connect.NewResponse(&browserv1.ConfigureBrowserPageResponse{Page: info}), nil
}

func (h *Handler) SendBrowserInput(
	_ context.Context,
	req *connect.Request[browserv1.SendBrowserInputRequest],
) (*connect.Response[browserv1.SendBrowserInputResponse], error) {
	ps, err := h.getPage(req.Msg.GetPageId())
	if err != nil {
		return nil, err
	}
	m := req.Msg
	switch m.GetKind() {
	case browserv1.BrowserInputKind_BROWSER_INPUT_KIND_MOUSE, browserv1.BrowserInputKind_BROWSER_INPUT_KIND_LEAVE,
		browserv1.BrowserInputKind_BROWSER_INPUT_KIND_WHEEL, browserv1.BrowserInputKind_BROWSER_INPUT_KIND_KEY,
		browserv1.BrowserInputKind_BROWSER_INPUT_KIND_TEXT:
	default:
		return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("unsupported input kind: %v", m.GetKind()))
	}
	ps.mu.Lock()
	sid := ps.sessionID
	ctrl := ps.control
	hasPopups := len(ps.popups) > 0
	ps.mu.Unlock()

	if ctrl == browserv1.BrowserControlOwner_BROWSER_CONTROL_OWNER_AGENT || hasPopups {
		return connect.NewResponse(&browserv1.SendBrowserInputResponse{}), nil
	}

	h.mu.RLock()
	br := h.browser
	h.mu.RUnlock()
	if br == nil || sid == "" {
		return nil, connect.NewError(connect.CodeFailedPrecondition, errors.New("page has no active browser session"))
	}

	if (m.GetKind() == browserv1.BrowserInputKind_BROWSER_INPUT_KIND_MOUSE && m.GetMouseAction() == "down") ||
		(m.GetKind() == browserv1.BrowserInputKind_BROWSER_INPUT_KIND_KEY && m.GetKeyAction() == "down") {
		h.mu.Lock()
		h.lastInputPageID = ps.id
		h.lastInputAt = time.Now()
		h.mu.Unlock()
	}

	// Queued for the page's input pump (input_pump.go): the reply does not wait for Chromium. A failure of an earlier
	// input is reported now; this input is still queued (one refused event must not eat the next keystroke).
	failed := ps.inputs.takeFailure()
	if ps.inputs.enqueue(m) {
		go h.runInputPump(ps)
	}
	if failed != nil {
		return nil, toConnectError(fmt.Errorf("an earlier input failed: %w", failed))
	}
	return connect.NewResponse(&browserv1.SendBrowserInputResponse{}), nil
}

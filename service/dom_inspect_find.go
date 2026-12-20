package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"connectrpc.com/connect"

	browserv1 "vantaloom.dev/proto/gen/vantaloom/plugins/browser/v1"
)

func (h *Handler) onIsolatedBindingPayload(ps *pageSession, raw string) {
	var ev struct {
		Type            string  `json:"type"`
		Cursor          string  `json:"cursor"`
		URL             string  `json:"url"`
		Title           string  `json:"title"`
		Token           string  `json:"token"`
		Permission      string  `json:"permission"`
		Multiple        bool    `json:"multiple"`
		SelectedIndex   int32   `json:"selectedIndex"`
		SelectedIndices []int32 `json:"selectedIndices"`
		InputType       string  `json:"inputType"`
		CurrentValue    string  `json:"currentValue"`
		MinValue        string  `json:"minValue"`
		MaxValue        string  `json:"maxValue"`
		StepValue       string  `json:"stepValue"`
		Rect            *struct {
			X      float64 `json:"x"`
			Y      float64 `json:"y"`
			Width  float64 `json:"width"`
			Height float64 `json:"height"`
		} `json:"rect"`
		Options []struct {
			Label    string `json:"label"`
			Disabled bool   `json:"disabled"`
			IsGroup  bool   `json:"isGroup"`
		} `json:"options"`
	}
	if json.Unmarshal([]byte(raw), &ev) != nil {
		return
	}

	switch ev.Type {
	case "cursor":
		h.broadcast(&browserv1.StreamBrowserEventsResponse{
			Kind: browserv1.BrowserEventKind_BROWSER_EVENT_KIND_PAGE_EPHEMERAL,
			Ephemeral: &browserv1.BrowserEphemeralEvent{
				PageId:    ps.id,
				EventType: "cursor",
				Cursor:    ev.Cursor,
			},
		})
	case "hover-link":
		h.broadcast(&browserv1.StreamBrowserEventsResponse{
			Kind: browserv1.BrowserEventKind_BROWSER_EVENT_KIND_PAGE_EPHEMERAL,
			Ephemeral: &browserv1.BrowserEphemeralEvent{
				PageId:    ps.id,
				EventType: "hover-link",
				HoverUrl:  ev.URL,
			},
		})
	case "caret":
		var cRect *browserv1.BrowserRect
		hasCaret := false
		if ev.Rect != nil {
			hasCaret = true
			cRect = &browserv1.BrowserRect{
				X:      ev.Rect.X,
				Y:      ev.Rect.Y,
				Width:  ev.Rect.Width,
				Height: ev.Rect.Height,
			}
		}
		h.broadcast(&browserv1.StreamBrowserEventsResponse{
			Kind: browserv1.BrowserEventKind_BROWSER_EVENT_KIND_PAGE_EPHEMERAL,
			Ephemeral: &browserv1.BrowserEphemeralEvent{
				PageId:    ps.id,
				EventType: "caret",
				HasCaret:  hasCaret,
				CaretRect: cRect,
			},
		})
	case "title":
		if ev.Title != "" {
			ps.mu.Lock()
			if ps.title != ev.Title {
				ps.title = ev.Title
				ps.revision++
				info := ps.cloneProtoLocked()
				curURL, fav := ps.url, ps.favicon
				ps.mu.Unlock()
				h.broadcast(&browserv1.StreamBrowserEventsResponse{
					Kind: browserv1.BrowserEventKind_BROWSER_EVENT_KIND_PAGE_UPDATED,
					Page: info,
				})
				if curURL != "" && !strings.HasPrefix(curURL, "about:") {
					h.recordHistory(curURL, ev.Title, fav)
				}
			} else {
				ps.mu.Unlock()
			}
		}
	case "favicon":
		if ev.URL != "" {
			ps.mu.Lock()
			if ps.favicon != ev.URL {
				ps.favicon = ev.URL
				ps.revision++
				info := ps.cloneProtoLocked()
				ps.mu.Unlock()
				h.broadcast(&browserv1.StreamBrowserEventsResponse{
					Kind: browserv1.BrowserEventKind_BROWSER_EVENT_KIND_PAGE_UPDATED,
					Page: info,
				})
			} else {
				ps.mu.Unlock()
			}
		}
	case "select-popup":
		if ev.Rect == nil || strings.TrimSpace(ev.Token) == "" {
			return
		}
		opts := make([]*browserv1.BrowserSelectOption, len(ev.Options))
		for i, o := range ev.Options {
			opts[i] = &browserv1.BrowserSelectOption{
				Label:    o.Label,
				Disabled: o.Disabled,
				IsGroup:  o.IsGroup,
			}
		}
		origin := siteOriginLabel("", ps)
		ps.mu.Lock()
		ps.popupSeq++
		item := &browserv1.BrowserPopupItem{
			Id:              fmt.Sprintf("pop-%d", ps.popupSeq),
			Kind:            browserv1.BrowserPopupKind_BROWSER_POPUP_KIND_SELECT,
			Origin:          origin,
			Rect:            &browserv1.BrowserRect{X: ev.Rect.X, Y: ev.Rect.Y, Width: ev.Rect.Width, Height: ev.Rect.Height},
			Options:         opts,
			SelectedIndex:   ev.SelectedIndex,
			Multiple:        ev.Multiple,
			SelectedIndices: ev.SelectedIndices,
		}
		ps.popups = append(ps.popups, &pendingPopupState{item: item, selectToken: ev.Token})
		ps.revision++
		info := ps.cloneProtoLocked()
		ps.mu.Unlock()
		h.broadcast(&browserv1.StreamBrowserEventsResponse{
			Kind: browserv1.BrowserEventKind_BROWSER_EVENT_KIND_PAGE_UPDATED,
			Page: info,
		})
	case "input-picker-popup":
		if ev.Rect == nil || strings.TrimSpace(ev.Token) == "" {
			return
		}
		var kind browserv1.BrowserPopupKind
		switch ev.InputType {
		case "date", "time", "datetime-local", "month", "week":
			kind = browserv1.BrowserPopupKind_BROWSER_POPUP_KIND_DATE_TIME
		case "color":
			kind = browserv1.BrowserPopupKind_BROWSER_POPUP_KIND_COLOR
		default:
			return
		}
		origin := siteOriginLabel("", ps)
		ps.mu.Lock()
		ps.popupSeq++
		item := &browserv1.BrowserPopupItem{
			Id:           fmt.Sprintf("pop-%d", ps.popupSeq),
			Kind:         kind,
			Origin:       origin,
			Rect:         &browserv1.BrowserRect{X: ev.Rect.X, Y: ev.Rect.Y, Width: ev.Rect.Width, Height: ev.Rect.Height},
			InputType:    ev.InputType,
			CurrentValue: ev.CurrentValue,
			MinValue:     ev.MinValue,
			MaxValue:     ev.MaxValue,
			StepValue:    ev.StepValue,
		}
		ps.popups = append(ps.popups, &pendingPopupState{item: item, selectToken: ev.Token})
		ps.revision++
		info := ps.cloneProtoLocked()
		ps.mu.Unlock()
		h.broadcast(&browserv1.StreamBrowserEventsResponse{
			Kind: browserv1.BrowserEventKind_BROWSER_EVENT_KIND_PAGE_UPDATED,
			Page: info,
		})
	case "permission-popup":
		if strings.TrimSpace(ev.Token) == "" || mapPermissionName(ev.Permission) == "" {
			return
		}
		ps.mu.Lock()
		trustedOrigin, err := deriveTrustedOrigin(ps.url)
		if err != nil {
			ps.mu.Unlock()
			return
		}
		ps.popupSeq++
		item := &browserv1.BrowserPopupItem{
			Id:         fmt.Sprintf("pop-%d", ps.popupSeq),
			Kind:       browserv1.BrowserPopupKind_BROWSER_POPUP_KIND_PERMISSION,
			Origin:     trustedOrigin,
			Permission: ev.Permission,
		}
		ps.popups = append(ps.popups, &pendingPopupState{
			item:          item,
			permToken:     ev.Token,
			trustedOrigin: trustedOrigin,
		})
		ps.revision++
		info := ps.cloneProtoLocked()
		ps.mu.Unlock()
		h.broadcast(&browserv1.StreamBrowserEventsResponse{
			Kind: browserv1.BrowserEventKind_BROWSER_EVENT_KIND_PAGE_UPDATED,
			Page: info,
		})
	}
}

func (h *Handler) InspectBrowserPoint(
	ctx context.Context,
	req *connect.Request[browserv1.InspectBrowserPointRequest],
) (*connect.Response[browserv1.InspectBrowserPointResponse], error) {
	ps, err := h.getPage(req.Msg.GetPageId())
	if err != nil {
		return nil, err
	}
	if err := ps.inputs.drained(ctx); err != nil {
		return nil, toConnectError(err)
	}
	ps.mu.Lock()
	ps.initConcurrencyGuards()
	sem, sid := ps.inspectSem, ps.sessionID
	ps.mu.Unlock()

	h.mu.RLock()
	br := h.browser
	h.mu.RUnlock()
	if br == nil || sid == "" {
		return nil, connect.NewError(connect.CodeFailedPrecondition, errors.New("page has no active browser session"))
	}

	if err := h.yieldToP0Inputs(ctx); err != nil {
		return nil, err
	}
	select {
	case h.globalInspectSem <- struct{}{}:
		defer func() { <-h.globalInspectSem }()
	case <-ctx.Done():
		return nil, connect.NewError(connect.CodeCanceled, ctx.Err())
	}
	select {
	case sem <- struct{}{}:
		defer func() { <-sem }()
	case <-ctx.Done():
		return nil, connect.NewError(connect.CodeCanceled, ctx.Err())
	}
	if err := h.yieldToP0Inputs(ctx); err != nil {
		return nil, err
	}

	var out struct {
		Link     string `json:"link"`
		Editable bool   `json:"editable"`
	}
	expr := fmt.Sprintf("window.__vtlInspectPoint(%f, %f)", req.Msg.GetX(), req.Msg.GetY())
	if err := h.evalIsolatedJSON(ctx, br, ps, expr, &out); err != nil {
		return nil, toConnectError(err)
	}
	return connect.NewResponse(&browserv1.InspectBrowserPointResponse{Link: out.Link, Editable: out.Editable}), nil
}

func (h *Handler) CopyBrowserSelection(
	ctx context.Context,
	req *connect.Request[browserv1.CopyBrowserSelectionRequest],
) (*connect.Response[browserv1.CopyBrowserSelectionResponse], error) {
	ps, err := h.getPage(req.Msg.GetPageId())
	if err != nil {
		return nil, err
	}
	if err := ps.inputs.drained(ctx); err != nil {
		return nil, toConnectError(err)
	}
	ps.mu.Lock()
	sid := ps.sessionID
	ps.mu.Unlock()

	h.mu.RLock()
	br := h.browser
	h.mu.RUnlock()
	if br == nil || sid == "" {
		return nil, connect.NewError(connect.CodeFailedPrecondition, errors.New("page has no active browser session"))
	}
	var text string
	if err := h.evalIsolatedJSON(ctx, br, ps, "window.__vtlCopySelection()", &text); err != nil {
		return nil, toConnectError(err)
	}
	return connect.NewResponse(&browserv1.CopyBrowserSelectionResponse{Text: text}), nil
}

func (h *Handler) FindInBrowserPage(
	ctx context.Context,
	req *connect.Request[browserv1.FindInBrowserPageRequest],
) (*connect.Response[browserv1.FindInBrowserPageResponse], error) {
	ps, err := h.getPage(req.Msg.GetPageId())
	if err != nil {
		return nil, err
	}
	ps.mu.Lock()
	sid := ps.sessionID
	ps.mu.Unlock()

	h.mu.RLock()
	br := h.browser
	h.mu.RUnlock()
	if br == nil || sid == "" {
		return nil, connect.NewError(connect.CodeFailedPrecondition, errors.New("page has no active browser session"))
	}

	var findRes struct {
		Query  string `json:"query"`
		Active uint32 `json:"active"`
		Total  uint32 `json:"total"`
		Rects  []struct {
			X      float64 `json:"x"`
			Y      float64 `json:"y"`
			Width  float64 `json:"width"`
			Height float64 `json:"height"`
			Active bool    `json:"active"`
		} `json:"rects"`
	}
	expr := fmt.Sprintf("window.__vtlFind(%s, %v)", jsQuote(req.Msg.GetQuery()), req.Msg.GetBackwards())
	if err := h.evalIsolatedJSON(ctx, br, ps, expr, &findRes); err != nil {
		return nil, toConnectError(err)
	}

	rects := make([]*browserv1.BrowserRect, len(findRes.Rects))
	for i, r := range findRes.Rects {
		rects[i] = &browserv1.BrowserRect{X: r.X, Y: r.Y, Width: r.Width, Height: r.Height, Active: r.Active}
	}
	h.broadcast(&browserv1.StreamBrowserEventsResponse{
		Kind: browserv1.BrowserEventKind_BROWSER_EVENT_KIND_PAGE_EPHEMERAL,
		Ephemeral: &browserv1.BrowserEphemeralEvent{
			PageId:     ps.id,
			EventType:  "find",
			FindQuery:  findRes.Query,
			FindActive: findRes.Active,
			FindTotal:  findRes.Total,
			FindRects:  rects,
		},
	})
	return connect.NewResponse(&browserv1.FindInBrowserPageResponse{}), nil
}

func (h *Handler) StopFindInBrowserPage(
	ctx context.Context,
	req *connect.Request[browserv1.StopFindInBrowserPageRequest],
) (*connect.Response[browserv1.StopFindInBrowserPageResponse], error) {
	ps, err := h.getPage(req.Msg.GetPageId())
	if err != nil {
		return nil, err
	}
	ps.mu.Lock()
	sid := ps.sessionID
	ps.mu.Unlock()

	h.mu.RLock()
	br := h.browser
	h.mu.RUnlock()
	if br != nil && sid != "" {
		if err := h.evalIsolatedJSON(ctx, br, ps, "window.__vtlStopFind()", nil); err != nil {
			return nil, toConnectError(err)
		}
	}
	h.broadcast(&browserv1.StreamBrowserEventsResponse{
		Kind: browserv1.BrowserEventKind_BROWSER_EVENT_KIND_PAGE_EPHEMERAL,
		Ephemeral: &browserv1.BrowserEphemeralEvent{
			PageId:    ps.id,
			EventType: "find",
		},
	})
	return connect.NewResponse(&browserv1.StopFindInBrowserPageResponse{}), nil
}

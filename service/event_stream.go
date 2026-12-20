package service

import (
	"context"
	"time"

	"connectrpc.com/connect"

	browserv1 "vantaloom.dev/proto/gen/vantaloom/plugins/browser/v1"
)

func (h *Handler) subscriberCount() int {
	h.subMu.RLock()
	n := len(h.subs)
	h.subMu.RUnlock()
	return n
}

func (h *Handler) broadcast(ev *browserv1.StreamBrowserEventsResponse) {
	h.subMu.RLock()
	defer h.subMu.RUnlock()
	for _, ch := range h.subs {
		select {
		case ch <- ev:
		default:
			if ev.Kind != browserv1.BrowserEventKind_BROWSER_EVENT_KIND_FRAME {
				select {
				case <-ch:
				default:
				}
				select {
				case ch <- ev:
				default:
				}
			}
		}
	}
}

func (h *Handler) StreamBrowserEvents(
	ctx context.Context,
	_ *connect.Request[browserv1.StreamBrowserEventsRequest],
	stream *connect.ServerStream[browserv1.StreamBrowserEventsResponse],
) error {
	ch := make(chan *browserv1.StreamBrowserEventsResponse, 128)
	h.subMu.Lock()
	h.nextSub++
	subID := h.nextSub
	h.subs[subID] = ch
	h.subMu.Unlock()

	defer func() {
		h.subMu.Lock()
		if _, ok := h.subs[subID]; ok {
			delete(h.subs, subID)
			close(ch)
		}
		h.subMu.Unlock()
	}()

	if err := stream.Send(&browserv1.StreamBrowserEventsResponse{
		Kind:     browserv1.BrowserEventKind_BROWSER_EVENT_KIND_SNAPSHOT,
		Snapshot: h.buildSnapshotResponse(),
	}); err != nil {
		return err
	}

	go func() {
		h.mu.RLock()
		br := h.browser
		var active []*pageSession
		for _, ps := range h.pages {
			ps.mu.Lock()
			if ps.visible && !ps.crashed && ps.sessionID != "" && (ps.url != "" || ps.openerID != "") {
				active = append(active, ps)
			}
			ps.mu.Unlock()
		}
		h.mu.RUnlock()
		if br != nil {
			for _, ps := range active {
				sCtx, cancel := context.WithTimeout(h.rootCtx, 2*time.Second)
				h.captureCrispKeyframe(sCtx, br, ps)
				cancel()
			}
		}
	}()

	for {
		select {
		case <-ctx.Done():
			return nil
		case <-h.rootCtx.Done():
			return nil
		case ev, ok := <-ch:
			if !ok {
				return nil
			}
			if err := stream.Send(ev); err != nil {
				return err
			}
		}
	}
}

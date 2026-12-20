package cdp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"golang.org/x/net/websocket"

	"vantaloom.dev/sdk/go/proc"
)

// RPCError represents a CDP protocol error object.
type RPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    string `json:"data,omitempty"`
}

func (e *RPCError) Error() string {
	if e.Data != "" {
		return fmt.Sprintf("cdp error %d: %s (%s)", e.Code, e.Message, e.Data)
	}
	return fmt.Sprintf("cdp error %d: %s", e.Code, e.Message)
}

type cdpWireMsg struct {
	ID        uint64          `json:"id,omitempty"`
	SessionID string          `json:"sessionId,omitempty"`
	Method    string          `json:"method,omitempty"`
	Params    json.RawMessage `json:"params,omitempty"`
	Result    json.RawMessage `json:"result,omitempty"`
	Error     *RPCError       `json:"error,omitempty"`
}

// Event carries an inbound CDP notification (either browser-level when SessionID == "" or target-scoped).
type Event struct {
	SessionID string
	Method    string
	Params    json.RawMessage
}

// ConnectWS dials an existing CDP WebSocket endpoint without managing an OS process.
func ConnectWS(wsURL string) (*Browser, error) {
	wsCfg, err := websocket.NewConfig(wsURL, "http://127.0.0.1")
	if err != nil {
		return nil, err
	}
	wsConn, err := websocket.DialConfig(wsCfg)
	if err != nil {
		return nil, fmt.Errorf("dial cdp websocket %s: %w", wsURL, err)
	}
	wsConn.MaxPayloadBytes = 32 * 1024 * 1024
	return newBrowserFromConn(wsConn, wsURL, nil, ""), nil
}

func newBrowserFromConn(wsConn *websocket.Conn, wsURL string, mp *proc.ManagedProcess, userDataDir string) *Browser {
	b := &Browser{
		proc:        mp,
		userDataDir: userDataDir,
		ws:          wsConn,
		wsURL:       wsURL,
		pending:     make(map[uint64]chan cdpWireMsg),
		eventCh:     make(chan Event, 1024),
		subs:        make(map[uint64]func(Event)),
		closedCh:    make(chan struct{}),
	}

	go b.eventLoop()
	go b.readLoop()
	if mp != nil {
		go func() {
			<-mp.Done()
			b.procExited.Store(true)
			_ = b.Close()
		}()
	}
	return b
}

func (b *Browser) readLoop() {
	defer func() {
		_ = b.Close()
	}()
	for {
		var raw string
		if err := websocket.Message.Receive(b.ws, &raw); err != nil {
			return
		}
		var msg cdpWireMsg
		if err := json.Unmarshal([]byte(raw), &msg); err != nil {
			continue
		}
		if msg.ID != 0 {
			b.pendMu.Lock()
			ch, ok := b.pending[msg.ID]
			if ok {
				delete(b.pending, msg.ID)
			}
			b.pendMu.Unlock()
			if ok {
				ch <- msg
			}
			continue
		}
		if msg.Method != "" {
			ev := Event{
				SessionID: msg.SessionID,
				Method:    msg.Method,
				Params:    msg.Params,
			}
			// Never invoke event subscribers synchronously on readLoop: push to eventCh so RPC replies
			// (such as P0_INTERACTIVE Input.dispatchMouseEvent) are resolved in microseconds without head-of-line blocking.
			select {
			case b.eventCh <- ev:
			default:
				if msg.Method != "Page.screencastFrame" {
					go b.dispatchEvent(ev)
				}
			}
		}
	}
}

func (b *Browser) eventLoop() {
	for {
		select {
		case <-b.closedCh:
			return
		case ev := <-b.eventCh:
			b.dispatchEvent(ev)
		}
	}
}

func (b *Browser) dispatchEvent(ev Event) {
	b.subMu.RLock()
	handlers := make([]func(Event), 0, len(b.subs))
	for _, fn := range b.subs {
		handlers = append(handlers, fn)
	}
	b.subMu.RUnlock()
	for _, fn := range handlers {
		fn(ev)
	}
}

// Subscribe registers an event listener and returns an idempotent unsubscribe function.
func (b *Browser) Subscribe(fn func(Event)) func() {
	b.subMu.Lock()
	b.nextSubID++
	id := b.nextSubID
	b.subs[id] = fn
	b.subMu.Unlock()

	var once sync.Once
	return func() {
		once.Do(func() {
			b.subMu.Lock()
			delete(b.subs, id)
			b.subMu.Unlock()
		})
	}
}

// Call invokes a CDP method (optionally scoped to `sessionID` when non-empty) and decodes `result` into `dst`.
func (b *Browser) Call(ctx context.Context, sessionID string, method string, params any, dst any) error {
	id := b.nextID.Add(1)
	var rawParams json.RawMessage
	if params != nil {
		enc, err := json.Marshal(params)
		if err != nil {
			return err
		}
		rawParams = enc
	}

	ch := make(chan cdpWireMsg, 1)
	b.pendMu.Lock()
	select {
	case <-b.closedCh:
		b.pendMu.Unlock()
		return errors.New("cdp: browser connection closed")
	default:
	}
	b.pending[id] = ch
	b.pendMu.Unlock()

	payload, err := json.Marshal(cdpWireMsg{
		ID:        id,
		SessionID: sessionID,
		Method:    method,
		Params:    rawParams,
	})
	if err != nil {
		b.pendMu.Lock()
		delete(b.pending, id)
		b.pendMu.Unlock()
		return err
	}

	b.writeMu.Lock()
	wErr := websocket.Message.Send(b.ws, string(payload))
	b.writeMu.Unlock()
	if wErr != nil {
		b.pendMu.Lock()
		delete(b.pending, id)
		b.pendMu.Unlock()
		return wErr
	}

	select {
	case <-ctx.Done():
		b.pendMu.Lock()
		delete(b.pending, id)
		b.pendMu.Unlock()
		return ctx.Err()
	case <-b.closedCh:
		return errors.New("cdp: browser connection closed while awaiting response")
	case resp := <-ch:
		if resp.Error != nil {
			return resp.Error
		}
		if dst != nil && len(resp.Result) > 0 {
			return json.Unmarshal(resp.Result, dst)
		}
		return nil
	}
}

// SendNoWait sends a fire-and-forget CDP command (such as Page.screencastFrameAck) without allocating
// a response channel, timer, or goroutine. readLoop silently ignores the unclaimed response ID.
func (b *Browser) SendNoWait(sessionID string, method string, params any) {
	select {
	case <-b.closedCh:
		return
	default:
	}
	id := b.nextID.Add(1)
	var rawParams json.RawMessage
	if params != nil {
		enc, err := json.Marshal(params)
		if err != nil {
			return
		}
		rawParams = enc
	}
	payload, err := json.Marshal(cdpWireMsg{
		ID:        id,
		SessionID: sessionID,
		Method:    method,
		Params:    rawParams,
	})
	if err != nil {
		return
	}
	b.writeMu.Lock()
	_ = websocket.Message.Send(b.ws, string(payload))
	b.writeMu.Unlock()
}

// Closed returns a channel closed as soon as the CDP connection or browser process terminates.
func (b *Browser) Closed() <-chan struct{} {
	return b.closedCh
}

// Close terminates the WebSocket connection and tree-kills the Chromium process group / JobObject.
func (b *Browser) Close() error {
	b.closeOnce.Do(func() {
		// Best-effort polite Browser.close nudge before closing WS & reaping process tree.
		if b.proc != nil {
			b.SendNoWait("", "Browser.close", nil)
		}
		close(b.closedCh)
		_ = b.ws.Close()
		b.pendMu.Lock()
		all := b.pending
		b.pending = make(map[uint64]chan cdpWireMsg)
		b.pendMu.Unlock()
		for _, ch := range all {
			ch <- cdpWireMsg{Error: &RPCError{Code: -32000, Message: "cdp closed"}}
		}
		if b.proc != nil {
			_ = b.proc.GracefulStop(150 * time.Millisecond)
		}
		if b.userDataDir != "" {
			reapDetachedProfileStragglers(b.userDataDir)
		}
	})
	return nil
}

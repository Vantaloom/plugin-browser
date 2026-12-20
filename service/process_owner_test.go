package service

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"connectrpc.com/connect"
	"golang.org/x/net/websocket"

	"vantaloom.dev/plugins/browser/cdp"
	resourcesv1 "vantaloom.dev/proto/gen/vantaloom/resources/v1"
)

// fakeCDP answers every CDP call with {} and records (session, method, params).
type fakeCDP struct {
	mu    sync.Mutex
	calls []string
}

func (f *fakeCDP) serve(ws *websocket.Conn) {
	for {
		var msg struct {
			ID        uint64          `json:"id"`
			SessionID string          `json:"sessionId"`
			Method    string          `json:"method"`
			Params    json.RawMessage `json:"params"`
		}
		if err := websocket.JSON.Receive(ws, &msg); err != nil {
			return
		}
		f.mu.Lock()
		f.calls = append(f.calls, msg.SessionID+" "+msg.Method+" "+string(msg.Params))
		f.mu.Unlock()
		_ = websocket.JSON.Send(ws, map[string]any{"id": msg.ID, "sessionId": msg.SessionID, "result": map[string]any{}})
	}
}

// L72: Chromium gives memory back over the plugin's CDP connection — a V8 GC in every live page and one critical
// memory-pressure signal to the browser; crashed pages are skipped; Chromium is never ended from the task manager.
func TestProcessOwnerReleasesChromiumMemoryOverCDP(t *testing.T) {
	h, err := NewHandler(context.Background(), Options{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	owner := NewProcessOwner(h)
	release := func() (*resourcesv1.ReleaseOwnedMemoryResponse, error) {
		res, err := owner.ReleaseOwnedMemory(context.Background(), connect.NewRequest(&resourcesv1.ReleaseOwnedMemoryRequest{GroupId: "chromium"}))
		if err != nil {
			return nil, err
		}
		return res.Msg, nil
	}

	// No engine yet: nothing listed, release says why.
	list, err := owner.ListOwnedProcesses(context.Background(), connect.NewRequest(&resourcesv1.ListOwnedProcessesRequest{}))
	if err != nil || len(list.Msg.GetGroups()) != 0 {
		t.Fatalf("no engine: %v %+v", err, list)
	}
	if _, err := release(); connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Fatalf("release without an engine: %v", err)
	}

	fake := &fakeCDP{}
	srv := httptest.NewServer(websocket.Handler(fake.serve))
	defer srv.Close()
	br, err := cdp.ConnectWS("ws" + strings.TrimPrefix(srv.URL, "http"))
	if err != nil {
		t.Fatal(err)
	}
	defer br.Close()
	h.mu.Lock()
	h.browser = br
	h.pages["p1"] = &pageSession{id: "p1", sessionID: "S1"}
	h.pages["p2"] = &pageSession{id: "p2", sessionID: "S2", crashed: true}
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		h.browser = nil
		delete(h.pages, "p1")
		delete(h.pages, "p2")
		h.mu.Unlock()
	}()

	res, err := release()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.GetDetail(), "1 page(s)") {
		t.Fatalf("detail %q", res.GetDetail())
	}
	fake.mu.Lock()
	calls := append([]string(nil), fake.calls...)
	fake.mu.Unlock()
	if len(calls) != 2 || calls[0] != "S1 HeapProfiler.collectGarbage " || !strings.HasPrefix(calls[1], " Memory.simulatePressureNotification") ||
		!strings.Contains(calls[1], `"critical"`) {
		t.Fatalf("CDP calls: %q", calls)
	}
	if _, err := owner.ReleaseOwnedMemory(context.Background(), connect.NewRequest(&resourcesv1.ReleaseOwnedMemoryRequest{GroupId: "other"})); connect.CodeOf(err) != connect.CodeNotFound {
		t.Fatalf("unknown group: %v", err)
	}
	if _, err := owner.EndOwnedProcessGroup(context.Background(), connect.NewRequest(&resourcesv1.EndOwnedProcessGroupRequest{GroupId: "chromium"})); connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Fatalf("end chromium: %v", err)
	}
}

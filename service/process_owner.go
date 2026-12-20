package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"connectrpc.com/connect"

	resourcesv1 "vantaloom.dev/proto/gen/vantaloom/resources/v1"
	"vantaloom.dev/proto/gen/vantaloom/resources/v1/resourcesv1connect"
)

// ProcessOwner is the `resources.processes.browser` provider (L72 task manager): the browser engine (Chromium) this
// plugin runs is one of Vantaloom's own process groups, and the plugin knows how to make it give memory back over its
// CDP connection. Chromium is not ended from the task manager (it serves every open page).
type ProcessOwner struct {
	resourcesv1connect.UnimplementedProcessOwnerServiceHandler
	h *Handler
}

func NewProcessOwner(h *Handler) *ProcessOwner { return &ProcessOwner{h: h} }

// chromiumGroupID is the browser engine's group (one per plugin).
const chromiumGroupID = "chromium"

// releaseCallTimeout bounds one CDP call of a memory release (a GC of a big page takes a moment).
const releaseCallTimeout = 5 * time.Second

func (o *ProcessOwner) ListOwnedProcesses(context.Context, *connect.Request[resourcesv1.ListOwnedProcessesRequest]) (*connect.Response[resourcesv1.ListOwnedProcessesResponse], error) {
	out := &resourcesv1.ListOwnedProcessesResponse{}
	o.h.mu.RLock()
	br := o.h.browser
	o.h.mu.RUnlock()
	if br == nil {
		return connect.NewResponse(out), nil
	}
	if pid := br.PID(); pid > 0 {
		out.Groups = append(out.Groups, &resourcesv1.OwnedProcessGroup{
			Id:      chromiumGroupID,
			Kind:    resourcesv1.ProcessGroupKind_PROCESS_GROUP_KIND_BROWSER,
			Label:   "Chromium",
			RootPid: int32(pid),
		})
	}
	return connect.NewResponse(out), nil
}

// ReleaseOwnedMemory makes Chromium give memory back: a V8 garbage collection in every live page
// (HeapProfiler.collectGarbage) and a critical memory-pressure signal to the whole browser
// (Memory.simulatePressureNotification: every process drops its caches the way it does when the system runs low).
// Pages are not discarded (that loses their state).
func (o *ProcessOwner) ReleaseOwnedMemory(ctx context.Context, req *connect.Request[resourcesv1.ReleaseOwnedMemoryRequest]) (*connect.Response[resourcesv1.ReleaseOwnedMemoryResponse], error) {
	if id := strings.TrimSpace(req.Msg.GetGroupId()); id != chromiumGroupID {
		return nil, connect.NewError(connect.CodeNotFound, fmt.Errorf("no process group %q", id))
	}
	o.h.mu.RLock()
	br := o.h.browser
	var sessions []string
	for _, ps := range o.h.pages {
		ps.mu.Lock()
		if ps.sessionID != "" && !ps.crashed {
			sessions = append(sessions, ps.sessionID)
		}
		ps.mu.Unlock()
	}
	o.h.mu.RUnlock()
	if br == nil {
		return nil, connect.NewError(connect.CodeFailedPrecondition, errors.New("the browser engine is not running"))
	}
	collected, failed := 0, 0
	var firstErr error
	for _, sid := range sessions {
		cctx, cancel := context.WithTimeout(ctx, releaseCallTimeout)
		err := br.Call(cctx, sid, "HeapProfiler.collectGarbage", nil, nil)
		cancel()
		if err != nil {
			failed++
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		collected++
	}
	cctx, cancel := context.WithTimeout(ctx, releaseCallTimeout)
	err := br.Call(cctx, "", "Memory.simulatePressureNotification", map[string]any{"level": "critical"}, nil)
	cancel()
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, fmt.Errorf("memory pressure signal: %w", err))
	}
	detail := fmt.Sprintf("garbage collected in %d page(s), memory pressure signalled", collected)
	if failed > 0 {
		detail += fmt.Sprintf("; %d page(s) failed: %v", failed, firstErr)
	}
	return connect.NewResponse(&resourcesv1.ReleaseOwnedMemoryResponse{Detail: detail}), nil
}

func (o *ProcessOwner) EndOwnedProcessGroup(context.Context, *connect.Request[resourcesv1.EndOwnedProcessGroupRequest]) (*connect.Response[resourcesv1.EndOwnedProcessGroupResponse], error) {
	return nil, connect.NewError(connect.CodeFailedPrecondition, errors.New("the browser engine serves every open page and is not ended from here"))
}

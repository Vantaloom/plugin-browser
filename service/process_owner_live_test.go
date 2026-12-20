package service

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"connectrpc.com/connect"

	resourcesv1 "vantaloom.dev/proto/gen/vantaloom/resources/v1"
	"vantaloom.dev/sdk/go/procstat"
)

// Measurement for the L72 spec (VTL_MEASURE=1; headless Chromium in a temp profile, like the other live tests): a page
// that allocated ~320 MiB and dropped it, then each candidate way of making Chromium give memory back — nothing (wait),
// a V8 GC in the page, a critical memory-pressure signal, and both (what ReleaseOwnedMemory does) — measured as the
// private memory of Chromium's whole process tree (the task manager's memory column).
func TestMeasureChromiumMemoryRelease(t *testing.T) {
	if os.Getenv("VTL_MEASURE") != "1" {
		t.Skip("set VTL_MEASURE=1 to measure")
	}
	agentTestPages["/heavy"] = [2]string{"Heavy", `<h1>Heavy</h1><script>
let junk = [];
for (let i = 0; i < 40; i++) { const a = new Float64Array(1 << 20); a.fill(i); junk.push(a); }
let objs = [];
for (let i = 0; i < 400000; i++) { objs.push({ i: i, s: 'x' + i }); }
junk = null; objs = null;
document.title = 'Heavy:done';
</script>`}
	defer delete(agentTestPages, "/heavy")
	x := startAgentToolsHarness(t, t.TempDir())
	x.ok("conv-m", "vantaloom_browser_open", map[string]any{"url": x.site.URL + "/heavy"})

	h := x.h
	h.mu.RLock()
	br := h.browser
	var sid string
	for _, ps := range h.pages {
		sid = ps.sessionID
	}
	h.mu.RUnlock()
	if br == nil || sid == "" {
		t.Fatal("no browser / page")
	}
	root := br.PID()
	s := procstat.New()
	measure := func() float64 {
		t.Helper()
		res, err := s.Sample(procstat.Request{Groups: []procstat.GroupSpec{{Key: "chromium", RootPID: root}}})
		if err != nil {
			t.Fatal(err)
		}
		m := res.Groups["chromium"].Usage.Memory
		if !m.OK {
			t.Fatalf("chromium memory: %s", m.Reason)
		}
		return m.Value
	}
	mib := func(v float64) string { return fmt.Sprintf("%.1f MiB", v/(1<<20)) }
	call := func(session, method string, params any) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := br.Call(ctx, session, method, params, nil); err != nil {
			t.Fatalf("%s: %v", method, err)
		}
	}
	reload := func() {
		call(sid, "Page.reload", map[string]any{"ignoreCache": true})
		time.Sleep(3 * time.Second)
	}
	stage := func(name string, act func()) {
		before := measure()
		began := time.Now()
		act()
		took := time.Since(began)
		time.Sleep(300 * time.Millisecond)
		after := measure()
		time.Sleep(1700 * time.Millisecond)
		later := measure()
		t.Logf("%-26s %s → %s after 300 ms (%+.1f MiB), %s after 2 s (%+.1f MiB); the call took %v",
			name, mib(before), mib(after), (after-before)/(1<<20), mib(later), (later-before)/(1<<20), took.Round(time.Millisecond))
	}

	time.Sleep(3 * time.Second)
	stage("wait (no action)", func() {})
	stage("HeapProfiler.collectGarbage", func() { call(sid, "HeapProfiler.collectGarbage", nil) })
	reload()
	stage("memory pressure (critical)", func() {
		call("", "Memory.simulatePressureNotification", map[string]any{"level": "critical"})
	})
	reload()
	owner := NewProcessOwner(h)
	stage("both (ReleaseOwnedMemory)", func() {
		if _, err := owner.ReleaseOwnedMemory(context.Background(), connect.NewRequest(&resourcesv1.ReleaseOwnedMemoryRequest{GroupId: "chromium"})); err != nil {
			t.Fatal(err)
		}
	})
}

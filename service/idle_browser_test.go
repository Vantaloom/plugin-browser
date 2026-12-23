package service

import (
	"context"
	"testing"
	"time"

	browserv1 "vantaloom.dev/proto/gen/vantaloom/plugins/browser/v1"
)

// The plugin is awake most of the time, for the conversations it follows. That alone must not cost the user a browser.
func TestNoBrowserRunsWithoutAPage(t *testing.T) {
	h, err := NewHandler(t.Context(), Options{DataDir: t.TempDir(), IdleShutdownTime: 200 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	phase := func() browserv1.BrowserKernelPhase {
		h.mu.RLock()
		defer h.mu.RUnlock()
		return h.kernelInfo.GetPhase()
	}
	for end := time.Now().Add(12 * time.Second); phase() != browserv1.BrowserKernelPhase_BROWSER_KERNEL_PHASE_READY; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Skip("no browser on this machine")
		}
	}
	time.Sleep(500 * time.Millisecond)
	if pid := h.BrowserPID(); pid != 0 {
		t.Fatalf("a browser (%d) runs that nobody asked for", pid)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	br, err := h.ensureBrowserRunning(ctx)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-br.Closed():
	case <-time.After(15 * time.Second):
		t.Fatal("the page it was started for never came, and it goes on")
	}
}

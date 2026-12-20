// Package cdp implements a concurrency-safe Chrome DevTools Protocol (CDP) browser launcher
// and flat-session multiplexed WebSocket client using `sdk/go/proc` (Windows JobObject / Unix process group).
package cdp

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/net/websocket"

	"vantaloom.dev/plugins/browser/locator"
	"vantaloom.dev/sdk/go/proc"
)

// LaunchOptions configures a headless Chromium instance.
type LaunchOptions struct {
	Executable   string
	UserDataDir  string
	DownloadDir  string
	ExtraFlags   []string
	ForceSandbox *bool
}

// Browser manages a running Chromium OS process and its multiplexed CDP WebSocket connection.
type Browser struct {
	proc           *proc.ManagedProcess
	userDataDir    string
	ws             *websocket.Conn
	wsURL          string
	cleanUserAgent string
	writeMu        sync.Mutex
	nextID         atomic.Uint64
	pendMu         sync.Mutex
	pending        map[uint64]chan cdpWireMsg
	eventCh        chan Event
	subMu          sync.RWMutex
	nextSubID      uint64
	subs           map[uint64]func(Event)
	closedCh       chan struct{}
	closeOnce      sync.Once
	procExited     atomic.Bool
}

func cleanStaleSingletonLocks(userDataDir string) {
	for _, name := range []string{"SingletonLock", "SingletonCookie", "SingletonSocket", "DevToolsActivePort"} {
		_ = os.Remove(filepath.Join(userDataDir, name))
	}
}

func buildChromiumArgs(userDataDir string, noSandbox bool, extra []string) []string {
	args := []string{
		"--headless=new",
		// One view pixel = one device pixel: each page is then rendered at its own screen's density by emulation
		// (service/device_metrics.go), whatever screen the browser process thinks it is on.
		"--force-device-scale-factor=1",
		"--window-size=1920,1200",
		"--remote-debugging-port=0",
		"--remote-debugging-address=127.0.0.1",
		"--remote-allow-origins=http://127.0.0.1",
		"--user-data-dir=" + userDataDir,
		"--no-first-run",
		"--no-default-browser-check",
		"--disable-background-timer-throttling",
		"--disable-backgrounding-occluded-windows",
		"--disable-renderer-backgrounding",
		"--disable-popup-blocking",
		"--disable-infobars",
		"--disable-blink-features=AutomationControlled",
		"--autoplay-policy=user-gesture-required",
		"--lang=zh-CN",
		"--disable-sync",
		"--disable-default-apps",
		"--disable-extensions",
		"--disable-component-update",
		"--mute-audio",
		"--force-color-profile=srgb",
		"about:blank",
	}
	switch runtime.GOOS {
	case "darwin":
		args = append([]string{
			"--use-mock-keychain",
			"--password-store=basic",
		}, args...)
	case "linux":
		args = append([]string{
			"--disable-dev-shm-usage",
			"--password-store=basic",
		}, args...)
	}
	if noSandbox {
		args = append([]string{"--no-sandbox", "--disable-setuid-sandbox"}, args...)
	}
	if len(extra) > 0 {
		args = append(extra, args...)
	}
	return args
}

// Launch starts headless Chromium and connects to its DevTools WebSocket endpoint.
// It never silently retries with `--no-sandbox`; if Chromium cannot start with the configured
// sandbox policy, Launch fails fast and returns the startup error.
func Launch(ctx context.Context, opts LaunchOptions) (*Browser, error) {
	if err := os.MkdirAll(opts.UserDataDir, 0o700); err != nil {
		return nil, err
	}
	cleanStaleSingletonLocks(opts.UserDataDir)

	noSandbox := false
	if opts.ForceSandbox != nil {
		noSandbox = !*opts.ForceSandbox
	}

	return launchOnce(ctx, opts, noSandbox)
}

type syncStderrCapture struct {
	mu    sync.Mutex
	buf   bytes.Buffer
	wsURL string
	ready chan struct{}
	once  sync.Once
}

func newStderrCapture() *syncStderrCapture {
	return &syncStderrCapture{ready: make(chan struct{})}
}

func (c *syncStderrCapture) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.buf.Len() < 128*1024 {
		c.buf.Write(p)
	}
	if c.wsURL == "" {
		text := c.buf.String()
		if idx := strings.Index(text, "DevTools listening on ws://"); idx >= 0 {
			rest := text[idx+len("DevTools listening on "):]
			if nl := strings.IndexAny(rest, "\r\n"); nl >= 0 {
				c.wsURL = strings.TrimSpace(rest[:nl])
				c.once.Do(func() { close(c.ready) })
			}
		}
	}
	return len(p), nil
}

func (c *syncStderrCapture) String() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.buf.String()
}

func (c *syncStderrCapture) WSURL() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.wsURL
}

func readActivePortWS(userDataDir string) string {
	raw, err := os.ReadFile(filepath.Join(userDataDir, "DevToolsActivePort"))
	if err != nil {
		return ""
	}
	sc := bufio.NewScanner(bytes.NewReader(raw))
	if !sc.Scan() {
		return ""
	}
	port := strings.TrimSpace(sc.Text())
	if port == "" || port == "0" {
		return ""
	}
	path := "/devtools/browser"
	if sc.Scan() {
		p := strings.TrimSpace(sc.Text())
		if p != "" {
			path = p
		}
	}
	return fmt.Sprintf("ws://127.0.0.1:%s%s", port, path)
}

func launchOnce(ctx context.Context, opts LaunchOptions, noSandbox bool) (*Browser, error) {
	stderrCap := newStderrCapture()
	args := buildChromiumArgs(opts.UserDataDir, noSandbox, opts.ExtraFlags)

	// Use background context tied to Browser.Close() rather than caller's short RPC ctx.
	mp, err := proc.Start(context.Background(), proc.Spec{
		Path:   opts.Executable,
		Args:   args,
		Dir:    opts.UserDataDir,
		Env:    os.Environ(),
		Stdout: io.Discard,
		Stderr: stderrCap,
	})
	if err != nil {
		return nil, fmt.Errorf("launch browser %q: %w", opts.Executable, err)
	}

	waitCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	var wsURL string
	ticker := time.NewTicker(40 * time.Millisecond)
	defer ticker.Stop()

	for wsURL == "" {
		select {
		case <-stderrCap.ready:
			wsURL = stderrCap.WSURL()
		case <-mp.Done():
			_ = mp.KillTree()
			errOut := stderrCap.String()
			if runtime.GOOS == "linux" {
				if mErr := locator.ParseMissingLibsOutput(errOut); mErr != nil {
					return nil, mErr
				}
			}
			return nil, fmt.Errorf("browser exited during startup: %v (%s)", mp.Wait(), truncateStr(errOut, 400))
		case <-ticker.C:
			if cand := stderrCap.WSURL(); cand != "" {
				wsURL = cand
			} else if cand := readActivePortWS(opts.UserDataDir); cand != "" {
				wsURL = cand
			}
		case <-waitCtx.Done():
			_ = mp.KillTree()
			return nil, fmt.Errorf("timed out waiting for DevTools WebSocket (%s)", truncateStr(stderrCap.String(), 300))
		}
	}

	wsCfg, err := websocket.NewConfig(wsURL, "http://127.0.0.1")
	if err != nil {
		_ = mp.KillTree()
		return nil, err
	}

	var wsConn *websocket.Conn
	var dialErr error
	for range 25 {
		wsConn, dialErr = websocket.DialConfig(wsCfg)
		if dialErr == nil {
			wsConn.MaxPayloadBytes = 32 * 1024 * 1024
			break
		}
		select {
		case <-mp.Done():
			_ = mp.KillTree()
			return nil, fmt.Errorf("browser exited before WS connect: %s", truncateStr(stderrCap.String(), 300))
		case <-time.After(40 * time.Millisecond):
		}
	}
	if dialErr != nil {
		_ = mp.KillTree()
		return nil, fmt.Errorf("dial cdp websocket %s: %w", wsURL, dialErr)
	}

	b := newBrowserFromConn(wsConn, wsURL, mp, opts.UserDataDir)

	if opts.DownloadDir != "" {
		_ = os.MkdirAll(opts.DownloadDir, 0o755)
		_ = b.Call(ctx, "", "Browser.setDownloadBehavior", map[string]any{
			"behavior":      "allow",
			"downloadPath":  opts.DownloadDir,
			"eventsEnabled": true,
		}, nil)
	}
	_ = b.Call(ctx, "", "Target.setDiscoverTargets", map[string]any{"discover": true}, nil)

	var verRes struct {
		UserAgent string `json:"userAgent"`
	}
	if b.Call(ctx, "", "Browser.getVersion", nil, &verRes) == nil && verRes.UserAgent != "" {
		ua := strings.ReplaceAll(verRes.UserAgent, "HeadlessChrome/", "Chrome/")
		ua = strings.ReplaceAll(ua, "HeadlessEdg/", "Edg/")
		ua = strings.ReplaceAll(ua, "Headless", "")
		b.cleanUserAgent = ua
	}

	return b, nil
}

// CleanUserAgent returns the browser's native User-Agent with "Headless" markers removed so standard sites
// do not hang or reject requests on WAF HeadlessChrome checks.
func (b *Browser) CleanUserAgent() string {
	return b.cleanUserAgent
}

// PID returns the OS process ID of the root Chromium process.
func (b *Browser) PID() int {
	if b.proc == nil {
		return 0
	}
	return b.proc.PID()
}

func truncateStr(s string, max int) string {
	s = strings.TrimSpace(s)
	if len(s) <= max {
		return s
	}
	return s[:max] + "..."
}

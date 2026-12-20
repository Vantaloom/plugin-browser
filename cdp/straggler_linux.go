//go:build linux

package cdp

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"time"
)

// reapDetachedProfileStragglers scans `/proc/<pid>/cmdline` in pure Go (zero external `/usr/bin/pkill`
// dependency and zero regex-injection risk) to terminate any detached `chrome_crashpad_handler` still
// holding `--user-data-dir=<userDataDir>`.
func reapDetachedProfileStragglers(userDataDir string) {
	if len(userDataDir) <= 12 {
		return
	}
	selfPID := os.Getpid()
	exactArg := []byte("--user-data-dir=" + userDataDir)
	deadline := time.Now().Add(400 * time.Millisecond)

	for time.Now().Before(deadline) {
		entries, err := os.ReadDir("/proc")
		if err != nil {
			return
		}
		foundAny := false
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			pid, pErr := strconv.Atoi(e.Name())
			if pErr != nil || pid <= 1 || pid == selfPID {
				continue
			}
			raw, rErr := os.ReadFile(filepath.Join("/proc", e.Name(), "cmdline"))
			if rErr != nil || len(raw) == 0 {
				continue
			}
			for _, arg := range bytes.Split(raw, []byte{0}) {
				if bytes.Equal(arg, exactArg) {
					foundAny = true
					_ = syscall.Kill(pid, syscall.SIGKILL)
					break
				}
			}
		}
		if !foundAny {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
}

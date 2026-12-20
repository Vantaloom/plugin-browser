//go:build !windows && !linux

package cdp

import (
	"os"
	"path/filepath"
	"time"
)

func reapDetachedProfileStragglers(userDataDir string) {
	if len(userDataDir) <= 12 {
		return
	}
	lockPath := filepath.Join(userDataDir, "SingletonLock")
	deadline := time.Now().Add(200 * time.Millisecond)
	for time.Now().Before(deadline) {
		if _, err := os.Lstat(lockPath); os.IsNotExist(err) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
}

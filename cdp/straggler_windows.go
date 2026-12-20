//go:build windows

package cdp

func reapDetachedProfileStragglers(_ string) {
	// Windows JobObject (`JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE`) reaps the entire process tree atomically in kernel space.
}

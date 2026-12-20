package locator

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"vantaloom.dev/sdk/go/proc"
)

// MissingLibsError indicates that a Chromium binary exists on Linux, but dynamic libraries are missing.
type MissingLibsError struct {
	Libraries []string
	Command   string
}

func (e *MissingLibsError) Error() string {
	return fmt.Sprintf("missing shared libraries: %s", strings.Join(e.Libraries, ", "))
}

// DiagnoseLinuxBinary runs `ldd` on Linux to detect missing `.so` shared libraries before/after Chromium launch.
func DiagnoseLinuxBinary(ctx context.Context, binPath string) *MissingLibsError {
	if runtime.GOOS != "linux" {
		return nil
	}
	lddPath, err := exec.LookPath("ldd")
	if err != nil {
		return nil
	}
	pCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var out bytes.Buffer
	mp, err := proc.Start(pCtx, proc.Spec{
		Path:   lddPath,
		Args:   []string{binPath},
		Stdout: &out,
		Stderr: &out,
		Env:    append(os.Environ(), "LC_ALL=C"),
	})
	if err != nil {
		return nil
	}
	_ = mp.Wait()
	return ParseMissingLibsOutput(out.String())
}

// ParseMissingLibsOutput parses `ldd` or loader stderr for missing `.so` libraries and builds an install command.
func ParseMissingLibsOutput(output string) *MissingLibsError {
	seen := make(map[string]struct{})
	var libs []string
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		if strings.Contains(line, "=> not found") {
			parts := strings.Fields(line)
			if len(parts) > 0 {
				lib := parts[0]
				if _, ok := seen[lib]; !ok {
					seen[lib] = struct{}{}
					libs = append(libs, lib)
				}
			}
		} else if idx := strings.Index(line, "error while loading shared libraries:"); idx >= 0 {
			rest := strings.TrimSpace(line[idx+len("error while loading shared libraries:"):])
			if colon := strings.IndexByte(rest, ':'); colon > 0 {
				lib := strings.TrimSpace(rest[:colon])
				if _, ok := seen[lib]; !ok {
					seen[lib] = struct{}{}
					libs = append(libs, lib)
				}
			}
		}
	}
	if len(libs) == 0 {
		return nil
	}
	return &MissingLibsError{
		Libraries: libs,
		Command:   buildLinuxInstallCommand(libs),
	}
}

func buildLinuxInstallCommand(libs []string) string {
	aptMap := map[string]string{
		"libnss3.so":             "libnss3",
		"libnspr4.so":            "libnspr4",
		"libatk-1.0.so.0":        "libatk1.0-0",
		"libatk-bridge-2.0.so.0": "libatk-bridge2.0-0",
		"libcups.so.2":           "libcups2",
		"libdrm.so.2":            "libdrm2",
		"libxkbcommon.so.0":      "libxkbcommon0",
		"libXcomposite.so.1":     "libxcomposite1",
		"libXdamage.so.1":        "libxdamage1",
		"libXfixes.so.3":         "libxfixes3",
		"libXrandr.so.2":         "libxrandr2",
		"libgbm.so.1":            "libgbm1",
		"libpango-1.0.so.0":      "libpango-1.0-0",
		"libcairo.so.2":          "libcairo2",
		"libasound.so.2":         "libasound2t64",
	}
	if _, err := exec.LookPath("apt-get"); err == nil {
		pkgSeen := make(map[string]struct{})
		var pkgs []string
		for _, lib := range libs {
			pkg := aptMap[lib]
			if pkg == "" {
				pkg = strings.Split(lib, ".so")[0]
			}
			if _, ok := pkgSeen[pkg]; !ok {
				pkgSeen[pkg] = struct{}{}
				pkgs = append(pkgs, pkg)
			}
		}
		return "sudo apt-get update && sudo apt-get install -y " + strings.Join(pkgs, " ")
	}
	if _, err := exec.LookPath("dnf"); err == nil {
		return "sudo dnf install -y nss atk at-spi2-atk cups-libs libdrm libxkbcommon libXcomposite libXdamage libXrandr mesa-libgbm pango alsa-lib"
	}
	if _, err := exec.LookPath("pacman"); err == nil {
		return "sudo pacman -S --needed nss atk at-spi2-core libcups libdrm libxkbcommon libxcomposite libxdamage libxrandr mesa pango alsa-lib"
	}
	return "sudo apt-get install -y libnss3 libatk-bridge2.0-0 libgbm1 libasound2t64"
}

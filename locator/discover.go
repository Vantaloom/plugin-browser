// Package locator discovers or downloads a Chromium-family browser across Windows, macOS, and Linux,
// including Linux missing shared-library (`ldd`) diagnostics and Chrome-for-Testing streaming downloads.
package locator

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"time"

	browserv1 "vantaloom.dev/proto/gen/vantaloom/plugins/browser/v1"
	"vantaloom.dev/sdk/go/proc"
)

// ResolvedKernel describes a runnable Chromium-family binary on this machine.
type ResolvedKernel struct {
	Executable string
	Product    string
	Version    string
	Source     browserv1.BrowserKernelSource
}

var (
	versionRe     = regexp.MustCompile(`\b(\d{2,4}\.\d+\.\d+\.\d+)\b`)
	exactVerDirRe = regexp.MustCompile(`^\d{2,4}\.\d+\.\d+\.\d+$`)
)

type candidateSpec struct {
	product string
	paths   []string
	bins    []string
}

// Discover searches Tier 1 (custom / env), Tier 2 (system installed Chrome/Edge/Chromium/Brave),
// and Tier 3 cached (`<dataDir>/browser/kernels/...`) without triggering network downloads.
func Discover(ctx context.Context, dataDir string, customPath string) (*ResolvedKernel, error) {
	if customPath == "" {
		customPath = strings.TrimSpace(os.Getenv("VTL_BROWSER_EXECUTABLE"))
	}
	if customPath != "" {
		if st, err := os.Stat(customPath); err == nil && !st.IsDir() {
			if runtime.GOOS == "linux" {
				if mErr := DiagnoseLinuxBinary(ctx, customPath); mErr != nil {
					return nil, mErr
				}
			}
			prod, ver := inspectBinaryProductVersion(ctx, customPath, "Custom Chromium")
			return &ResolvedKernel{
				Executable: customPath,
				Product:    prod,
				Version:    ver,
				Source:     browserv1.BrowserKernelSource_BROWSER_KERNEL_SOURCE_CUSTOM,
			}, nil
		}
		return nil, fmt.Errorf("指定的浏览器路径不存在: %s", customPath)
	}

	var firstMissingLibs *MissingLibsError
	for _, cand := range systemCandidates() {
		for _, p := range cand.paths {
			if p == "" {
				continue
			}
			if st, err := os.Stat(p); err == nil && !st.IsDir() {
				if runtime.GOOS == "linux" {
					if mErr := DiagnoseLinuxBinary(ctx, p); mErr != nil {
						if firstMissingLibs == nil {
							firstMissingLibs = mErr
						}
						continue
					}
				}
				prod, ver := inspectBinaryProductVersion(ctx, p, cand.product)
				return &ResolvedKernel{
					Executable: p,
					Product:    prod,
					Version:    ver,
					Source:     browserv1.BrowserKernelSource_BROWSER_KERNEL_SOURCE_SYSTEM,
				}, nil
			}
		}
		for _, b := range cand.bins {
			found, err := exec.LookPath(b)
			if err != nil || found == "" {
				continue
			}
			if runtime.GOOS == "linux" {
				if mErr := DiagnoseLinuxBinary(ctx, found); mErr != nil {
					if firstMissingLibs == nil {
						firstMissingLibs = mErr
					}
					continue
				}
			}
			prod, ver := inspectBinaryProductVersion(ctx, found, cand.product)
			return &ResolvedKernel{
				Executable: found,
				Product:    prod,
				Version:    ver,
				Source:     browserv1.BrowserKernelSource_BROWSER_KERNEL_SOURCE_SYSTEM,
			}, nil
		}
	}

	// Check already-downloaded Chrome for Testing under `<dataDir>/browser/kernels`.
	if cached, err := findDownloadedCfT(ctx, dataDir); err == nil && cached != nil {
		if runtime.GOOS == "linux" {
			if mErr := DiagnoseLinuxBinary(ctx, cached.Executable); mErr != nil {
				return nil, mErr
			}
		}
		return cached, nil
	}

	if firstMissingLibs != nil {
		return nil, firstMissingLibs
	}
	return nil, nil
}

func systemCandidates() []candidateSpec {
	home, _ := os.UserHomeDir()
	switch runtime.GOOS {
	case "windows":
		pf := os.Getenv("ProgramFiles")
		pf86 := os.Getenv("ProgramFiles(x86)")
		localApp := os.Getenv("LOCALAPPDATA")
		return []candidateSpec{
			{
				product: "Microsoft Edge",
				paths: []string{
					filepath.Join(pf86, "Microsoft", "Edge", "Application", "msedge.exe"),
					filepath.Join(pf, "Microsoft", "Edge", "Application", "msedge.exe"),
					filepath.Join(localApp, "Microsoft", "Edge", "Application", "msedge.exe"),
				},
				bins: []string{"msedge.exe"},
			},
			{
				product: "Google Chrome",
				paths: []string{
					filepath.Join(pf, "Google", "Chrome", "Application", "chrome.exe"),
					filepath.Join(pf86, "Google", "Chrome", "Application", "chrome.exe"),
					filepath.Join(localApp, "Google", "Chrome", "Application", "chrome.exe"),
				},
				bins: []string{"chrome.exe"},
			},
			{
				product: "Brave",
				paths: []string{
					filepath.Join(pf, "BraveSoftware", "Brave-Browser", "Application", "brave.exe"),
					filepath.Join(localApp, "BraveSoftware", "Brave-Browser", "Application", "brave.exe"),
				},
			},
			{
				product: "Chromium",
				paths: []string{
					filepath.Join(pf, "Chromium", "Application", "chrome.exe"),
					filepath.Join(localApp, "Chromium", "Application", "chrome.exe"),
				},
			},
		}
	case "darwin":
		var pwPaths []string
		if home != "" {
			matches, _ := filepath.Glob(filepath.Join(home, "Library", "Caches", "ms-playwright", "chromium-*", "chrome-mac*", "Google Chrome for Testing.app", "Contents", "MacOS", "Google Chrome for Testing"))
			sort.Sort(sort.Reverse(sort.StringSlice(matches)))
			pwPaths = append(pwPaths, matches...)
		}
		return []candidateSpec{
			{
				product: "Google Chrome",
				paths: []string{
					"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
					filepath.Join(home, "Applications", "Google Chrome.app", "Contents", "MacOS", "Google Chrome"),
				},
			},
			{
				product: "Microsoft Edge",
				paths: []string{
					"/Applications/Microsoft Edge.app/Contents/MacOS/Microsoft Edge",
					filepath.Join(home, "Applications", "Microsoft Edge.app", "Contents", "MacOS", "Microsoft Edge"),
				},
			},
			{
				product: "Brave",
				paths: []string{
					"/Applications/Brave Browser.app/Contents/MacOS/Brave Browser",
					filepath.Join(home, "Applications", "Brave Browser.app", "Contents", "MacOS", "Brave Browser"),
				},
			},
			{
				product: "Chromium",
				paths: append([]string{
					"/Applications/Chromium.app/Contents/MacOS/Chromium",
					"/Applications/Google Chrome for Testing.app/Contents/MacOS/Google Chrome for Testing",
					"/opt/homebrew/bin/chromium",
					"/usr/local/bin/chromium",
				}, pwPaths...),
				bins: []string{"google-chrome", "chromium"},
			},
		}
	default: // linux
		var cachePaths []string
		if home != "" {
			for _, pat := range []string{
				filepath.Join(home, ".cache", "ms-playwright", "chromium-*", "chrome-linux*", "chrome"),
				filepath.Join(home, ".cache", "puppeteer", "chrome", "*", "chrome-linux64", "chrome"),
			} {
				matches, _ := filepath.Glob(pat)
				sort.Sort(sort.Reverse(sort.StringSlice(matches)))
				cachePaths = append(cachePaths, matches...)
			}
		}
		return []candidateSpec{
			{
				product: "Google Chrome",
				paths: []string{
					"/usr/bin/google-chrome-stable",
					"/usr/bin/google-chrome",
					"/opt/google/chrome/chrome",
				},
				bins: []string{"google-chrome-stable", "google-chrome"},
			},
			{
				product: "Microsoft Edge",
				paths: []string{
					"/usr/bin/microsoft-edge-stable",
					"/usr/bin/microsoft-edge",
					"/opt/microsoft/msedge/msedge",
				},
				bins: []string{"microsoft-edge-stable", "microsoft-edge"},
			},
			{
				product: "Chromium",
				paths: append([]string{
					"/usr/bin/chromium",
					"/usr/bin/chromium-browser",
					"/usr/lib/chromium/chromium",
					"/usr/lib/chromium-browser/chromium-browser",
				}, cachePaths...),
				bins: []string{"chromium", "chromium-browser"},
			},
			{
				product: "Brave",
				paths:   []string{"/usr/bin/brave-browser"},
				bins:    []string{"brave-browser"},
			},
		}
	}
}

func inspectBinaryProductVersion(ctx context.Context, binPath string, fallbackProduct string) (string, string) {
	// On Windows, `Application/<version>/` or `<version>.manifest` sits next to `msedge.exe` / `chrome.exe`.
	// Reading filesystem metadata avoids spawning `chrome.exe --version` (which on Windows can delegate to an open UI instance).
	if runtime.GOOS == "windows" {
		dir := filepath.Dir(binPath)
		entries, err := os.ReadDir(dir)
		if err == nil {
			var best string
			for _, e := range entries {
				name := e.Name()
				if e.IsDir() && exactVerDirRe.MatchString(name) {
					if name > best {
						best = name
					}
					continue
				}
				if !e.IsDir() && strings.HasSuffix(strings.ToLower(name), ".manifest") {
					stem := name[:len(name)-len(".manifest")]
					if exactVerDirRe.MatchString(stem) && stem > best {
						best = stem
					}
				}
			}
			if best != "" {
				return fallbackProduct, best
			}
		}
		parentBase := filepath.Base(filepath.Dir(dir))
		if exactVerDirRe.MatchString(parentBase) {
			return fallbackProduct, parentBase
		}
		return fallbackProduct, ""
	}

	// On macOS, check `../Info.plist` first for zero-spawn instant version lookup.
	if runtime.GOOS == "darwin" {
		plistPath := filepath.Clean(filepath.Join(filepath.Dir(binPath), "..", "Info.plist"))
		if raw, err := os.ReadFile(plistPath); err == nil {
			if m := versionRe.FindSubmatch(raw); len(m) > 1 {
				return fallbackProduct, string(m[1])
			}
		}
	}

	pCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var out bytes.Buffer
	mp, err := proc.Start(pCtx, proc.Spec{
		Path:   binPath,
		Args:   []string{"--version"},
		Stdout: &out,
		Stderr: &out,
		Env:    os.Environ(),
	})
	if err == nil {
		_ = mp.Wait()
		txt := strings.TrimSpace(out.String())
		if m := versionRe.FindStringSubmatch(txt); len(m) > 1 {
			prod := strings.TrimSpace(strings.TrimSuffix(txt[:strings.Index(txt, m[1])], " "))
			if prod == "" {
				prod = fallbackProduct
			}
			return prod, m[1]
		}
	}
	return fallbackProduct, ""
}

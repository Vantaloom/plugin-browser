package locator

import (
	"archive/zip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	browserv1 "vantaloom.dev/proto/gen/vantaloom/plugins/browser/v1"
)

// DownloadProgress reports real-time byte progress while fetching Chrome for Testing.
type DownloadProgress struct {
	Product        string
	Version        string
	SourceLabel    string
	ReceivedBytes  uint64
	TotalBytes     uint64
	BytesPerSecond uint64
}

var cftKnownGoodMetadataURL = "https://googlechromelabs.github.io/chrome-for-testing/last-known-good-versions-with-downloads.json"

func cftPlatformID() (string, string, error) {
	switch runtime.GOOS {
	case "windows":
		if runtime.GOARCH == "386" {
			return "win32", filepath.Join("chrome-win32", "chrome.exe"), nil
		}
		return "win64", filepath.Join("chrome-win64", "chrome.exe"), nil
	case "darwin":
		if runtime.GOARCH == "arm64" {
			return "mac-arm64", filepath.Join("chrome-mac-arm64", "Google Chrome for Testing.app", "Contents", "MacOS", "Google Chrome for Testing"), nil
		}
		return "mac-x64", filepath.Join("chrome-mac-x64", "Google Chrome for Testing.app", "Contents", "MacOS", "Google Chrome for Testing"), nil
	case "linux":
		if runtime.GOARCH == "amd64" {
			return "linux64", filepath.Join("chrome-linux64", "chrome"), nil
		}
		return "", "", fmt.Errorf("Chrome for Testing 暂未提供 linux/%s 官方预编译包，请使用系统包管理器安装 chromium", runtime.GOARCH)
	default:
		return "", "", fmt.Errorf("unsupported OS: %s", runtime.GOOS)
	}
}

func browserKernelsDir(dataDir string) string {
	if envDir := strings.TrimSpace(os.Getenv("VTL_BROWSER_KERNELS_DIR")); envDir != "" {
		return envDir
	}
	return filepath.Join(dataDir, "browser", "kernels")
}

func findDownloadedCfT(ctx context.Context, dataDir string) (*ResolvedKernel, error) {
	_, relBin, err := cftPlatformID()
	if err != nil {
		return nil, err
	}
	root := browserKernelsDir(dataDir)
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	var versions []string
	for _, e := range entries {
		if e.IsDir() {
			versions = append(versions, e.Name())
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(versions)))
	for _, ver := range versions {
		exe := filepath.Join(root, ver, relBin)
		if st, sErr := os.Stat(exe); sErr == nil && !st.IsDir() {
			_, resolvedVer := inspectBinaryProductVersion(ctx, exe, "Chrome for Testing")
			if resolvedVer == "" {
				resolvedVer = ver
			}
			return &ResolvedKernel{
				Executable: exe,
				Product:    "Chrome for Testing",
				Version:    resolvedVer,
				Source:     browserv1.BrowserKernelSource_BROWSER_KERNEL_SOURCE_DOWNLOADED,
			}, nil
		}
	}
	return nil, nil
}

type cftKnownGood struct {
	Channels struct {
		Stable struct {
			Version   string `json:"version"`
			Downloads struct {
				Chrome []struct {
					Platform string `json:"platform"`
					URL      string `json:"url"`
				} `json:"chrome"`
			} `json:"downloads"`
		} `json:"Stable"`
	} `json:"channels"`
}

func validateOfficialCfTDownloadURL(rawURL string) error {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return fmt.Errorf("invalid Chrome for Testing download URL: %w", err)
	}
	if !strings.EqualFold(u.Scheme, "https") {
		return fmt.Errorf("unverified non-HTTPS Chrome for Testing download URL: %s", rawURL)
	}
	host := strings.ToLower(u.Hostname())
	if host != "storage.googleapis.com" && host != "edgedl.me.gvt1.com" {
		return fmt.Errorf("unverified Chrome for Testing download host %q", host)
	}
	return nil
}

// DownloadOptions injects proxy-aware HTTP and unified download manager callbacks.
type DownloadOptions struct {
	MetadataClient *http.Client
	DownloadFile   func(ctx context.Context, urlStr, dstPath string, report func(rec, tot, speed uint64)) error
}

// DownloadChromeForTesting downloads and extracts Chrome for Testing from official Google HTTPS endpoints
// into `<dataDir>/browser/kernels/<ver>/`. Unverified mirrors and fabricated version fallbacks are prohibited.
func DownloadChromeForTesting(ctx context.Context, dataDir string, onProgress func(DownloadProgress)) (*ResolvedKernel, error) {
	return DownloadChromeForTestingWithOptions(ctx, dataDir, DownloadOptions{}, onProgress)
}

func DownloadChromeForTestingWithOptions(ctx context.Context, dataDir string, opts DownloadOptions, onProgress func(DownloadProgress)) (*ResolvedKernel, error) {
	plat, relBin, err := cftPlatformID()
	if err != nil {
		return nil, err
	}

	metaClient := opts.MetadataClient
	if metaClient == nil {
		metaClient = &http.Client{Timeout: 10 * time.Second}
	}
	metaReq, err := http.NewRequestWithContext(ctx, http.MethodGet, cftKnownGoodMetadataURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := metaClient.Do(metaReq)
	if err != nil {
		return nil, fmt.Errorf("fetch Chrome for Testing metadata: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fetch Chrome for Testing metadata: HTTP %d", resp.StatusCode)
	}

	var kg cftKnownGood
	if err := json.NewDecoder(resp.Body).Decode(&kg); err != nil {
		return nil, fmt.Errorf("decode Chrome for Testing metadata: %w", err)
	}
	version := strings.TrimSpace(kg.Channels.Stable.Version)
	if version == "" || !exactVerDirRe.MatchString(version) {
		return nil, fmt.Errorf("invalid Chrome for Testing stable version %q", version)
	}

	var officialURL string
	for _, d := range kg.Channels.Stable.Downloads.Chrome {
		if d.Platform == plat {
			officialURL = strings.TrimSpace(d.URL)
			break
		}
	}
	if officialURL == "" {
		return nil, fmt.Errorf("no official Chrome for Testing download found for platform %s", plat)
	}
	if err := validateOfficialCfTDownloadURL(officialURL); err != nil {
		return nil, err
	}

	dlDir := browserKernelsDir(dataDir)
	if err := os.MkdirAll(dlDir, 0o755); err != nil {
		return nil, err
	}
	tmpZip := filepath.Join(dlDir, fmt.Sprintf(".cft-%s-%d.zip.part", version, time.Now().UnixNano()))
	defer func() { _ = os.Remove(tmpZip) }()

	const sourceLabel = "Google Chrome Official"
	dlFn := opts.DownloadFile
	if dlFn == nil {
		dlFn = downloadFileWithProgress
	}
	if err := dlFn(ctx, officialURL, tmpZip, func(rec, tot, speed uint64) {
		if onProgress != nil {
			onProgress(DownloadProgress{
				Product:        "Chrome for Testing",
				Version:        version,
				SourceLabel:    sourceLabel,
				ReceivedBytes:  rec,
				TotalBytes:     tot,
				BytesPerSecond: speed,
			})
		}
	}); err != nil {
		return nil, err
	}

	destDir := filepath.Join(dlDir, version)
	if err := extractZipSafe(tmpZip, destDir); err != nil {
		return nil, err
	}
	exe := filepath.Join(destDir, relBin)
	if runtime.GOOS != "windows" {
		_ = os.Chmod(exe, 0o755)
	}
	if runtime.GOOS == "linux" {
		if mErr := DiagnoseLinuxBinary(ctx, exe); mErr != nil {
			return nil, mErr
		}
	}
	return &ResolvedKernel{
		Executable: exe,
		Product:    "Chrome for Testing",
		Version:    version,
		Source:     browserv1.BrowserKernelSource_BROWSER_KERNEL_SOURCE_DOWNLOADED,
	}, nil
}

func downloadFileWithProgress(ctx context.Context, urlStr string, dstPath string, report func(rec, tot, speed uint64)) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, urlStr, nil)
	if err != nil {
		return err
	}
	cli := &http.Client{
		Transport: &http.Transport{
			ResponseHeaderTimeout: 10 * time.Second,
		},
	}
	resp, err := cli.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download status %d from %s", resp.StatusCode, urlStr)
	}
	total := uint64(0)
	if resp.ContentLength > 0 {
		total = uint64(resp.ContentLength)
	}

	f, err := os.OpenFile(dstPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()

	buf := make([]byte, 128*1024)
	var received uint64
	start := time.Now()
	lastTick := start
	report(0, total, 0)

	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		n, rErr := resp.Body.Read(buf)
		if n > 0 {
			if _, wErr := f.Write(buf[:n]); wErr != nil {
				return wErr
			}
			received += uint64(n)
			now := time.Now()
			if now.Sub(lastTick) >= 120*time.Millisecond {
				elapsed := now.Sub(start).Seconds()
				speed := uint64(0)
				if elapsed > 0.05 {
					speed = uint64(float64(received) / elapsed)
				}
				report(received, total, speed)
				lastTick = now
			}
		}
		if rErr != nil {
			if errors.Is(rErr, io.EOF) {
				break
			}
			return rErr
		}
	}
	report(received, total, 0)
	return f.Sync()
}

func isWithinDir(baseDir, candidate string) bool {
	rel, err := filepath.Rel(baseDir, candidate)
	if err != nil {
		return false
	}
	rel = filepath.Clean(rel)
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return false
	}
	return true
}

func isAbsoluteLinkTarget(linkTarget string) bool {
	if filepath.IsAbs(linkTarget) || filepath.VolumeName(linkTarget) != "" {
		return true
	}
	if len(linkTarget) >= 2 && ((linkTarget[0] >= 'A' && linkTarget[0] <= 'Z') || (linkTarget[0] >= 'a' && linkTarget[0] <= 'z')) && linkTarget[1] == ':' {
		return true
	}
	return strings.HasPrefix(linkTarget, "/") || strings.HasPrefix(linkTarget, "\\")
}

func extractZipSafe(zipPath string, destDir string) error {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return err
	}
	defer zr.Close()

	absDest, err := filepath.Abs(destDir)
	if err != nil {
		return err
	}
	cleanDest := filepath.Clean(absDest)
	if err := os.MkdirAll(cleanDest, 0o755); err != nil {
		return err
	}
	evalDest, err := filepath.EvalSymlinks(cleanDest)
	if err != nil {
		return err
	}

	for _, f := range zr.File {
		if isAbsoluteLinkTarget(f.Name) {
			return fmt.Errorf("zip slip blocked: %s", f.Name)
		}
		target := filepath.Clean(filepath.Join(cleanDest, filepath.FromSlash(f.Name)))
		if !isWithinDir(cleanDest, target) {
			return fmt.Errorf("zip slip blocked: %s", f.Name)
		}
		if f.FileInfo().IsDir() {
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
			continue
		}
		if target == cleanDest {
			return fmt.Errorf("zip slip blocked: entry overwrites destination root %s", f.Name)
		}
		parentDir := filepath.Dir(target)
		if err := os.MkdirAll(parentDir, 0o755); err != nil {
			return err
		}
		evalParent, err := filepath.EvalSymlinks(parentDir)
		if err != nil {
			return err
		}
		if !isWithinDir(evalDest, evalParent) {
			return fmt.Errorf("zip symlink parent escape blocked: %s", f.Name)
		}

		if f.Mode()&os.ModeSymlink != 0 {
			rc, err := f.Open()
			if err != nil {
				return err
			}
			linkBytes, rErr := io.ReadAll(io.LimitReader(rc, 8192))
			_ = rc.Close()
			if rErr != nil {
				return rErr
			}
			linkTarget := string(linkBytes)
			if strings.TrimSpace(linkTarget) == "" || strings.ContainsRune(linkTarget, '\x00') {
				return fmt.Errorf("invalid zip symlink target in %s", f.Name)
			}
			if isAbsoluteLinkTarget(linkTarget) {
				return fmt.Errorf("zip symlink escape blocked (absolute target): %s -> %s", f.Name, linkTarget)
			}
			normLink := filepath.FromSlash(linkTarget)
			resolvedTarget := filepath.Clean(filepath.Join(parentDir, normLink))
			if !isWithinDir(cleanDest, resolvedTarget) {
				return fmt.Errorf("zip symlink escape blocked: %s -> %s", f.Name, linkTarget)
			}
			evalResolved := filepath.Clean(filepath.Join(evalParent, normLink))
			if !isWithinDir(evalDest, evalResolved) {
				return fmt.Errorf("zip symlink escape blocked: %s -> %s", f.Name, linkTarget)
			}
			_ = os.Remove(target)
			if err := os.Symlink(linkTarget, target); err != nil {
				return err
			}
			continue
		}

		if st, lErr := os.Lstat(target); lErr == nil && st.Mode()&os.ModeSymlink != 0 {
			if err := os.Remove(target); err != nil {
				return err
			}
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		mode := f.Mode().Perm()
		if mode == 0 {
			mode = 0o644
		}
		outF, err := os.OpenFile(target, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, mode)
		if err != nil {
			_ = rc.Close()
			return err
		}
		_, cpErr := io.Copy(outF, rc)
		_ = outF.Close()
		_ = rc.Close()
		if cpErr != nil {
			return cpErr
		}
	}
	return nil
}

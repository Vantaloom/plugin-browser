package locator

import (
	"archive/zip"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

type testZipEntry struct {
	name    string
	content string
	mode    os.FileMode
}

func createTestZip(t *testing.T, entries []testZipEntry) string {
	t.Helper()
	zipPath := filepath.Join(t.TempDir(), "test.zip")
	f, err := os.Create(zipPath)
	if err != nil {
		t.Fatalf("create zip: %v", err)
	}
	zw := zip.NewWriter(f)
	for _, e := range entries {
		hdr := &zip.FileHeader{
			Name:   e.name,
			Method: zip.Deflate,
		}
		if e.mode != 0 {
			hdr.SetMode(e.mode)
		} else {
			hdr.SetMode(0o644)
		}
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			t.Fatalf("CreateHeader(%s): %v", e.name, err)
		}
		if _, err := w.Write([]byte(e.content)); err != nil {
			t.Fatalf("write(%s): %v", e.name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close zip writer: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close zip file: %v", err)
	}
	return zipPath
}

func TestExtractZipSafe_BlocksZipSlipAndSymlinkEscape(t *testing.T) {
	t.Run("valid regular archive extracts cleanly", func(t *testing.T) {
		zp := createTestZip(t, []testZipEntry{
			{name: "chrome-win64/chrome.exe", content: "binary-bytes", mode: 0o755},
			{name: "chrome-win64/locales/en-US.pak", content: "pak-data", mode: 0o644},
		})
		dest := filepath.Join(t.TempDir(), "extracted")
		if err := extractZipSafe(zp, dest); err != nil {
			t.Fatalf("expected valid zip extraction, got: %v", err)
		}
		got, err := os.ReadFile(filepath.Join(dest, "chrome-win64", "chrome.exe"))
		if err != nil || string(got) != "binary-bytes" {
			t.Fatalf("unexpected extracted content %q, err=%v", string(got), err)
		}
	})

	t.Run("blocks classic zip-slip path traversal", func(t *testing.T) {
		zp := createTestZip(t, []testZipEntry{
			{name: "../../escaped.txt", content: "pwned"},
		})
		root := t.TempDir()
		dest := filepath.Join(root, "sub", "dest")
		err := extractZipSafe(zp, dest)
		if err == nil || !strings.Contains(err.Error(), "zip slip blocked") {
			t.Fatalf("expected zip slip blocked error, got: %v", err)
		}
		if _, sErr := os.Stat(filepath.Join(root, "escaped.txt")); !os.IsNotExist(sErr) {
			t.Fatalf("escaped file must not exist outside destDir")
		}
	})

	t.Run("blocks relative symlink escaping destDir", func(t *testing.T) {
		zp := createTestZip(t, []testZipEntry{
			{name: "nested/evil_link", content: "../../secret-outside.txt", mode: os.ModeSymlink | 0o777},
		})
		root := t.TempDir()
		outside := filepath.Join(root, "secret-outside.txt")
		_ = os.WriteFile(outside, []byte("top-secret"), 0o600)
		dest := filepath.Join(root, "dest")

		err := extractZipSafe(zp, dest)
		if err == nil || !strings.Contains(err.Error(), "zip symlink escape blocked") {
			t.Fatalf("expected symlink escape blocked error, got: %v", err)
		}
		if _, lErr := os.Lstat(filepath.Join(dest, "nested", "evil_link")); !os.IsNotExist(lErr) {
			t.Fatalf("escaping symlink must not be created on disk")
		}
	})

	t.Run("blocks unix and windows absolute symlink targets", func(t *testing.T) {
		for _, absTarget := range []string{"/etc/passwd", `C:\Windows\win.ini`, `\\evil-host\share\payload`} {
			zp := createTestZip(t, []testZipEntry{
				{name: "bin/abs_link", content: absTarget, mode: os.ModeSymlink | 0o777},
			})
			dest := filepath.Join(t.TempDir(), "dest")
			err := extractZipSafe(zp, dest)
			if err == nil || !strings.Contains(err.Error(), "zip symlink escape blocked") {
				t.Fatalf("expected absolute symlink %q to be blocked, got: %v", absTarget, err)
			}
		}
	})
}

func TestInspectBinaryProductVersion_NeverFabricatesFakeVersion(t *testing.T) {
	dir := t.TempDir()
	fakeBin := filepath.Join(dir, "custom-browser-bin")
	if runtime.GOOS == "windows" {
		fakeBin += ".exe"
	}
	if err := os.WriteFile(fakeBin, []byte("not-a-real-pe-or-elf"), 0o755); err != nil {
		t.Fatalf("write fake bin: %v", err)
	}

	prod, ver := inspectBinaryProductVersion(context.Background(), fakeBin, "Custom Chromium")
	if prod != "Custom Chromium" {
		t.Fatalf("unexpected product: %q", prod)
	}
	if ver == "134.0.0.0" || ver != "" {
		t.Fatalf("expected empty unknown version rather than fabricated fallback, got %q", ver)
	}

	if runtime.GOOS == "windows" {
		manifestPath := filepath.Join(dir, "136.0.7103.48.manifest")
		if err := os.WriteFile(manifestPath, []byte("<assembly/>"), 0o644); err != nil {
			t.Fatalf("write manifest: %v", err)
		}
		_, detected := inspectBinaryProductVersion(context.Background(), fakeBin, "Google Chrome")
		if detected != "136.0.7103.48" {
			t.Fatalf("expected real manifest version 136.0.7103.48, got %q", detected)
		}
	}
}

func TestDownloadChromeForTesting_RejectsUnverifiedMirrorsAndMetadataFailure(t *testing.T) {
	plat, _, err := cftPlatformID()
	if err != nil {
		t.Skipf("platform unsupported for CfT: %v", err)
	}

	origMetaURL := cftKnownGoodMetadataURL
	defer func() { cftKnownGoodMetadataURL = origMetaURL }()

	t.Run("fails fast when metadata endpoint errors without fabricating fallback version", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "upstream outage", http.StatusBadGateway)
		}))
		defer srv.Close()

		cftKnownGoodMetadataURL = srv.URL
		_, dlErr := DownloadChromeForTesting(context.Background(), t.TempDir(), nil)
		if dlErr == nil {
			t.Fatalf("expected error on metadata HTTP 502")
		}
	})

	t.Run("rejects unverified npmmirror or non-HTTPS download URLs", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"channels":{"Stable":{"version":"136.0.7103.48","downloads":{"chrome":[{"platform":%q,"url":"https://registry.npmmirror.com/-/binary/chrome-for-testing/136.0.7103.48/%s/chrome.zip"}]}}}}`, plat, plat)
		}))
		defer srv.Close()

		cftKnownGoodMetadataURL = srv.URL
		_, dlErr := DownloadChromeForTesting(context.Background(), t.TempDir(), nil)
		if dlErr == nil || !strings.Contains(dlErr.Error(), "unverified Chrome for Testing download host") {
			t.Fatalf("expected unverified host rejection, got: %v", dlErr)
		}
	})
}

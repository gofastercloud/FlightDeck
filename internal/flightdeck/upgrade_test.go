package flightdeck

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func buildTestTarGz(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, content := range files {
		hdr := &tar.Header{
			Name: name,
			Mode: 0o755,
			Size: int64(len(content)),
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("tar WriteHeader(%s): %v", name, err)
		}
		if _, err := tw.Write(content); err != nil {
			t.Fatalf("tar Write(%s): %v", name, err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("tar Close: %v", err)
	}
	if err := gz.Close(); err != nil {
		t.Fatalf("gzip Close: %v", err)
	}
	return buf.Bytes()
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func TestIsUpdateAvailableAndSemver(t *testing.T) {
	cases := []struct {
		cur  string
		tag  string
		want bool
	}{
		{cur: "dev", tag: "v0.6.0", want: true},
		{cur: "", tag: "v0.6.0", want: true},
		{cur: "v0.5.0", tag: "v0.6.0", want: true},
		{cur: "0.5.9", tag: "v0.6.0", want: true},
		{cur: "v0.6.0-rc.1", tag: "v0.6.0", want: true},
		{cur: "v0.6.0-alpha", tag: "v0.6.0-beta", want: true},
		{cur: "v0.6.0-rc.2", tag: "v0.6.0-rc.10", want: true},
		{cur: "v0.99.99", tag: "v1.0.0", want: true},
		{cur: "v0.6.0", tag: "v0.6.0", want: false},
		{cur: "0.6.0", tag: "v0.6.0", want: false},
		{cur: "v0.7.0", tag: "v0.6.0", want: false},
		{cur: "v0.6.0", tag: "v0.6.0-rc.1", want: false},
	}
	for _, tc := range cases {
		got, err := IsUpdateAvailable(tc.cur, tc.tag)
		if err != nil {
			t.Fatalf("IsUpdateAvailable(%q, %q): %v", tc.cur, tc.tag, err)
		}
		if got != tc.want {
			t.Fatalf("IsUpdateAvailable(%q, %q) = %v, want %v", tc.cur, tc.tag, got, tc.want)
		}
	}
}

func TestReleaseArchiveName(t *testing.T) {
	got, err := ReleaseArchiveName("v0.6.0", "darwin", "arm64")
	if err != nil {
		t.Fatalf("ReleaseArchiveName: %v", err)
	}
	if got != "bsq_0.6.0_darwin_arm64.tar.gz" {
		t.Fatalf("got %q, want %q", got, "bsq_0.6.0_darwin_arm64.tar.gz")
	}
	legacy, err := LegacyReleaseArchiveName("v0.6.0", "darwin", "arm64")
	if err != nil {
		t.Fatalf("LegacyReleaseArchiveName: %v", err)
	}
	if legacy != "flightdeck_0.6.0_darwin_arm64.tar.gz" {
		t.Fatalf("legacy got %q, want %q", legacy, "flightdeck_0.6.0_darwin_arm64.tar.gz")
	}
	if _, err := ReleaseArchiveName("v0.6.0", "windows", "amd64"); err == nil {
		t.Fatal("expected error for unsupported OS")
	}
	if _, err := ReleaseArchiveName("v0.6.0", "linux", "386"); err == nil {
		t.Fatal("expected error for unsupported arch")
	}
}

func TestRunUpgrade_CheckAndInstall(t *testing.T) {
	newBin := []byte("#!/bin/sh\necho upgraded-v0.6.0\n")
	archiveName := "bsq_0.6.0_darwin_arm64.tar.gz"
	archiveBytes := buildTestTarGz(t, map[string][]byte{
		"README.md": []byte("docs"),
		"bsq":       newBin,
	})
	checksumsBody := fmt.Sprintf("%s  %s\n%s  bsq_0.6.0_linux_amd64.tar.gz\n",
		sha256Hex(archiveBytes), archiveName, strings.Repeat("a", 64))

	var archiveDownloads atomic.Int32
	var sawUserAgent atomic.Value
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawUserAgent.Store(r.Header.Get("User-Agent"))
		switch r.URL.Path {
		case "/releases/latest":
			_ = json.NewEncoder(w).Encode(githubRelease{
				TagName: "v0.6.0",
				Assets: []githubReleaseAsset{
					{Name: archiveName, BrowserDownloadURL: srv.URL + "/download/" + archiveName},
					{Name: "checksums.txt", BrowserDownloadURL: srv.URL + "/download/checksums.txt"},
				},
			})
		case "/download/checksums.txt":
			_, _ = w.Write([]byte(checksumsBody))
		case "/download/" + archiveName:
			archiveDownloads.Add(1)
			_, _ = w.Write(archiveBytes)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	t.Run("check only does not download or modify binary", func(t *testing.T) {
		dir := t.TempDir()
		exePath := filepath.Join(dir, "flightdeck")
		orig := []byte("original-binary")
		if err := os.WriteFile(exePath, orig, 0o755); err != nil {
			t.Fatal(err)
		}
		var stdout bytes.Buffer
		err := RunUpgrade(UpgradeOptions{
			CurrentVersion: "v0.5.0",
			CheckOnly:      true,
			ReleaseAPIURL:  srv.URL + "/releases/latest",
			GOOS:           "darwin",
			GOARCH:         "arm64",
			ExecutablePath: exePath,
			Stdout:         &stdout,
		})
		if err != nil {
			t.Fatalf("RunUpgrade --check: %v", err)
		}
		if archiveDownloads.Load() != 0 {
			t.Fatalf("expected 0 archive downloads on --check, got %d", archiveDownloads.Load())
		}
		got, _ := os.ReadFile(exePath)
		if !bytes.Equal(got, orig) {
			t.Fatalf("binary modified on --check")
		}
		if !strings.Contains(stdout.String(), "v0.6.0") {
			t.Fatalf("expected v0.6.0 in check output, got %q", stdout.String())
		}
	})

	t.Run("up-to-date is a no-op without downloading", func(t *testing.T) {
		var stdout bytes.Buffer
		err := RunUpgrade(UpgradeOptions{
			CurrentVersion: "v0.6.0",
			ReleaseAPIURL:  srv.URL + "/releases/latest",
			GOOS:           "darwin",
			GOARCH:         "arm64",
			Stdout:         &stdout,
		})
		if err != nil {
			t.Fatalf("RunUpgrade up-to-date: %v", err)
		}
		if archiveDownloads.Load() != 0 {
			t.Fatalf("expected 0 archive downloads when up-to-date, got %d", archiveDownloads.Load())
		}
		if !strings.Contains(stdout.String(), "up to date") {
			t.Fatalf("expected up-to-date message, got %q", stdout.String())
		}
	})

	t.Run("successful upgrade atomically replaces bsq binary, maintains flightdeck symlink, and runs post-install hooks", func(t *testing.T) {
		dir := t.TempDir()
		bsqPath := filepath.Join(dir, "bsq")
		shimPath := filepath.Join(dir, "flightdeck")
		if err := os.WriteFile(bsqPath, []byte("old-bin"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("bsq", shimPath); err != nil {
			t.Fatal(err)
		}

		var installedPath string
		var installedBackend Backend
		reloaded := false
		var stdout bytes.Buffer

		err := RunUpgrade(UpgradeOptions{
			CurrentVersion: "dev",
			GOOS:           "darwin",
			GOARCH:         "arm64",
			ExecutablePath: shimPath, // invoked via flightdeck symlink
			Stdout:         &stdout,
			Getenv: func(k string) string {
				if k == "BSQ_RELEASE_API_URL" {
					return srv.URL + "/releases/latest"
				}
				if k == EnvReleaseAPIURL {
					return "http://127.0.0.1:1/should-not-use"
				}
				return ""
			},
			LookPath: lookPathFor("claude"),
			InstallBackend: func(selfBin string, backend Backend) error {
				installedPath = selfBin
				installedBackend = backend
				return nil
			},
			ReloadRex: func() error {
				reloaded = true
				return nil
			},
		})
		if err != nil {
			t.Fatalf("RunUpgrade: %v", err)
		}
		if archiveDownloads.Load() != 1 {
			t.Fatalf("expected 1 archive download, got %d", archiveDownloads.Load())
		}
		got, err := os.ReadFile(bsqPath)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, newBin) {
			t.Fatalf("upgraded binary content = %q, want %q", got, newBin)
		}
		info, err := os.Stat(bsqPath)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm()&0o111 == 0 {
			t.Fatalf("expected executable permissions, got %v", info.Mode().Perm())
		}
		linkTarget, err := os.Readlink(shimPath)
		if err != nil || linkTarget != "bsq" {
			t.Fatalf("expected flightdeck -> bsq symlink, got target=%q err=%v", linkTarget, err)
		}
		wantInstalledPath := bsqPath
		if resolved, err := filepath.EvalSymlinks(bsqPath); err == nil && resolved != "" {
			wantInstalledPath = resolved
		}
		if installedPath != wantInstalledPath || installedBackend != BackendClaude {
			t.Fatalf("InstallBackend got (%q, %q), want (%q, %q)", installedPath, installedBackend, wantInstalledPath, BackendClaude)
		}
		if !reloaded {
			t.Fatal("expected ReloadRex to be called")
		}
		if ua, _ := sawUserAgent.Load().(string); !strings.HasPrefix(ua, "bsq/") {
			t.Fatalf("expected bsq/ User-Agent header, got %q", ua)
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 2 {
			t.Fatalf("expected only bsq and flightdeck in %s, got %d entries", dir, len(entries))
		}
	})

	t.Run("falls back to legacy flightdeck archive when bsq archive is absent", func(t *testing.T) {
		legacyBin := []byte("#!/bin/sh\necho legacy-v0.6.0\n")
		legacyArchive := "flightdeck_0.6.0_linux_amd64.tar.gz"
		legacyBytes := buildTestTarGz(t, map[string][]byte{"flightdeck": legacyBin})
		legacyChecksums := fmt.Sprintf("%s  %s\n", sha256Hex(legacyBytes), legacyArchive)

		var legSrv *httptest.Server
		legSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/releases/latest":
				_ = json.NewEncoder(w).Encode(githubRelease{
					TagName: "v0.6.0",
					Assets: []githubReleaseAsset{
						{Name: legacyArchive, BrowserDownloadURL: legSrv.URL + "/download/" + legacyArchive},
						{Name: "checksums.txt", BrowserDownloadURL: legSrv.URL + "/download/checksums.txt"},
					},
				})
			case "/download/checksums.txt":
				_, _ = w.Write([]byte(legacyChecksums))
			case "/download/" + legacyArchive:
				_, _ = w.Write(legacyBytes)
			default:
				http.NotFound(w, r)
			}
		}))
		defer legSrv.Close()

		dir := t.TempDir()
		bsqPath := filepath.Join(dir, "bsq")
		if err := os.WriteFile(bsqPath, []byte("old"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := RunUpgrade(UpgradeOptions{
			CurrentVersion: "v0.5.0",
			ReleaseAPIURL:  legSrv.URL + "/releases/latest",
			GOOS:           "linux",
			GOARCH:         "amd64",
			ExecutablePath: bsqPath,
			InstallBackend: func(string, Backend) error { return nil },
			ReloadRex:      func() error { return nil },
		}); err != nil {
			t.Fatalf("RunUpgrade legacy fallback: %v", err)
		}
		got, _ := os.ReadFile(bsqPath)
		if !bytes.Equal(got, legacyBin) {
			t.Fatalf("got %q, want %q", got, legacyBin)
		}
	})
}

func TestRunUpgrade_ChecksumFailuresLeaveBinaryUntouched(t *testing.T) {
	archiveName := "bsq_0.6.0_linux_amd64.tar.gz"
	archiveBytes := buildTestTarGz(t, map[string][]byte{
		"bsq": []byte("new-binary"),
	})

	for _, tc := range []struct {
		name      string
		checksums string
		wantErr   string
	}{
		{
			name:      "bad sha256",
			checksums: strings.Repeat("0", 64) + "  " + archiveName + "\n",
			wantErr:   "SHA-256 mismatch",
		},
		{
			name:      "missing checksum entry",
			checksums: strings.Repeat("a", 64) + "  other_file.tar.gz\n",
			wantErr:   "no entry",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var srv *httptest.Server
			srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/releases/latest":
					_ = json.NewEncoder(w).Encode(githubRelease{
						TagName: "v0.6.0",
						Assets: []githubReleaseAsset{
							{Name: archiveName, BrowserDownloadURL: srv.URL + "/download/" + archiveName},
							{Name: "checksums.txt", BrowserDownloadURL: srv.URL + "/download/checksums.txt"},
						},
					})
				case "/download/checksums.txt":
					_, _ = w.Write([]byte(tc.checksums))
				case "/download/" + archiveName:
					_, _ = w.Write(archiveBytes)
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()

			dir := t.TempDir()
			exePath := filepath.Join(dir, "flightdeck")
			orig := []byte("keep-original")
			if err := os.WriteFile(exePath, orig, 0o755); err != nil {
				t.Fatal(err)
			}

			installCalled := false
			err := RunUpgrade(UpgradeOptions{
				CurrentVersion: "v0.5.0",
				ReleaseAPIURL:  srv.URL + "/releases/latest",
				GOOS:           "linux",
				GOARCH:         "amd64",
				ExecutablePath: exePath,
				InstallBackend: func(string, Backend) error {
					installCalled = true
					return nil
				},
			})
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("got err=%v, want substring %q", err, tc.wantErr)
			}
			if installCalled {
				t.Fatal("InstallBackend must not run when checksum verification fails")
			}
			got, _ := os.ReadFile(exePath)
			if !bytes.Equal(got, orig) {
				t.Fatalf("binary was modified on checksum failure")
			}
		})
	}
}

func TestDefaultReleaseAPIURL(t *testing.T) {
	const want = "https://api.github.com/repos/gofastercloud/bordersquirrel/releases/latest"
	if DefaultReleaseAPIURL != want {
		t.Fatalf("DefaultReleaseAPIURL = %q, want %q", DefaultReleaseAPIURL, want)
	}
}

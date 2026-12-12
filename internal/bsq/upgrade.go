package bsq

import (
	"archive/tar"
	"bytes"
	"cmp"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const (
	// DefaultReleaseAPIURL is the canonical GitHub Releases API endpoint for BorderSquirrel.
	DefaultReleaseAPIURL = "https://api.github.com/repos/gofastercloud/bordersquirrel/releases/latest"
	// EnvReleaseAPIURL overrides DefaultReleaseAPIURL.
	EnvReleaseAPIURL = "BSQ_RELEASE_API_URL"

	maxReleaseJSONBytes = 4 << 20
	maxChecksumsBytes   = 1 << 20
	maxArchiveBytes     = 128 << 20
	maxBinaryBytes      = 100 << 20
)

// UpgradeOptions configures RunUpgrade.
type UpgradeOptions struct {
	CurrentVersion string
	CheckOnly      bool
	ReleaseAPIURL  string
	GOOS           string
	GOARCH         string
	ExecutablePath string
	Backend        Backend
	HTTPClient     *http.Client
	Stdout         io.Writer
	Stderr         io.Writer
	Getenv         func(string) string
	LookPath       func(string) (string, error)
	InstallBackend func(selfBin string, backend Backend) error
	ReloadRex      func() error
}

type githubRelease struct {
	TagName string               `json:"tag_name"`
	Assets  []githubReleaseAsset `json:"assets"`
}

type githubReleaseAsset struct {
	Name               string `json:"name"`
	BrowserDownloadURL string `json:"browser_download_url"`
}

// Semver represents a parsed semantic version (MAJOR.MINOR.PATCH[-prerelease]).
type Semver struct {
	Major      int
	Minor      int
	Patch      int
	PreRelease string
}

// ParseSemver parses a vMAJOR.MINOR.PATCH version string.
func ParseSemver(raw string) (Semver, error) {
	s := strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(raw), "v"), "V")
	if s == "" {
		return Semver{}, errors.New("empty version string")
	}
	if s, _, _ = strings.Cut(s, "+"); s == "" {
		return Semver{}, errors.New("empty version string")
	}
	var pre string
	if base, rest, hasPre := strings.Cut(s, "-"); hasPre {
		if rest == "" {
			return Semver{}, fmt.Errorf("invalid version %q: empty pre-release suffix", raw)
		}
		s, pre = base, rest
	}
	parts := strings.Split(s, ".")
	if len(parts) != 3 {
		return Semver{}, fmt.Errorf("invalid semver %q: expected MAJOR.MINOR.PATCH", raw)
	}
	var v Semver
	v.PreRelease = pre
	labels := [3]string{"major", "minor", "patch"}
	targets := [3]*int{&v.Major, &v.Minor, &v.Patch}
	for i, p := range parts {
		n, err := parseNonNegInt(p)
		if err != nil {
			return Semver{}, fmt.Errorf("invalid %s version in %q: %w", labels[i], raw, err)
		}
		*targets[i] = n
	}
	return v, nil
}

func parseNonNegInt(s string) (int, error) {
	if s == "" {
		return 0, errors.New("empty number")
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("invalid non-negative integer %q", s)
	}
	return n, nil
}

// CompareSemver compares two parsed Semver values (-1, 0, +1).
func CompareSemver(a, b Semver) int {
	if c := cmp.Compare(a.Major, b.Major); c != 0 {
		return c
	}
	if c := cmp.Compare(a.Minor, b.Minor); c != 0 {
		return c
	}
	if c := cmp.Compare(a.Patch, b.Patch); c != 0 {
		return c
	}
	if a.PreRelease == b.PreRelease {
		return 0
	}
	if a.PreRelease == "" {
		return 1
	}
	if b.PreRelease == "" {
		return -1
	}
	ap, bp := strings.Split(a.PreRelease, "."), strings.Split(b.PreRelease, ".")
	for i := 0; i < len(ap) && i < len(bp); i++ {
		if ap[i] == bp[i] {
			continue
		}
		ai, aErr := parseNonNegInt(ap[i])
		bi, bErr := parseNonNegInt(bp[i])
		switch {
		case aErr == nil && bErr == nil:
			return cmp.Compare(ai, bi)
		case aErr == nil:
			return -1
		case bErr == nil:
			return 1
		default:
			return cmp.Compare(ap[i], bp[i])
		}
	}
	return cmp.Compare(len(ap), len(bp))
}

// IsUpdateAvailable reports whether latestTag is newer than currentVersion.
func IsUpdateAvailable(currentVersion, latestTag string) (bool, error) {
	latestVer, err := ParseSemver(latestTag)
	if err != nil {
		return false, fmt.Errorf("parse latest release tag %q: %w", latestTag, err)
	}
	cur := strings.TrimSpace(currentVersion)
	if cur == "" || strings.EqualFold(cur, "dev") {
		return true, nil
	}
	curVer, err := ParseSemver(cur)
	if err != nil {
		return false, fmt.Errorf("parse current version %q: %w", currentVersion, err)
	}
	return CompareSemver(curVer, latestVer) < 0, nil
}

// ReleaseArchiveName returns the canonical GoReleaser archive filename.
func ReleaseArchiveName(tagName, goos, goarch string) (string, error) {
	if goos != "darwin" && goos != "linux" {
		return "", fmt.Errorf("unsupported operating system %q: only darwin and linux are supported", goos)
	}
	if goarch != "amd64" && goarch != "arm64" {
		return "", fmt.Errorf("unsupported architecture %q: only amd64 and arm64 are supported", goarch)
	}
	ver := strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(tagName), "v"), "V")
	if ver == "" {
		return "", errors.New("empty release tag")
	}
	return fmt.Sprintf("bsq_%s_%s_%s.tar.gz", ver, goos, goarch), nil
}

// ParseChecksums parses a GoReleaser checksums.txt payload into filename -> lowercase hex SHA-256.
func ParseChecksums(data []byte) (map[string]string, error) {
	out := make(map[string]string)
	for _, rawLine := range strings.Split(string(data), "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 || len(fields[0]) != 64 {
			continue
		}
		sum := strings.ToLower(fields[0])
		if _, err := hex.DecodeString(sum); err != nil {
			continue
		}
		out[strings.TrimPrefix(fields[1], "*")] = sum
	}
	if len(out) == 0 {
		return nil, errors.New("checksums.txt contained no valid SHA-256 entries")
	}
	return out, nil
}

// RunUpgrade checks for a newer release on GitHub and atomically installs it unless CheckOnly is true.
func RunUpgrade(opts UpgradeOptions) error {
	getenv := ResolveGetenv(opts.Getenv)
	stdout := opts.Stdout
	if stdout == nil {
		stdout = os.Stdout
	}
	curVersion := cmp.Or(strings.TrimSpace(opts.CurrentVersion), "dev")
	goos := cmp.Or(strings.TrimSpace(opts.GOOS), runtime.GOOS)
	goarch := cmp.Or(strings.TrimSpace(opts.GOARCH), runtime.GOARCH)
	if _, err := ReleaseArchiveName("v0.0.0", goos, goarch); err != nil {
		return err
	}
	apiURL := cmp.Or(strings.TrimSpace(opts.ReleaseAPIURL), LookupEnv(getenv, EnvReleaseAPIURL), DefaultReleaseAPIURL)
	client := opts.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 60 * time.Second}
	}
	userAgent := "bsq/" + curVersion

	releaseBytes, err := httpGetBounded(client, apiURL, userAgent, "application/vnd.github+json", maxReleaseJSONBytes)
	if err != nil {
		return fmt.Errorf("fetch latest release metadata: %w", err)
	}
	var release githubRelease
	if err := json.Unmarshal(releaseBytes, &release); err != nil {
		return fmt.Errorf("parse latest release metadata: %w", err)
	}
	if strings.TrimSpace(release.TagName) == "" {
		return errors.New("latest release metadata missing tag_name")
	}
	updateAvail, err := IsUpdateAvailable(curVersion, release.TagName)
	if err != nil {
		return err
	}
	if !updateAvail {
		fmt.Fprintf(stdout, "bsq is already up to date (%s)\n", curVersion)
		return nil
	}
	if opts.CheckOnly {
		fmt.Fprintf(stdout, "Update available: bsq %s (current: %s)\n", release.TagName, curVersion)
		return nil
	}

	archiveName, err := ReleaseArchiveName(release.TagName, goos, goarch)
	if err != nil {
		return err
	}
	var archiveURL, checksumsURL string
	for _, a := range release.Assets {
		switch a.Name {
		case archiveName:
			archiveURL = a.BrowserDownloadURL
		case "checksums.txt":
			checksumsURL = a.BrowserDownloadURL
		}
	}
	if archiveURL == "" {
		return fmt.Errorf("release %s does not contain asset %q", release.TagName, archiveName)
	}
	if checksumsURL == "" {
		return fmt.Errorf("release %s does not contain asset %q", release.TagName, "checksums.txt")
	}

	checksumData, err := httpGetBounded(client, checksumsURL, userAgent, "", maxChecksumsBytes)
	if err != nil {
		return fmt.Errorf("download checksums.txt: %w", err)
	}
	checksums, err := ParseChecksums(checksumData)
	if err != nil {
		return fmt.Errorf("parse checksums.txt: %w", err)
	}
	expectedSum, ok := checksums[archiveName]
	if !ok {
		return fmt.Errorf("checksums.txt has no entry for %q", archiveName)
	}

	archiveData, err := httpGetBounded(client, archiveURL, userAgent, "", maxArchiveBytes)
	if err != nil {
		return fmt.Errorf("download %s: %w", archiveName, err)
	}
	digest := sha256.Sum256(archiveData)
	if actualSum := hex.EncodeToString(digest[:]); !strings.EqualFold(actualSum, expectedSum) {
		return fmt.Errorf("SHA-256 mismatch for %s: got %s, want %s", archiveName, actualSum, expectedSum)
	}
	binBytes, err := extractBinaryFromTarGz(archiveData, "bsq", maxBinaryBytes)
	if err != nil {
		return fmt.Errorf("extract bsq from %s: %w", archiveName, err)
	}

	exePath := strings.TrimSpace(opts.ExecutablePath)
	if exePath == "" {
		if exePath, err = os.Executable(); err != nil {
			return fmt.Errorf("resolve current executable path: %w", err)
		}
	}
	if resolved, err := filepath.EvalSymlinks(exePath); err == nil && resolved != "" {
		exePath = resolved
	}
	if err := WriteFileAtomic(exePath, binBytes, 0o755); err != nil {
		return fmt.Errorf("install upgraded binary to %s: %w", exePath, err)
	}
	if opts.InstallBackend != nil {
		backend := resolveUpgradeBackend(opts.Backend, getenv, opts.LookPath)
		if err := opts.InstallBackend(exePath, backend); err != nil {
			return fmt.Errorf("binary upgraded to %s, but post-upgrade install failed: %w", release.TagName, err)
		}
	}
	reloadRex := opts.ReloadRex
	if reloadRex == nil {
		reloadRex = func() error { return exec.Command("rex", "config", "reload").Run() }
	}
	_ = reloadRex()
	fmt.Fprintf(stdout, "Upgraded bsq from %s to %s (%s)\n", curVersion, release.TagName, exePath)
	return nil
}

// EnsureSiblingSymlink ensures linkName in dir points to target.
func EnsureSiblingSymlink(dir, linkName, target string) error {
	linkPath := filepath.Join(dir, linkName)
	tmpLink := filepath.Join(dir, fmt.Sprintf(".%s-symlink-%d", linkName, os.Getpid()))
	_ = os.Remove(tmpLink)
	if err := os.Symlink(target, tmpLink); err != nil {
		return err
	}
	if err := os.Rename(tmpLink, linkPath); err != nil {
		_ = os.Remove(tmpLink)
		return err
	}
	return nil
}

func resolveUpgradeBackend(explicit Backend, getenv func(string) string, lookPath func(string) (string, error)) Backend {
	for _, cand := range []string{string(explicit), LookupEnv(getenv, "BSQ_BACKEND")} {
		if cand != "" {
			if b, err := ResolveBackend(cand); err == nil {
				return b
			}
		}
	}
	if lookPath != nil {
		for _, b := range []Backend{BackendAgy, BackendClaude} {
			if _, err := lookPath(string(b)); err == nil {
				return b
			}
		}
	}
	return BackendAgy
}

func httpGetBounded(client *http.Client, url, userAgent, accept string, limit int64) ([]byte, error) {
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	if userAgent != "" {
		req.Header.Set("User-Agent", userAgent)
	}
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("HTTP %d from %s: %s", resp.StatusCode, url, strings.TrimSpace(string(snippet)))
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("response from %s exceeded maximum size of %d bytes", url, limit)
	}
	return data, nil
}

func extractBinaryFromTarGz(archiveData []byte, targetName string, maxBytes int64) ([]byte, error) {
	gz, err := gzip.NewReader(bytes.NewReader(archiveData))
	if err != nil {
		return nil, err
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		if (hdr.Typeflag != tar.TypeReg && hdr.Typeflag != tar.TypeRegA) || filepath.Base(hdr.Name) != targetName {
			continue
		}
		if hdr.Size > maxBytes {
			return nil, fmt.Errorf("binary %q size %d exceeds maximum allowed %d bytes", targetName, hdr.Size, maxBytes)
		}
		data, err := io.ReadAll(io.LimitReader(tr, maxBytes+1))
		if err != nil {
			return nil, err
		}
		if int64(len(data)) > maxBytes {
			return nil, fmt.Errorf("binary %q exceeded maximum allowed %d bytes", targetName, maxBytes)
		}
		return data, nil
	}
	return nil, fmt.Errorf("binary %q not found in archive", targetName)
}

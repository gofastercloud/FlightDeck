package flightdeck

import (
	"archive/tar"
	"bytes"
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

	// EnvReleaseAPIURL overrides DefaultReleaseAPIURL (useful for mirrors and offline tests).
	EnvReleaseAPIURL = "FLIGHTDECK_RELEASE_API_URL"

	maxReleaseJSONBytes = 4 << 20   // 4 MiB
	maxChecksumsBytes   = 1 << 20   // 1 MiB
	maxArchiveBytes     = 128 << 20 // 128 MiB
	maxBinaryBytes      = 100 << 20 // 100 MiB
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

// ParseSemver parses a vMAJOR.MINOR.PATCH version string, tolerating an
// optional leading "v", pre-release suffix ("-rc.1"), and build metadata ("+meta").
func ParseSemver(raw string) (Semver, error) {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(s, "v")
	s = strings.TrimPrefix(s, "V")
	if s == "" {
		return Semver{}, errors.New("empty version string")
	}
	if idx := strings.IndexByte(s, '+'); idx >= 0 {
		s = s[:idx]
	}
	var pre string
	if idx := strings.IndexByte(s, '-'); idx >= 0 {
		pre = s[idx+1:]
		if pre == "" {
			return Semver{}, fmt.Errorf("invalid version %q: empty pre-release suffix", raw)
		}
		s = s[:idx]
	}
	parts := strings.Split(s, ".")
	if len(parts) != 3 {
		return Semver{}, fmt.Errorf("invalid semver %q: expected MAJOR.MINOR.PATCH", raw)
	}
	major, err := parseNonNegInt(parts[0])
	if err != nil {
		return Semver{}, fmt.Errorf("invalid major version in %q: %w", raw, err)
	}
	minor, err := parseNonNegInt(parts[1])
	if err != nil {
		return Semver{}, fmt.Errorf("invalid minor version in %q: %w", raw, err)
	}
	patch, err := parseNonNegInt(parts[2])
	if err != nil {
		return Semver{}, fmt.Errorf("invalid patch version in %q: %w", raw, err)
	}
	return Semver{
		Major:      major,
		Minor:      minor,
		Patch:      patch,
		PreRelease: pre,
	}, nil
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

// CompareSemver compares two parsed Semver values, returning -1 if a < b,
// 0 if a == b, and +1 if a > b.
func CompareSemver(a, b Semver) int {
	if a.Major != b.Major {
		if a.Major < b.Major {
			return -1
		}
		return 1
	}
	if a.Minor != b.Minor {
		if a.Minor < b.Minor {
			return -1
		}
		return 1
	}
	if a.Patch != b.Patch {
		if a.Patch < b.Patch {
			return -1
		}
		return 1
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
	return comparePreRelease(a.PreRelease, b.PreRelease)
}

func comparePreRelease(a, b string) int {
	ap := strings.Split(a, ".")
	bp := strings.Split(b, ".")
	n := len(ap)
	if len(bp) < n {
		n = len(bp)
	}
	for i := 0; i < n; i++ {
		if ap[i] == bp[i] {
			continue
		}
		ai, aErr := parseNonNegInt(ap[i])
		bi, bErr := parseNonNegInt(bp[i])
		switch {
		case aErr == nil && bErr == nil:
			if ai < bi {
				return -1
			}
			return 1
		case aErr == nil && bErr != nil:
			// Numeric identifiers always have lower precedence than non-numeric.
			return -1
		case aErr != nil && bErr == nil:
			return 1
		default:
			if ap[i] < bp[i] {
				return -1
			}
			return 1
		}
	}
	if len(ap) < len(bp) {
		return -1
	}
	if len(ap) > len(bp) {
		return 1
	}
	return 0
}

// IsUpdateAvailable reports whether latestTag is newer than currentVersion.
// A currentVersion of "" or "dev" always treats any valid semver release as newer.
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

// ReleaseArchiveName returns the canonical GoReleaser archive filename for
// the given release tag and target OS/architecture.
func ReleaseArchiveName(tagName, goos, goarch string) (string, error) {
	return releaseArchiveNameWithPrefix("bsq", tagName, goos, goarch)
}

// LegacyReleaseArchiveName returns the legacy flightdeck GoReleaser archive
// filename for releases published before the bsq binary rename.
func LegacyReleaseArchiveName(tagName, goos, goarch string) (string, error) {
	return releaseArchiveNameWithPrefix("flightdeck", tagName, goos, goarch)
}

func releaseArchiveNameWithPrefix(prefix, tagName, goos, goarch string) (string, error) {
	switch goos {
	case "darwin", "linux":
	default:
		return "", fmt.Errorf("unsupported operating system %q: only darwin and linux are supported", goos)
	}
	switch goarch {
	case "amd64", "arm64":
	default:
		return "", fmt.Errorf("unsupported architecture %q: only amd64 and arm64 are supported", goarch)
	}
	ver := strings.TrimSpace(tagName)
	ver = strings.TrimPrefix(ver, "v")
	ver = strings.TrimPrefix(ver, "V")
	if ver == "" {
		return "", errors.New("empty release tag")
	}
	return fmt.Sprintf("%s_%s_%s_%s.tar.gz", prefix, ver, goos, goarch), nil
}

// ParseChecksums parses a GoReleaser checksums.txt payload (<64-hex>  <filename>)
// into a map of filename -> lowercase hex SHA-256 digest.
func ParseChecksums(data []byte) (map[string]string, error) {
	out := make(map[string]string)
	for _, rawLine := range strings.Split(string(data), "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		sum := strings.ToLower(fields[0])
		if len(sum) != 64 {
			continue
		}
		if _, err := hex.DecodeString(sum); err != nil {
			continue
		}
		name := strings.TrimPrefix(fields[1], "*")
		out[name] = sum
	}
	if len(out) == 0 {
		return nil, errors.New("checksums.txt contained no valid SHA-256 entries")
	}
	return out, nil
}

// RunUpgrade checks for a newer FlightDeck release on GitHub and, unless
// CheckOnly is true, atomically downloads, verifies, and installs it.
func RunUpgrade(opts UpgradeOptions) error {
	getenv := resolveGetenv(opts.Getenv)
	stdout := opts.Stdout
	if stdout == nil {
		stdout = os.Stdout
	}
	curVersion := strings.TrimSpace(opts.CurrentVersion)
	if curVersion == "" {
		curVersion = "dev"
	}
	goos := strings.TrimSpace(opts.GOOS)
	if goos == "" {
		goos = runtime.GOOS
	}
	goarch := strings.TrimSpace(opts.GOARCH)
	if goarch == "" {
		goarch = runtime.GOARCH
	}
	archiveName, err := ReleaseArchiveName("v0.0.0", goos, goarch)
	if err != nil {
		return err
	}
	_ = archiveName

	apiURL := strings.TrimSpace(opts.ReleaseAPIURL)
	if apiURL == "" {
		apiURL = LookupEnvDual(getenv, EnvReleaseAPIURL)
	}
	if apiURL == "" {
		apiURL = DefaultReleaseAPIURL
	}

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

	archiveName, err = ReleaseArchiveName(release.TagName, goos, goarch)
	if err != nil {
		return err
	}
	legacyArchiveName, err := LegacyReleaseArchiveName(release.TagName, goos, goarch)
	if err != nil {
		return err
	}
	var primaryURL, legacyURL, checksumsURL string
	for _, a := range release.Assets {
		switch a.Name {
		case archiveName:
			primaryURL = a.BrowserDownloadURL
		case legacyArchiveName:
			legacyURL = a.BrowserDownloadURL
		case "checksums.txt":
			checksumsURL = a.BrowserDownloadURL
		}
	}
	archiveURL := primaryURL
	selectedArchive := archiveName
	selectedBinary := "bsq"
	if archiveURL == "" && legacyURL != "" {
		archiveURL = legacyURL
		selectedArchive = legacyArchiveName
		selectedBinary = "flightdeck"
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
	expectedSum, ok := checksums[selectedArchive]
	if !ok {
		return fmt.Errorf("checksums.txt has no entry for %q", selectedArchive)
	}

	archiveData, err := httpGetBounded(client, archiveURL, userAgent, "", maxArchiveBytes)
	if err != nil {
		return fmt.Errorf("download %s: %w", selectedArchive, err)
	}
	actualDigest := sha256.Sum256(archiveData)
	actualSum := hex.EncodeToString(actualDigest[:])
	if !strings.EqualFold(actualSum, expectedSum) {
		return fmt.Errorf("SHA-256 mismatch for %s: got %s, want %s", selectedArchive, actualSum, expectedSum)
	}

	binBytes, err := extractBinaryFromTarGz(archiveData, selectedBinary, maxBinaryBytes)
	if err != nil && selectedBinary != "flightdeck" {
		if legacyBytes, legErr := extractBinaryFromTarGz(archiveData, "flightdeck", maxBinaryBytes); legErr == nil {
			binBytes = legacyBytes
			err = nil
		}
	}
	if err != nil {
		return fmt.Errorf("extract %s from %s: %w", selectedBinary, selectedArchive, err)
	}

	exePath := strings.TrimSpace(opts.ExecutablePath)
	if exePath == "" {
		exe, exeErr := os.Executable()
		if exeErr != nil {
			return fmt.Errorf("resolve current executable path: %w", exeErr)
		}
		exePath = exe
	}
	if resolved, symErr := filepath.EvalSymlinks(exePath); symErr == nil && resolved != "" {
		exePath = resolved
	}
	targetBinPath := exePath
	if filepath.Base(exePath) == "flightdeck" {
		targetBinPath = filepath.Join(filepath.Dir(exePath), "bsq")
	}

	if err := atomicWriteExecutable(targetBinPath, binBytes); err != nil {
		return fmt.Errorf("install upgraded binary to %s: %w", targetBinPath, err)
	}
	if filepath.Base(targetBinPath) == "bsq" {
		if err := ensureSiblingSymlink(filepath.Dir(targetBinPath), "flightdeck", "bsq"); err != nil {
			return fmt.Errorf("maintain flightdeck compatibility symlink: %w", err)
		}
	}

	backend := resolveUpgradeBackend(opts.Backend, getenv, opts.LookPath)
	installFn := opts.InstallBackend
	if installFn == nil {
		installFn = RunInstallBackend
	}
	if err := installFn(targetBinPath, backend); err != nil {
		return fmt.Errorf("binary upgraded to %s, but post-upgrade install failed: %w", release.TagName, err)
	}

	reloadRex := opts.ReloadRex
	if reloadRex == nil {
		reloadRex = func() error {
			return exec.Command("rex", "config", "reload").Run()
		}
	}
	_ = reloadRex()

	fmt.Fprintf(stdout, "Upgraded bsq from %s to %s (%s)\n", curVersion, release.TagName, targetBinPath)
	return nil
}

func ensureSiblingSymlink(dir, linkName, target string) error {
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
	if explicit != "" {
		if b, err := ResolveBackend(string(explicit)); err == nil {
			return b
		}
	}
	if envB := LookupEnvDual(getenv, "FLIGHTDECK_BACKEND"); envB != "" {
		if b, err := ResolveBackend(envB); err == nil {
			return b
		}
	}
	b, err := ResolveUpBackend(BackendDetectOptions{
		Getenv:   getenv,
		LookPath: lookPath,
		IsTTY:    func() bool { return false },
	})
	if err == nil {
		return b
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
		if hdr.Typeflag != tar.TypeReg && hdr.Typeflag != tar.TypeRegA {
			continue
		}
		if filepath.Base(hdr.Name) != targetName {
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

func atomicWriteExecutable(targetPath string, data []byte) error {
	dir := filepath.Dir(targetPath)
	tmpFile, err := os.CreateTemp(dir, ".flightdeck-upgrade-*")
	if err != nil {
		return err
	}
	tmpPath := tmpFile.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := tmpFile.Write(data); err != nil {
		_ = tmpFile.Close()
		return err
	}
	if err := tmpFile.Chmod(0o755); err != nil {
		_ = tmpFile.Close()
		return err
	}
	if err := tmpFile.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, targetPath); err != nil {
		return err
	}
	cleanup = false
	return nil
}

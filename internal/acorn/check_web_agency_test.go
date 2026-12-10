package acorn

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const validWebAgencyHTML = `<!DOCTYPE html>
<html lang="en-AU">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>Bespoke Studio</title>
  <link rel="stylesheet" href="styles/main.css">
</head>
<body>
  <header>
    <a href="about.html">About</a>
  </header>
  <main>
    <h1>Crafted on the Web</h1>
    <h2>Selected Work</h2>
    <img src="assets/hero.webp" alt="Studio desk in warm light" width="1200" height="800">
    <button type="button" aria-label="Open menu"></button>
  </main>
</body>
</html>
`

func setupValidWebAgencyDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, sub := range []string{"styles", "assets"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "styles", "main.css"), []byte("body { margin: 0; }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "assets", "hero.webp"), []byte("webp"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "about.html"), []byte(validWebAgencyHTML), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte(validWebAgencyHTML), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestCheckWebAgency_ValidSitePasses(t *testing.T) {
	dir := setupValidWebAgencyDir(t)
	report, err := CheckWebAgency(dir, WebAgencyCheckOptions{})
	if err != nil {
		t.Fatalf("CheckWebAgency error = %v", err)
	}
	if !report.Passed {
		t.Fatalf("expected Passed=true, got findings: %+v", report.Findings)
	}
	if report.FilesChecked != 2 {
		t.Fatalf("FilesChecked = %d, want 2", report.FilesChecked)
	}
	if len(report.Findings) != 0 {
		t.Fatalf("expected 0 findings, got %+v", report.Findings)
	}
}

func TestCheckWebAgency_StaticStructureA11yAndLinks(t *testing.T) {
	dir := t.TempDir()
	// Ignored directories should not be walked.
	if err := os.MkdirAll(filepath.Join(dir, "node_modules", "pkg"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "node_modules", "pkg", "bad.html"), []byte("<html></html>"), 0o644); err != nil {
		t.Fatal(err)
	}

	badHTML := `<!DOCTYPE html>
<html>
<head>
  <title>   </title>
</head>
<body>
  <h1>First</h1>
  <h1>Second</h1>
  <h3>Skipped</h3>
  <img src="assets/missing.png">
  <img src="https://example.com/remote.webp" alt="">
  <a href="missing-page.html"></a>
  <button type="button"></button>
  <script>
    const fake = "<h1>not a heading</h1>";
    if (1 < 2) {}
  </script>
</body>
</html>
`
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte(badHTML), 0o644); err != nil {
		t.Fatal(err)
	}

	report, err := CheckWebAgency(dir, WebAgencyCheckOptions{})
	if err != nil {
		t.Fatalf("CheckWebAgency error = %v", err)
	}
	if report.Passed {
		t.Fatalf("expected Passed=false, got true")
	}
	if report.FilesChecked != 1 {
		t.Fatalf("FilesChecked = %d, want 1 (node_modules must be skipped)", report.FilesChecked)
	}

	wantRules := map[string]string{
		"html-lang":           WebAgencySeverityBlocking,
		"title":               WebAgencySeverityBlocking,
		"viewport-meta":       WebAgencySeverityBlocking,
		"main-landmark":       WebAgencySeverityBlocking,
		"heading-multiple-h1": WebAgencySeverityBlocking,
		"heading-order":       WebAgencySeverityBlocking,
		"img-alt":             WebAgencySeverityBlocking,
		"broken-link":         WebAgencySeverityBlocking,
		"img-dimensions":      WebAgencySeverityAdvisory,
		"interactive-label":   WebAgencySeverityAdvisory,
	}
	gotRules := make(map[string]string)
	for _, f := range report.Findings {
		gotRules[f.Rule] = f.Severity
	}
	for rule, wantSev := range wantRules {
		gotSev, ok := gotRules[rule]
		if !ok {
			t.Errorf("missing expected finding rule %q; got %+v", rule, report.Findings)
		} else if gotSev != wantSev {
			t.Errorf("rule %q severity = %q, want %q", rule, gotSev, wantSev)
		}
	}
}

func TestCheckWebAgency_InvalidUTF8AndAdvisoryOnlyPasses(t *testing.T) {
	dir := t.TempDir()
	// Advisory-only: valid structure, image with alt="" and missing width/height.
	advisoryHTML := `<!DOCTYPE html>
<html lang="en">
<head>
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>Advisory Only</title>
</head>
<body>
  <main>
    <h1>Title</h1>
    <img src="data:image/gif;base64,R0lGODlhAQABAAAAACw=" alt="">
  </main>
</body>
</html>
`
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte(advisoryHTML), 0o644); err != nil {
		t.Fatal(err)
	}
	report, err := CheckWebAgency(dir, WebAgencyCheckOptions{})
	if err != nil {
		t.Fatalf("CheckWebAgency error = %v", err)
	}
	if !report.Passed {
		t.Fatalf("advisory-only findings must not fail check: %+v", report.Findings)
	}
	if len(report.Findings) != 1 || report.Findings[0].Rule != "img-dimensions" {
		t.Fatalf("expected single img-dimensions advisory, got %+v", report.Findings)
	}

	// Invalid UTF-8 triggers blocking utf8 finding.
	if err := os.WriteFile(filepath.Join(dir, "bad.html"), []byte{0xff, 0xfe, 0x3c}, 0o644); err != nil {
		t.Fatal(err)
	}
	report2, err := CheckWebAgency(dir, WebAgencyCheckOptions{})
	if err != nil {
		t.Fatalf("CheckWebAgency invalid utf8 error = %v", err)
	}
	if report2.Passed {
		t.Fatalf("expected Passed=false for invalid UTF-8")
	}
}

func TestCheckWebAgency_LoopbackSSRFGuard(t *testing.T) {
	dir := setupValidWebAgencyDir(t)
	badURLs := []string{
		"https://example.com",
		"http://169.254.169.254/latest/meta-data/",
		"http://10.0.0.1:8080",
		"file:///etc/passwd",
		"ftp://127.0.0.1:21",
	}
	for _, u := range badURLs {
		_, err := CheckWebAgency(dir, WebAgencyCheckOptions{
			PreviewURL: u,
			LookPath:   func(string) (string, error) { return "/usr/bin/lighthouse", nil },
		})
		if err == nil {
			t.Errorf("expected SSRF guard error for URL %q, got nil", u)
		}
	}
}

func TestCheckWebAgency_LighthouseGracefulSkip(t *testing.T) {
	dir := setupValidWebAgencyDir(t)
	report, err := CheckWebAgency(dir, WebAgencyCheckOptions{
		PreviewURL: "http://127.0.0.1:4321",
		LookPath: func(string) (string, error) {
			return "", errors.New("executable file not found in $PATH")
		},
	})
	if err != nil {
		t.Fatalf("expected graceful skip without error, got %v", err)
	}
	if !report.Passed {
		t.Fatalf("expected Passed=true when lighthouse is skipped, got false")
	}
	if !report.LighthouseSkipped || report.SkipReason != "lighthouse not installed locally" {
		t.Fatalf("unexpected skip metadata: skipped=%t reason=%q", report.LighthouseSkipped, report.SkipReason)
	}
}

func TestCheckWebAgency_LighthousePassingAndRegression(t *testing.T) {
	dir := setupValidWebAgencyDir(t)

	// Passing 100/100 scores on localhost.
	passJSON := `{"categories":{"performance":{"score":1},"accessibility":{"score":1},"best-practices":{"score":1},"seo":{"score":1}}}`
	reportPass, err := CheckWebAgency(dir, WebAgencyCheckOptions{
		PreviewURL: "http://localhost:8080",
		LookPath:   func(string) (string, error) { return "/usr/local/bin/lighthouse", nil },
		CmdRunner: func(_ context.Context, _ string, _ ...string) ([]byte, error) {
			return []byte(passJSON), nil
		},
	})
	if err != nil {
		t.Fatalf("CheckWebAgency passing lighthouse error = %v", err)
	}
	if !reportPass.Passed || reportPass.LighthouseSkipped {
		t.Fatalf("unexpected reportPass: %+v", reportPass)
	}
	if reportPass.LighthouseScores == nil || reportPass.LighthouseScores.Performance != 100 || reportPass.LighthouseScores.Accessibility != 100 {
		t.Fatalf("unexpected LighthouseScores: %+v", reportPass.LighthouseScores)
	}

	// Regression (<100/100) on ::1 loopback.
	failJSON := `{"categories":{"performance":{"score":0.92},"accessibility":{"score":0.88},"best-practices":{"score":1},"seo":{"score":1}}}`
	reportFail, err := CheckWebAgency(dir, WebAgencyCheckOptions{
		PreviewURL: "http://[::1]:8080",
		LookPath:   func(string) (string, error) { return "/usr/local/bin/lighthouse", nil },
		CmdRunner: func(_ context.Context, _ string, _ ...string) ([]byte, error) {
			return []byte(failJSON), nil
		},
	})
	if err != nil {
		t.Fatalf("CheckWebAgency regression lighthouse error = %v", err)
	}
	if reportFail.Passed {
		t.Fatalf("expected Passed=false on Lighthouse regression")
	}
	var sawPerf, sawA11y bool
	for _, f := range reportFail.Findings {
		if f.Rule == "lighthouse-performance" && f.Severity == WebAgencySeverityBlocking && strings.Contains(f.Message, "92/100") {
			sawPerf = true
		}
		if f.Rule == "lighthouse-accessibility" && f.Severity == WebAgencySeverityBlocking && strings.Contains(f.Message, "88/100") {
			sawA11y = true
		}
	}
	if !sawPerf || !sawA11y {
		t.Fatalf("expected performance and accessibility regression findings, got %+v", reportFail.Findings)
	}
}

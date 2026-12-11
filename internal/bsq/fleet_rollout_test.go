package bsq

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestRunFleetRollout_DryRunZeroMutations(t *testing.T) {
	var out bytes.Buffer
	mutated := false
	deps := &FleetRolloutDeps{
		DiscoverFleet: func(opts FleetOptions) FleetReport {
			return FleetReport{
				Sessions: []FleetSession{
					{
						Host:          "local",
						Session:       "BS-PM-proj-alpha",
						Project:       "proj-alpha",
						Role:          "pm",
						Workspace:     "/tmp/ws-alpha",
						ActiveWorkers: 2,
					},
					{
						Host:          "remote-host",
						Session:       "BS-PM-proj-beta",
						Project:       "proj-beta",
						Role:          "pm",
						Workspace:     "/tmp/ws-beta",
						ActiveWorkers: 0,
					},
				},
			}
		},
		PostBoard:         func(string, string, string, string) error { mutated = true; return nil },
		PollActiveWorkers: func(string, string) (int, error) { mutated = true; return 0, nil },
		UpgradeLocal:      func(string) error { mutated = true; return nil },
		UpgradeRemote:     func(string, string) error { mutated = true; return nil },
		DownProject:       func(string, string) error { mutated = true; return nil },
		UpProject:         func(string, string, string, []string) error { mutated = true; return nil },
		RunDoctorLocal:    func() []CheckResult { mutated = true; return nil },
		RunDoctorRemote:   func(string) []CheckResult { mutated = true; return nil },
		LocalVersion:      func() (string, error) { mutated = true; return "v1.3.0", nil },
		RemoteVersion:     func(string) (string, error) { mutated = true; return "v1.3.0", nil },
	}

	res, err := RunFleetRollout(context.Background(), FleetRolloutOptions{
		Target:  "v1.3.0",
		Remotes: []string{"remote-host"},
		DryRun:  true,
		Out:     &out,
		Deps:    deps,
	})
	if err != nil {
		t.Fatalf("RunFleetRollout dry-run error = %v", err)
	}
	if mutated {
		t.Fatal("dry-run performed mutations; expected zero mutations")
	}
	if !res.DryRun || len(res.Projects) != 2 {
		t.Fatalf("unexpected dry-run result: %+v", res)
	}
	plan := out.String()
	for _, want := range []string{"target=v1.3.0", "proj-alpha", "active_workers=2", "proj-beta", "remote-host", "BS-PM-proj-alpha"} {
		if !strings.Contains(plan, want) {
			t.Errorf("dry-run plan missing %q:\n%s", want, plan)
		}
	}
}

func TestRunFleetRollout_WarnFirstAndStraightEdgeWait(t *testing.T) {
	var mu sync.Mutex
	var events []string
	record := func(ev string) {
		mu.Lock()
		defer mu.Unlock()
		events = append(events, ev)
	}

	pollSeq := []int{2, 1, 0}
	pollIdx := 0
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

	deps := &FleetRolloutDeps{
		DiscoverFleet: func(FleetOptions) FleetReport {
			return FleetReport{
				Sessions: []FleetSession{
					{
						Host:          "local",
						Session:       "BS-PM-proj-alpha",
						Project:       "proj-alpha",
						Role:          "pm",
						Workspace:     "/tmp/ws-alpha",
						Repos:         []string{"org/proj-alpha"},
						ActiveWorkers: 2,
					},
				},
			}
		},
		PostBoard: func(host, project, targetSession, message string) error {
			if strings.HasPrefix(message, "[status]") {
				record("warn:" + project)
			} else if strings.HasPrefix(message, "[done]") {
				record("done:" + project)
			}
			return nil
		},
		PollActiveWorkers: func(host, project string) (int, error) {
			record("poll:" + project)
			v := pollSeq[pollIdx]
			if pollIdx < len(pollSeq)-1 {
				pollIdx++
			}
			return v, nil
		},
		UpgradeLocal: func(target string) error {
			record("upgrade_local:" + target)
			return nil
		},
		UpgradeRemote: func(host, target string) error {
			record("upgrade_remote:" + host + ":" + target)
			return nil
		},
		DownProject: func(host, project string) error {
			record("down:" + project)
			return nil
		},
		UpProject: func(host, project, workspace string, repos []string) error {
			record("up:" + project)
			return nil
		},
		RunDoctorLocal: func() []CheckResult {
			record("doctor_local")
			return []CheckResult{{Name: "rex", Status: CheckPass, Detail: "ok"}}
		},
		RunDoctorRemote: func(host string) []CheckResult {
			record("doctor_remote:" + host)
			return []CheckResult{{Name: "rex-reachability", Status: CheckPass, Detail: host}}
		},
		LocalVersion:  func() (string, error) { return "v1.3.0", nil },
		RemoteVersion: func(string) (string, error) { return "v1.3.0", nil },
		Now:           func() time.Time { return now },
		Sleep: func(_ context.Context, d time.Duration) error {
			now = now.Add(d)
			return nil
		},
	}

	res, err := RunFleetRollout(context.Background(), FleetRolloutOptions{
		Target:       "v1.3.0",
		Remotes:      []string{"remote-host"},
		Timeout:      1 * time.Minute,
		PollInterval: 5 * time.Second,
		Yes:          true,
		Deps:         deps,
	})
	if err != nil {
		t.Fatalf("RunFleetRollout error = %v", err)
	}
	if res.HasFailures() {
		t.Fatalf("expected no failures, got %+v", res)
	}
	if len(res.Projects) != 1 || res.Projects[0].State != RolloutStateDone || !res.Projects[0].DonePosted || !res.Projects[0].Cycled {
		t.Fatalf("unexpected project result: %+v", res.Projects)
	}

	wantOrder := []string{
		"warn:proj-alpha",
		"poll:proj-alpha",
		"poll:proj-alpha",
		"poll:proj-alpha",
		"upgrade_local:v1.3.0",
		"upgrade_remote:remote-host:v1.3.0",
		"down:proj-alpha",
		"up:proj-alpha",
		"doctor_local",
		"doctor_remote:remote-host",
		"done:proj-alpha",
	}
	if len(events) != len(wantOrder) {
		t.Fatalf("events = %v, want %v", events, wantOrder)
	}
	for i := range wantOrder {
		if events[i] != wantOrder[i] {
			t.Errorf("events[%d] = %q, want %q (all=%v)", i, events[i], wantOrder[i], events)
		}
	}
}

func TestRunFleetRollout_StraightEdgeTimeoutSafetyFloor(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	downCalled := false
	upCalled := false
	donePosted := false

	deps := &FleetRolloutDeps{
		DiscoverFleet: func(FleetOptions) FleetReport {
			return FleetReport{
				Sessions: []FleetSession{
					{
						Host:          "local",
						Session:       "BS-PM-proj-alpha",
						Project:       "proj-alpha",
						Role:          "pm",
						ActiveWorkers: 3,
					},
				},
			}
		},
		PostBoard: func(_, _, _, msg string) error {
			if strings.HasPrefix(msg, "[done]") {
				donePosted = true
			}
			return nil
		},
		PollActiveWorkers: func(string, string) (int, error) {
			return 3, nil
		},
		UpgradeLocal:   func(string) error { return nil },
		DownProject:    func(string, string) error { downCalled = true; return nil },
		UpProject:      func(string, string, string, []string) error { upCalled = true; return nil },
		RunDoctorLocal: func() []CheckResult { return []CheckResult{{Name: "rex", Status: CheckPass}} },
		LocalVersion:   func() (string, error) { return "v1.3.0", nil },
		Now:            func() time.Time { return now },
		Sleep: func(_ context.Context, d time.Duration) error {
			now = now.Add(d)
			return nil
		},
	}

	res, err := RunFleetRollout(context.Background(), FleetRolloutOptions{
		Target:       "v1.3.0",
		Timeout:      10 * time.Second,
		PollInterval: 5 * time.Second,
		Yes:          true,
		Deps:         deps,
	})
	if err == nil {
		t.Fatal("expected non-nil error on straight-edge timeout")
	}
	if downCalled || upCalled {
		t.Fatalf("SAFETY FLOOR VIOLATED: downCalled=%v upCalled=%v on busy project", downCalled, upCalled)
	}
	if donePosted {
		t.Fatal("must not post [done] for timed-out project")
	}
	if len(res.Projects) != 1 || res.Projects[0].State != RolloutStateSkippedTimeout {
		t.Fatalf("project state = %+v, want %q", res.Projects, RolloutStateSkippedTimeout)
	}
	if !res.HasFailures() || len(res.Warnings) == 0 {
		t.Fatalf("expected failure flag and timeout warning, got %+v", res)
	}
}

func TestRunFleetRollout_DoctorAndParityFailureSkipsDoneAndReportsRollback(t *testing.T) {
	cases := []struct {
		name          string
		upgradeErr    error
		remoteDoctor  []CheckResult
		remoteVersion string
		wantErrSubstr string
	}{
		{
			name:          "upgrade_local_failure",
			upgradeErr:    errors.New("checksum mismatch"),
			remoteDoctor:  []CheckResult{{Name: "rex", Status: CheckPass}},
			remoteVersion: "v1.3.0",
			wantErrSubstr: "checksum mismatch",
		},
		{
			name:          "remote_doctor_failure",
			remoteDoctor:  []CheckResult{{Name: "rex-reachability", Status: CheckFail, Detail: "ssh refused"}},
			remoteVersion: "v1.3.0",
			wantErrSubstr: "doctor failed on remote-host",
		},
		{
			name:          "version_parity_mismatch",
			remoteDoctor:  []CheckResult{{Name: "rex-reachability", Status: CheckPass}},
			remoteVersion: "v1.2.0",
			wantErrSubstr: "version parity mismatch",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			donePosted := false
			deps := &FleetRolloutDeps{
				DiscoverFleet: func(FleetOptions) FleetReport {
					return FleetReport{
						Sessions: []FleetSession{
							{Host: "local", Session: "BS-PM-proj-alpha", Project: "proj-alpha", Role: "pm", ActiveWorkers: 0},
						},
					}
				},
				PostBoard: func(_, _, _, msg string) error {
					if strings.HasPrefix(msg, "[done]") {
						donePosted = true
					}
					return nil
				},
				PollActiveWorkers: func(string, string) (int, error) { return 0, nil },
				UpgradeLocal:      func(string) error { return tc.upgradeErr },
				UpgradeRemote:     func(string, string) error { return nil },
				DownProject:       func(string, string) error { return nil },
				UpProject:         func(string, string, string, []string) error { return nil },
				RunDoctorLocal:    func() []CheckResult { return []CheckResult{{Name: "rex", Status: CheckPass}} },
				RunDoctorRemote:   func(string) []CheckResult { return tc.remoteDoctor },
				LocalVersion:      func() (string, error) { return "v1.3.0", nil },
				RemoteVersion:     func(string) (string, error) { return tc.remoteVersion, nil },
			}

			res, err := RunFleetRollout(context.Background(), FleetRolloutOptions{
				Target:  "v1.3.0",
				Remotes: []string{"remote-host"},
				Yes:     true,
				Deps:    deps,
			})
			if err == nil {
				t.Fatalf("expected error, got nil")
			}
			if !strings.Contains(err.Error(), tc.wantErrSubstr) {
				t.Fatalf("error = %q, want substring %q", err.Error(), tc.wantErrSubstr)
			}
			if donePosted {
				t.Fatal("must NOT post [done] when upgrade/doctor/parity fails")
			}
			if len(res.RollbackSteps) == 0 {
				t.Fatal("expected actionable rollback steps on failure")
			}
		})
	}
}

func TestRunFleetRollout_ProjectsCSVFilter(t *testing.T) {
	var warned []string
	var cycled []string
	deps := &FleetRolloutDeps{
		DiscoverFleet: func(FleetOptions) FleetReport {
			return FleetReport{
				Sessions: []FleetSession{
					{Host: "local", Session: "BS-PM-proj-alpha", Project: "proj-alpha", Role: "pm"},
					{Host: "local", Session: "BS-PM-proj-beta", Project: "proj-beta", Role: "pm"},
				},
			}
		},
		PostBoard: func(_, project, _, msg string) error {
			if strings.HasPrefix(msg, "[status]") {
				warned = append(warned, project)
			}
			return nil
		},
		PollActiveWorkers: func(string, string) (int, error) { return 0, nil },
		UpgradeLocal:      func(string) error { return nil },
		DownProject:       func(_, project string) error { cycled = append(cycled, project); return nil },
		UpProject:         func(string, string, string, []string) error { return nil },
		RunDoctorLocal:    func() []CheckResult { return []CheckResult{{Name: "rex", Status: CheckPass}} },
		LocalVersion:      func() (string, error) { return "v1.3.0", nil },
	}

	res, err := RunFleetRollout(context.Background(), FleetRolloutOptions{
		Target:   "local",
		Projects: ParseCSVList("proj-alpha"),
		Yes:      true,
		Deps:     deps,
	})
	if err != nil {
		t.Fatalf("RunFleetRollout error = %v", err)
	}
	if len(res.Projects) != 1 || res.Projects[0].Project != "proj-alpha" {
		t.Fatalf("expected only proj-alpha, got %+v", res.Projects)
	}
	if len(warned) != 1 || warned[0] != "proj-alpha" || len(cycled) != 1 || cycled[0] != "proj-alpha" {
		t.Fatalf("unexpected warned=%v cycled=%v", warned, cycled)
	}
}

func TestParseCSVList(t *testing.T) {
	got := ParseCSVList(" proj-alpha, , proj-beta , proj-alpha ")
	if len(got) != 2 || got[0] != "proj-alpha" || got[1] != "proj-beta" {
		t.Fatalf("ParseCSVList = %v, want [proj-alpha proj-beta]", got)
	}
	if got := ParseCSVList("   "); got != nil {
		t.Fatalf("ParseCSVList(blank) = %v, want nil", got)
	}
}

package flightdeck

import (
	"testing"
	"time"
)

func TestParseCronValidAndShorthands(t *testing.T) {
	cases := []struct {
		expr string
		want time.Time
		hit  bool
	}{
		{"@hourly", time.Date(2026, 12, 10, 14, 0, 0, 0, time.UTC), true},
		{"@hourly", time.Date(2026, 12, 10, 14, 1, 0, 0, time.UTC), false},
		{"@daily", time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC), true},
		{"@weekly", time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC), true}, // Sunday
		{"@weekly", time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC), false},
		{"@monthly", time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), true},
		{"0 9 * * MON-FRI", time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC), true},  // Thursday
		{"0 9 * * MON-FRI", time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC), false}, // Saturday
		{"0 9 * * 7", time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC), true},        // 7 == Sunday
		{"*/15 8-10 1,15 JAN,DEC *", time.Date(2026, 12, 15, 9, 30, 0, 0, time.UTC), true},
		{"0-30/15 * * * *", time.Date(2026, 12, 10, 10, 15, 0, 0, time.UTC), true},
		{"0-30/15 * * * *", time.Date(2026, 12, 10, 10, 45, 0, 0, time.UTC), false},
	}

	for _, tc := range cases {
		sched, err := ParseCron(tc.expr)
		if err != nil {
			t.Fatalf("ParseCron(%q) unexpected error: %v", tc.expr, err)
		}
		if got := sched.Matches(tc.want); got != tc.hit {
			t.Fatalf("ParseCron(%q).Matches(%s) = %v, want %v", tc.expr, tc.want, got, tc.hit)
		}
	}
}

func TestParseCronRejectsMalformed(t *testing.T) {
	bad := []string{
		"",
		"* * *",
		"* * * * * *",
		"60 * * * *",
		"* 24 * * *",
		"* * 0 * *",
		"* * 32 * *",
		"* * * 13 *",
		"* * * * 8",
		"*/0 * * * *",
		"*/-1 * * * *",
		"10-5 * * * *",
		"1,,2 * * * *",
		"1, * * * *",
		"0 * * FOO *",
		"@yearly_unknown",
	}
	for _, expr := range bad {
		if _, err := ParseCron(expr); err == nil {
			t.Fatalf("expected ParseCron(%q) to fail", expr)
		}
	}
}

func TestCronNextAndMostRecentSlotWithTimezone(t *testing.T) {
	syd, err := ResolveCronLocation("Australia/Sydney")
	if err != nil {
		t.Fatalf("ResolveCronLocation: %v", err)
	}
	sched, err := ParseCron("30 7 * * MON-FRI")
	if err != nil {
		t.Fatalf("ParseCron: %v", err)
	}

	// Thursday 2026-12-10 07:35:00 AEDT
	now := time.Date(2026, 12, 10, 7, 35, 0, 0, syd)
	slot := sched.MostRecentSlot(now, syd)
	wantSlot := time.Date(2026, 12, 10, 7, 30, 0, 0, syd)
	if !slot.Equal(wantSlot) {
		t.Fatalf("MostRecentSlot = %s, want %s", slot, wantSlot)
	}

	next := sched.Next(now, syd)
	wantNext := time.Date(2026, 12, 11, 7, 30, 0, 0, syd)
	if !next.Equal(wantNext) {
		t.Fatalf("Next = %s, want %s", next, wantNext)
	}

	// Friday 2026-12-11 07:30:00 AEDT -> Next should skip weekend to Monday 2026-12-14
	friExact := time.Date(2026, 12, 11, 7, 30, 0, 0, syd)
	if got := sched.MostRecentSlot(friExact, syd); !got.Equal(friExact) {
		t.Fatalf("MostRecentSlot on exact boundary = %s, want %s", got, friExact)
	}
	wantMon := time.Date(2026, 12, 14, 7, 30, 0, 0, syd)
	if got := sched.Next(friExact, syd); !got.Equal(wantMon) {
		t.Fatalf("Next after Friday = %s, want %s", got, wantMon)
	}
}

func TestCronSystemdAndLaunchdRendering(t *testing.T) {
	sched, err := ParseCron("30 7 * * MON,WED,FRI")
	if err != nil {
		t.Fatalf("ParseCron: %v", err)
	}
	if got, want := sched.SystemdOnCalendar(), "Mon,Wed,Fri *-*-* 07:30:00"; got != want {
		t.Fatalf("SystemdOnCalendar = %q, want %q", got, want)
	}

	intervals := sched.LaunchdCalendarIntervals()
	if len(intervals) != 3 {
		t.Fatalf("expected 3 launchd intervals, got %d", len(intervals))
	}
	for i, iv := range intervals {
		if iv.Minute == nil || *iv.Minute != 30 || iv.Hour == nil || *iv.Hour != 7 || iv.Weekday == nil {
			t.Fatalf("interval %d unexpected: %+v", i, iv)
		}
		if iv.Day != nil || iv.Month != nil {
			t.Fatalf("interval %d should omit wildcard Day/Month: %+v", i, iv)
		}
	}
	if *intervals[0].Weekday != 1 || *intervals[1].Weekday != 3 || *intervals[2].Weekday != 5 {
		t.Fatalf("unexpected weekdays: %d,%d,%d", *intervals[0].Weekday, *intervals[1].Weekday, *intervals[2].Weekday)
	}
}

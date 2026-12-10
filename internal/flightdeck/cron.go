package flightdeck

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

// CronSchedule represents a parsed 5-field standard cron expression
// (minute, hour, day-of-month, month, day-of-week).
type CronSchedule struct {
	expr        string
	minutes     [60]bool
	hours       [24]bool
	doms        [32]bool // 1..31
	months      [13]bool // 1..12
	dows        [7]bool  // 0..6 (0 = Sunday)
	domWildcard bool
	dowWildcard bool
}

// LaunchdCalendarInterval represents a single macOS launchd StartCalendarInterval
// dictionary entry. Nil fields represent wildcards (omitted from the plist dict).
type LaunchdCalendarInterval struct {
	Minute  *int `json:"minute,omitempty"`
	Hour    *int `json:"hour,omitempty"`
	Day     *int `json:"day,omitempty"`
	Month   *int `json:"month,omitempty"`
	Weekday *int `json:"weekday,omitempty"`
}

var monthNames = map[string]int{
	"JAN": 1, "FEB": 2, "MAR": 3, "APR": 4,
	"MAY": 5, "JUN": 6, "JUL": 7, "AUG": 8,
	"SEP": 9, "OCT": 10, "NOV": 11, "DEC": 12,
}

var dowNames = map[string]int{
	"SUN": 0, "MON": 1, "TUE": 2, "WED": 3,
	"THU": 4, "FRI": 5, "SAT": 6,
}

var systemdDowNames = [7]string{"Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"}

// ResolveCronLocation resolves a timezone name via time.LoadLocation,
// defaulting to time.UTC when tz is empty.
func ResolveCronLocation(tz string) (*time.Location, error) {
	trimmed := strings.TrimSpace(tz)
	if trimmed == "" {
		return time.UTC, nil
	}
	loc, err := time.LoadLocation(trimmed)
	if err != nil {
		return nil, fmt.Errorf("invalid timezone %q: %w", tz, err)
	}
	return loc, nil
}

// ParseCron parses a 5-field cron expression or human shorthand
// (@hourly, @daily, @weekly, @monthly).
func ParseCron(expr string) (*CronSchedule, error) {
	trimmed := strings.TrimSpace(expr)
	if trimmed == "" {
		return nil, fmt.Errorf("cron expression is empty")
	}

	expanded := trimmed
	switch strings.ToLower(trimmed) {
	case "@hourly":
		expanded = "0 * * * *"
	case "@daily", "@midnight":
		expanded = "0 0 * * *"
	case "@weekly":
		expanded = "0 0 * * 0"
	case "@monthly":
		expanded = "0 0 1 * *"
	}

	fields := strings.Fields(expanded)
	if len(fields) != 5 {
		return nil, fmt.Errorf("cron expression %q must have 5 fields (got %d)", expr, len(fields))
	}

	sched := &CronSchedule{
		expr: trimmed,
	}

	mins, _, err := parseCronField(fields[0], 0, 59, nil, false)
	if err != nil {
		return nil, fmt.Errorf("cron minute field %q: %w", fields[0], err)
	}
	for v := range mins {
		sched.minutes[v] = true
	}

	hrs, _, err := parseCronField(fields[1], 0, 23, nil, false)
	if err != nil {
		return nil, fmt.Errorf("cron hour field %q: %w", fields[1], err)
	}
	for v := range hrs {
		sched.hours[v] = true
	}

	doms, domWild, err := parseCronField(fields[2], 1, 31, nil, false)
	if err != nil {
		return nil, fmt.Errorf("cron day-of-month field %q: %w", fields[2], err)
	}
	sched.domWildcard = domWild
	for v := range doms {
		sched.doms[v] = true
	}

	months, _, err := parseCronField(fields[3], 1, 12, monthNames, false)
	if err != nil {
		return nil, fmt.Errorf("cron month field %q: %w", fields[3], err)
	}
	for v := range months {
		sched.months[v] = true
	}

	dows, dowWild, err := parseCronField(fields[4], 0, 7, dowNames, true)
	if err != nil {
		return nil, fmt.Errorf("cron day-of-week field %q: %w", fields[4], err)
	}
	sched.dowWildcard = dowWild
	for v := range dows {
		if v == 7 {
			v = 0
		}
		sched.dows[v] = true
	}

	return sched, nil
}

func parseCronField(raw string, minVal, maxVal int, names map[string]int, isDOW bool) (map[int]bool, bool, error) {
	if raw == "" {
		return nil, false, fmt.Errorf("empty field")
	}
	out := make(map[int]bool)
	parts := strings.Split(raw, ",")
	for _, part := range parts {
		if part == "" {
			return nil, false, fmt.Errorf("empty list element in %q", raw)
		}
		step := 1
		rangePart := part
		if strings.Contains(part, "/") {
			slashParts := strings.Split(part, "/")
			if len(slashParts) != 2 || slashParts[0] == "" || slashParts[1] == "" {
				return nil, false, fmt.Errorf("invalid step syntax %q", part)
			}
			rangePart = slashParts[0]
			s, err := strconv.Atoi(slashParts[1])
			if err != nil || s <= 0 {
				return nil, false, fmt.Errorf("step must be a positive integer in %q", part)
			}
			step = s
		}

		var start, end int
		if rangePart == "*" {
			start = minVal
			end = maxVal
		} else if strings.Contains(rangePart, "-") {
			dashParts := strings.Split(rangePart, "-")
			if len(dashParts) != 2 || dashParts[0] == "" || dashParts[1] == "" {
				return nil, false, fmt.Errorf("invalid range syntax %q", rangePart)
			}
			var err error
			start, err = parseCronAtom(dashParts[0], minVal, maxVal, names)
			if err != nil {
				return nil, false, err
			}
			end, err = parseCronAtom(dashParts[1], minVal, maxVal, names)
			if err != nil {
				return nil, false, err
			}
			if start > end {
				return nil, false, fmt.Errorf("range start %d exceeds end %d in %q", start, end, rangePart)
			}
		} else {
			v, err := parseCronAtom(rangePart, minVal, maxVal, names)
			if err != nil {
				return nil, false, err
			}
			start = v
			if strings.Contains(part, "/") {
				end = maxVal
			} else {
				end = v
			}
		}

		for v := start; v <= end; v += step {
			if isDOW && v == 7 {
				out[0] = true
			} else {
				out[v] = true
			}
		}
	}

	isWild := raw == "*" || raw == "*/1"
	return out, isWild, nil
}

func parseCronAtom(token string, minVal, maxVal int, names map[string]int) (int, error) {
	if names != nil {
		if v, ok := names[strings.ToUpper(token)]; ok {
			return v, nil
		}
	}
	v, err := strconv.Atoi(token)
	if err != nil {
		return 0, fmt.Errorf("invalid token %q", token)
	}
	if v < minVal || v > maxVal {
		return 0, fmt.Errorf("value %d out of range [%d..%d]", v, minVal, maxVal)
	}
	return v, nil
}

// String returns the original cron expression.
func (c *CronSchedule) String() string {
	if c == nil {
		return ""
	}
	return c.expr
}

// Matches reports whether t matches the cron schedule in t's own location.
func (c *CronSchedule) Matches(t time.Time) bool {
	if c == nil {
		return false
	}
	if !c.minutes[t.Minute()] || !c.hours[t.Hour()] || !c.months[int(t.Month())] {
		return false
	}
	return c.matchesDay(t)
}

func (c *CronSchedule) matchesDay(t time.Time) bool {
	domMatch := c.doms[t.Day()]
	dowMatch := c.dows[int(t.Weekday())]
	if c.domWildcard && c.dowWildcard {
		return true
	}
	if c.domWildcard {
		return dowMatch
	}
	if c.dowWildcard {
		return domMatch
	}
	// Standard Vixie cron: when both dom and dow are restricted, either may match.
	return domMatch || dowMatch
}

// Next returns the earliest scheduled trigger strictly after `after` in `loc`.
// If no match exists within 8 years (e.g. Feb 30), it returns the zero Time.
func (c *CronSchedule) Next(after time.Time, loc *time.Location) time.Time {
	if c == nil {
		return time.Time{}
	}
	if loc == nil {
		loc = time.UTC
	}
	base := after.In(loc)
	t := time.Date(base.Year(), base.Month(), base.Day(), base.Hour(), base.Minute(), 0, 0, loc).Add(time.Minute)
	limit := t.AddDate(8, 0, 0)

	for t.Before(limit) {
		if !c.months[int(t.Month())] {
			t = time.Date(t.Year(), t.Month()+1, 1, 0, 0, 0, 0, loc)
			continue
		}
		if !c.matchesDay(t) {
			t = time.Date(t.Year(), t.Month(), t.Day()+1, 0, 0, 0, 0, loc)
			continue
		}
		if !c.hours[t.Hour()] {
			t = time.Date(t.Year(), t.Month(), t.Day(), t.Hour()+1, 0, 0, 0, loc)
			continue
		}
		if !c.minutes[t.Minute()] {
			t = t.Add(time.Minute)
			continue
		}
		return t
	}
	return time.Time{}
}

// MostRecentSlot returns the most recent scheduled trigger <= `now` in `loc`.
// If no match exists within 8 years, it returns the zero Time.
func (c *CronSchedule) MostRecentSlot(now time.Time, loc *time.Location) time.Time {
	if c == nil {
		return time.Time{}
	}
	if loc == nil {
		loc = time.UTC
	}
	n := now.In(loc)
	t := time.Date(n.Year(), n.Month(), n.Day(), n.Hour(), n.Minute(), 0, 0, loc)
	limit := t.AddDate(-8, 0, 0)

	for !t.Before(limit) {
		if !c.months[int(t.Month())] {
			// Jump to the last minute of the previous month.
			t = time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, loc).Add(-time.Minute)
			continue
		}
		if !c.matchesDay(t) {
			// Jump to 23:59 of the previous day.
			t = time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, loc).Add(-time.Minute)
			continue
		}
		if !c.hours[t.Hour()] {
			// Jump to :59 of the previous hour.
			t = time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), 0, 0, 0, loc).Add(-time.Minute)
			continue
		}
		if !c.minutes[t.Minute()] {
			t = t.Add(-time.Minute)
			continue
		}
		return t
	}
	return time.Time{}
}

// SystemdOnCalendar renders a systemd.time(7) OnCalendar= expression.
func (c *CronSchedule) SystemdOnCalendar() string {
	if c == nil {
		return ""
	}
	dowPrefix := ""
	if !c.dowWildcard {
		var dows []string
		for d := 0; d < 7; d++ {
			if c.dows[d] {
				dows = append(dows, systemdDowNames[d])
			}
		}
		if len(dows) > 0 && len(dows) < 7 {
			dowPrefix = strings.Join(dows, ",") + " "
		}
	}

	monthPart := "*"
	if months := selectedRange(c.months[:], 1, 12); len(months) > 0 && len(months) < 12 {
		monthPart = joinInts(months, "%d")
	}

	domPart := "*"
	if !c.domWildcard {
		if doms := selectedRange(c.doms[:], 1, 31); len(doms) > 0 && len(doms) < 31 {
			domPart = joinInts(doms, "%d")
		}
	}

	hourPart := "*"
	if hrs := selectedRange(c.hours[:], 0, 23); len(hrs) > 0 && len(hrs) < 24 {
		hourPart = joinInts(hrs, "%02d")
	}

	minPart := "*"
	if mins := selectedRange(c.minutes[:], 0, 59); len(mins) > 0 && len(mins) < 60 {
		minPart = joinInts(mins, "%02d")
	}

	return fmt.Sprintf("%s*-%s-%s %s:%s:00", dowPrefix, monthPart, domPart, hourPart, minPart)
}

// LaunchdCalendarIntervals renders structured StartCalendarInterval entries
// suitable for macOS launchd plist XML.
func (c *CronSchedule) LaunchdCalendarIntervals() []LaunchdCalendarInterval {
	if c == nil {
		return nil
	}
	mins := optionalFieldValues(c.minutes[:], 0, 59)
	hrs := optionalFieldValues(c.hours[:], 0, 23)
	months := optionalFieldValues(c.months[:], 1, 12)

	var doms []*int
	if !c.domWildcard {
		doms = optionalFieldValues(c.doms[:], 1, 31)
	} else {
		doms = []*int{nil}
	}

	var dows []*int
	if !c.dowWildcard {
		dows = optionalFieldValues(c.dows[:], 0, 6)
	} else {
		dows = []*int{nil}
	}

	var out []LaunchdCalendarInterval
	// If both dom and dow are restricted, emit two sets (dom-only and dow-only)
	// to preserve standard cron OR semantics in launchd's array of dicts.
	if !c.domWildcard && !c.dowWildcard {
		out = append(out, expandLaunchdProduct(mins, hrs, doms, months, []*int{nil})...)
		out = append(out, expandLaunchdProduct(mins, hrs, []*int{nil}, months, dows)...)
	} else {
		out = append(out, expandLaunchdProduct(mins, hrs, doms, months, dows)...)
	}
	if len(out) == 0 {
		return []LaunchdCalendarInterval{{}}
	}
	return out
}

func expandLaunchdProduct(mins, hrs, doms, months, dows []*int) []LaunchdCalendarInterval {
	out := make([]LaunchdCalendarInterval, 0, len(mins)*len(hrs)*len(doms)*len(months)*len(dows))
	for _, mo := range months {
		for _, dom := range doms {
			for _, dow := range dows {
				for _, hr := range hrs {
					for _, mn := range mins {
						out = append(out, LaunchdCalendarInterval{
							Minute:  mn,
							Hour:    hr,
							Day:     dom,
							Month:   mo,
							Weekday: dow,
						})
					}
				}
			}
		}
	}
	return out
}

func optionalFieldValues(flags []bool, minVal, maxVal int) []*int {
	vals := selectedRange(flags, minVal, maxVal)
	if len(vals) == (maxVal - minVal + 1) {
		return []*int{nil}
	}
	out := make([]*int, 0, len(vals))
	for _, v := range vals {
		vCopy := v
		out = append(out, &vCopy)
	}
	return out
}

func selectedRange(flags []bool, minVal, maxVal int) []int {
	var out []int
	for i := minVal; i <= maxVal && i < len(flags); i++ {
		if flags[i] {
			out = append(out, i)
		}
	}
	sort.Ints(out)
	return out
}

func joinInts(vals []int, format string) string {
	parts := make([]string, len(vals))
	for i, v := range vals {
		parts[i] = fmt.Sprintf(format, v)
	}
	return strings.Join(parts, ",")
}

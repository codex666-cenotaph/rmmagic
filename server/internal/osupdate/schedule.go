package osupdate

import (
	"fmt"
	"regexp"
	"time"
	// Policies name IANA time zones; embed the database so they resolve
	// in minimal container images without /usr/share/zoneinfo.
	_ "time/tzdata"
)

// Schedule kinds of an OS update policy.
const (
	// ScheduleWindow fires on the chosen weekdays (a maintenance window,
	// meant for servers).
	ScheduleWindow = "maintenance_window"
	// ScheduleDaily fires every day (meant for workstations and other
	// endpoints).
	ScheduleDaily = "daily"
)

var startTimeRe = regexp.MustCompile(`^([01][0-9]|2[0-3]):([0-5][0-9])$`)

// Schedule is when a policy runs: windows of Duration starting at Start
// (local time in Location) every day, or on Days (0 = Sunday) only.
type Schedule struct {
	Kind     string
	Days     []int
	Start    string // "HH:MM"
	Duration time.Duration
	Location *time.Location
}

// NewSchedule validates a policy's schedule fields.
func NewSchedule(kind string, days []int, start string, durationMinutes int, timezone string) (Schedule, error) {
	s := Schedule{Kind: kind, Start: start, Duration: time.Duration(durationMinutes) * time.Minute}
	switch kind {
	case ScheduleDaily:
		s.Days = nil
	case ScheduleWindow:
		if len(days) == 0 {
			return s, fmt.Errorf("a maintenance window needs at least one weekday")
		}
		seen := map[int]bool{}
		for _, d := range days {
			if d < 0 || d > 6 {
				return s, fmt.Errorf("weekdays are 0 (Sunday) to 6 (Saturday)")
			}
			if !seen[d] {
				seen[d] = true
				s.Days = append(s.Days, d)
			}
		}
	default:
		return s, fmt.Errorf("schedule_kind must be maintenance_window or daily")
	}
	if !startTimeRe.MatchString(start) {
		return s, fmt.Errorf("start_time must be HH:MM (24-hour)")
	}
	if durationMinutes < 30 || durationMinutes > 1440 {
		return s, fmt.Errorf("duration_minutes must be between 30 and 1440")
	}
	if timezone == "" {
		timezone = "UTC"
	}
	loc, err := time.LoadLocation(timezone)
	if err != nil {
		return s, fmt.Errorf("unknown time zone %q", timezone)
	}
	s.Location = loc
	return s, nil
}

func (s Schedule) runsOn(d time.Weekday) bool {
	if s.Kind == ScheduleDaily {
		return true
	}
	for _, x := range s.Days {
		if time.Weekday(x) == d {
			return true
		}
	}
	return false
}

// startOn is the window start on the local calendar day of t.
func (s Schedule) startOn(t time.Time) time.Time {
	var hh, mm int
	fmt.Sscanf(s.Start, "%d:%d", &hh, &mm)
	y, m, d := t.Date()
	return time.Date(y, m, d, hh, mm, 0, 0, s.Location)
}

// Current returns the window that contains now, if any. Windows are at
// most 24h long, so only today's and yesterday's starts can contain now.
func (s Schedule) Current(now time.Time) (start, end time.Time, ok bool) {
	local := now.In(s.Location)
	for _, day := range []time.Time{local, local.AddDate(0, 0, -1)} {
		st := s.startOn(day)
		if !s.runsOn(st.Weekday()) {
			continue
		}
		if !now.Before(st) && now.Before(st.Add(s.Duration)) {
			return st, st.Add(s.Duration), true
		}
	}
	return time.Time{}, time.Time{}, false
}

// Next returns the start of the next window after now.
func (s Schedule) Next(now time.Time) time.Time {
	local := now.In(s.Location)
	for i := 0; i <= 8; i++ {
		st := s.startOn(local.AddDate(0, 0, i))
		if s.runsOn(st.Weekday()) && st.After(now) {
			return st
		}
	}
	return time.Time{}
}

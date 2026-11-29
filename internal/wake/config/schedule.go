package config

import (
	"fmt"
	"regexp"
	"time"
)

var timestamp = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d{1,9})?(Z|[+-]([01]\d|2[0-3]):[0-5]\d)?$`)

// scheduleTime parses a configured timestamp and rejects ambiguous local times.
func scheduleTime(s string, loc *time.Location) (time.Time, error) {
	parts := timestamp.FindStringSubmatch(s)
	if parts == nil {
		return time.Time{}, fmt.Errorf("at must be an RFC3339 timestamp or a local date and time")
	}
	if parts[2] != "" {
		at, err := time.Parse(time.RFC3339Nano, s)
		if err != nil || at.UTC().Year() < 1 || at.UTC().Year() > 9999 {
			return time.Time{}, fmt.Errorf("invalid timestamp in at")
		}
		return at.UTC(), nil
	}
	const localLayout = "2006-01-02T15:04:05"
	wall, err := time.Parse(localLayout, s)
	if err != nil {
		return time.Time{}, fmt.Errorf("invalid local time in at")
	}
	// A wall time can name zero or two instants at a DST transition. Require an offset for ambiguity.
	var match time.Time
	for probe, end := wall.Add(-48*time.Hour), wall.Add(48*time.Hour); !probe.After(end); {
		local := probe.In(loc)
		_, offset := local.Zone()
		candidate := wall.Add(-time.Duration(offset) * time.Second)
		_, actual := candidate.In(loc).Zone()
		if offset == actual {
			if !match.IsZero() && !match.Equal(candidate) {
				return time.Time{}, fmt.Errorf("ambiguous local time in at; supply an explicit offset")
			}
			match = candidate
		}
		_, next := local.ZoneBounds()
		if next.IsZero() || !next.After(probe) {
			break
		}
		probe = next
	}
	if match.IsZero() || match.Year() < 1 || match.Year() > 9999 {
		return time.Time{}, fmt.Errorf("local time in at does not exist")
	}
	return match, nil
}

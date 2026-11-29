// Package schedule interprets calendar rules and calculates trigger times.
package schedule

import (
	"fmt"
	"strings"
	"time"

	"github.com/robfig/cron/v3"
)

// ParseCron validates a five-field expression and returns its next-occurrence function.
func ParseCron(expression, timezone string) (func(time.Time) time.Time, error) {
	fields := strings.Fields(expression)
	if len(fields) != 5 || strings.ContainsAny(fields[0], "=@") {
		return nil, fmt.Errorf("cron must have five fields without a timezone prefix")
	}
	loc, err := time.LoadLocation(timezone)
	if err != nil {
		return nil, err
	}
	rule, err := cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow).
		Parse("CRON_TZ=" + timezone + " " + strings.Join(fields, " "))
	if err != nil {
		return nil, err
	}
	// robfig treats Local as the input's location; persisted cursors are UTC.
	return func(at time.Time) time.Time {
		local := at.In(loc)
		next := rule.Next(local)
		if next.IsZero() {
			// robfig stops after year+5; consecutive leap days can be eight years apart.
			next = rule.Next(time.Date(local.Year()+5, 1, 1, 0, 0, 0, 0, loc).Add(-time.Second))
		}
		return next.UTC()
	}, nil
}

// Next returns the first occurrence of a fixed or recurring rule.
func Next(at time.Time, expression, timezone string, now time.Time) (time.Time, error) {
	if expression == "" {
		return at, nil
	}
	next, err := ParseCron(expression, timezone)
	if err != nil {
		return time.Time{}, err
	}
	at = next(now)
	if at.IsZero() {
		return at, fmt.Errorf("cron has no matching calendar time")
	}
	return at, nil
}

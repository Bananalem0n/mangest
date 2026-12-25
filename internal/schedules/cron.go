// Package schedules manages recurring cron schedules for tasks and triggers due runs.
package schedules

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	// The zone database is built in, so a schedule's time zone reads the
	// same on every machine mangest runs on.
	_ "time/tzdata"
)

// Cron represents a parsed 5-field cron schedule (minute, hour, day-of-month, month, day-of-week).
type Cron struct {
	minutes uint64 // bits 0..59
	hours   uint32 // bits 0..23
	doms    uint32 // bits 1..31
	months  uint16 // bits 1..12
	dows    uint8  // bits 0..6 (0 = Sunday)
	domStar bool
	dowStar bool
}

var cronShortcuts = map[string]string{
	"@hourly":   "0 * * * *",
	"@daily":    "0 0 * * *",
	"@midnight": "0 0 * * *",
	"@weekly":   "0 0 * * 0",
	"@monthly":  "0 0 1 * *",
}

// ParseCron parses a 5-field UTC cron expression or standard @shortcut.
func ParseCron(raw string) (Cron, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return Cron{}, errors.New("enter a cron expression such as \"0 2 * * *\" or \"@daily\"")
	}
	if expanded, ok := cronShortcuts[strings.ToLower(trimmed)]; ok {
		trimmed = expanded
	}
	fields := strings.Fields(trimmed)
	if len(fields) != 5 {
		return Cron{}, errors.New("cron expression must have 5 fields (minute hour day-of-month month day-of-week) or a shortcut like @daily")
	}
	mins, _, err := parseField(fields[0], 0, 59, false)
	if err != nil {
		return Cron{}, fmt.Errorf("minute field %q: %w", fields[0], err)
	}
	hrs, _, err := parseField(fields[1], 0, 23, false)
	if err != nil {
		return Cron{}, fmt.Errorf("hour field %q: %w", fields[1], err)
	}
	doms, domStar, err := parseField(fields[2], 1, 31, false)
	if err != nil {
		return Cron{}, fmt.Errorf("day-of-month field %q: %w", fields[2], err)
	}
	months, _, err := parseField(fields[3], 1, 12, false)
	if err != nil {
		return Cron{}, fmt.Errorf("month field %q: %w", fields[3], err)
	}
	dows, dowStar, err := parseField(fields[4], 0, 7, true)
	if err != nil {
		return Cron{}, fmt.Errorf("day-of-week field %q: %w", fields[4], err)
	}
	return Cron{
		minutes: mins,
		hours:   uint32(hrs),
		doms:    uint32(doms),
		months:  uint16(months),
		dows:    uint8(dows),
		domStar: domStar,
		dowStar: dowStar,
	}, nil
}

func parseField(field string, minVal, maxVal int, foldSunday bool) (uint64, bool, error) {
	isStar := field == "*" || strings.HasPrefix(field, "*/")
	var mask uint64
	for _, part := range strings.Split(field, ",") {
		if part == "" {
			return 0, false, errors.New("empty list item")
		}
		rangeStr, stepStr, hasStep := strings.Cut(part, "/")
		step := 1
		if hasStep {
			n, err := strconv.Atoi(stepStr)
			if err != nil || n <= 0 {
				return 0, false, errors.New("step must be a positive integer")
			}
			step = n
		}
		var lo, hi int
		if rangeStr == "*" {
			lo, hi = minVal, maxVal
		} else if loStr, hiStr, isRange := strings.Cut(rangeStr, "-"); isRange {
			var err1, err2 error
			lo, err1 = strconv.Atoi(loStr)
			hi, err2 = strconv.Atoi(hiStr)
			if err1 != nil || err2 != nil || lo < minVal || hi > maxVal || lo > hi {
				return 0, false, fmt.Errorf("range must be between %d and %d", minVal, maxVal)
			}
		} else {
			v, err := strconv.Atoi(rangeStr)
			if err != nil || v < minVal || v > maxVal {
				return 0, false, fmt.Errorf("value must be between %d and %d", minVal, maxVal)
			}
			lo = v
			if hasStep {
				hi = maxVal
			} else {
				hi = v
			}
		}
		for v := lo; v <= hi; v += step {
			bit := v
			if foldSunday && bit == 7 {
				bit = 0
			}
			mask |= 1 << uint(bit)
		}
	}
	if mask == 0 {
		return 0, false, errors.New("matches no values")
	}
	return mask, isStar, nil
}

// Next returns the earliest UTC minute strictly after `after` matching c.
func (c Cron) Next(after time.Time) (time.Time, error) {
	return c.NextIn(after, time.UTC)
}

// NextIn returns the earliest minute strictly after `after` whose wall
// clock in loc matches c, in UTC.
//
// The walk is over wall-clock times, carried in UTC so that no day has 23
// or 25 hours, and each match is then placed in loc. ASSUMPTION (not
// ruled): a wall time the clocks skip does not exist, so that day has no
// start at it; a wall time the clocks repeat starts once.
func (c Cron) NextIn(after time.Time, loc *time.Location) (time.Time, error) {
	if loc == nil {
		loc = time.UTC
	}
	local := after.In(loc)
	t := time.Date(local.Year(), local.Month(), local.Day(), local.Hour(), local.Minute(), 0, 0, time.UTC).Add(time.Minute)
	limit := t.AddDate(5, 0, 0)
	for t.Before(limit) {
		if c.months&(1<<uint(t.Month())) == 0 {
			t = time.Date(t.Year(), t.Month()+1, 1, 0, 0, 0, 0, time.UTC)
			continue
		}
		if !c.matchesDay(t) {
			t = time.Date(t.Year(), t.Month(), t.Day()+1, 0, 0, 0, 0, time.UTC)
			continue
		}
		if c.hours&(1<<uint(t.Hour())) == 0 {
			t = time.Date(t.Year(), t.Month(), t.Day(), t.Hour()+1, 0, 0, 0, time.UTC)
			continue
		}
		if c.minutes&(1<<uint(t.Minute())) == 0 {
			t = t.Add(time.Minute)
			continue
		}
		at := time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), 0, 0, loc)
		if w := at.In(loc); w.Day() != t.Day() || w.Hour() != t.Hour() || w.Minute() != t.Minute() || !at.After(after) {
			t = t.Add(time.Minute)
			continue
		}
		return at.UTC(), nil
	}
	return time.Time{}, errors.New("cron expression matches no date in the next 5 years")
}

func (c Cron) matchesDay(t time.Time) bool {
	domMatch := c.doms&(1<<uint(t.Day())) != 0
	dowMatch := c.dows&(1<<uint(t.Weekday())) != 0
	if !c.domStar && !c.dowStar {
		return domMatch || dowMatch
	}
	return domMatch && dowMatch
}

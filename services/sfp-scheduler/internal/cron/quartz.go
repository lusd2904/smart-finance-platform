// Package cron parses RuoYi / Quartz 6–7 field expressions and computes
// next fire times in a named timezone (default Asia/Shanghai).
//
// Field order: second minute hour day-of-month month day-of-week [year]
//
// Supported syntax (covers every analysis sys_job row):
//   - "*" / "?" (unspecified; "?" is treated as unset for day/dow)
//   - lists "7,8,21", ranges "1-5", steps "0/15" / "*/10"
//
// Quartz-only tokens L / W / # are rejected so we do not silently
// mis-schedule. Python MyCronTrigger has partial L/W/# support; none of
// the analysis jobs use those tokens.
package cron

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

const (
	minFields = 6
	maxFields = 7
)

type field struct {
	any    bool
	values map[int]struct{}
}

func (f field) match(v int) bool {
	if f.any {
		return true
	}
	_, ok := f.values[v]
	return ok
}

// Schedule is a parsed Quartz cron in a fixed location.
type Schedule struct {
	Raw      string
	Location *time.Location
	sec      field
	min      field
	hour     field
	dom      field
	month    field
	dow      field
	year     field
	domSet   bool
	dowSet   bool
}

func Parse(expr string, loc *time.Location) (*Schedule, error) {
	expr = strings.TrimSpace(expr)
	if expr == "" {
		return nil, fmt.Errorf("empty cron expression")
	}
	if loc == nil {
		loc = time.UTC
	}
	parts := strings.Fields(expr)
	if len(parts) != minFields && len(parts) != maxFields {
		return nil, fmt.Errorf("wrong number of cron fields: got %d, want 6 or 7", len(parts))
	}
	sec, err := parseField(parts[0], 0, 59, nil, false)
	if err != nil {
		return nil, fmt.Errorf("second: %w", err)
	}
	min, err := parseField(parts[1], 0, 59, nil, false)
	if err != nil {
		return nil, fmt.Errorf("minute: %w", err)
	}
	hour, err := parseField(parts[2], 0, 23, nil, false)
	if err != nil {
		return nil, fmt.Errorf("hour: %w", err)
	}
	dom, domSet, err := parseDayField(parts[3], 1, 31, nil, false)
	if err != nil {
		return nil, fmt.Errorf("day-of-month: %w", err)
	}
	month, err := parseField(parts[4], 1, 12, monthNames, false)
	if err != nil {
		return nil, fmt.Errorf("month: %w", err)
	}
	dow, dowSet, err := parseDayField(parts[5], 0, 7, dowNames, true)
	if err != nil {
		return nil, fmt.Errorf("day-of-week: %w", err)
	}
	year := field{any: true}
	if len(parts) == maxFields {
		year, err = parseField(parts[6], 1970, 2099, nil, false)
		if err != nil {
			return nil, fmt.Errorf("year: %w", err)
		}
	}
	return &Schedule{
		Raw:      expr,
		Location: loc,
		sec:      sec,
		min:      min,
		hour:     hour,
		dom:      dom,
		month:    month,
		dow:      dow,
		year:     year,
		domSet:   domSet,
		dowSet:   dowSet,
	}, nil
}

var monthNames = map[string]int{
	"JAN": 1, "FEB": 2, "MAR": 3, "APR": 4, "MAY": 5, "JUN": 6,
	"JUL": 7, "AUG": 8, "SEP": 9, "OCT": 10, "NOV": 11, "DEC": 12,
}

var dowNames = map[string]int{
	"SUN": 1, "MON": 2, "TUE": 3, "WED": 4, "THU": 5, "FRI": 6, "SAT": 7,
}

func parseFieldValue(raw string, names map[string]int) (int, error) {
	s := strings.ToUpper(strings.TrimSpace(raw))
	if names != nil {
		if v, ok := names[s]; ok {
			return v, nil
		}
	}
	if strings.ContainsAny(s, "LW#") {
		return 0, fmt.Errorf("unsupported Quartz token %q (L/W/# not implemented)", raw)
	}
	return strconv.Atoi(s)
}

func parseDayField(raw string, minV, maxV int, names map[string]int, wrap bool) (field, bool, error) {
	if strings.TrimSpace(raw) == "?" {
		return field{any: true}, false, nil
	}
	f, err := parseField(raw, minV, maxV, names, wrap)
	if err != nil {
		return field{}, false, err
	}
	return f, !f.any, nil
}

func parseField(raw string, minV, maxV int, names map[string]int, wrap bool) (field, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return field{}, fmt.Errorf("empty field")
	}
	if raw == "*" || raw == "?" {
		return field{any: true}, nil
	}
	out := field{values: map[int]struct{}{}}
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			return field{}, fmt.Errorf("empty list item")
		}
		if err := addPart(out.values, part, minV, maxV, names, wrap); err != nil {
			return field{}, err
		}
	}
	if len(out.values) == 0 {
		return field{}, fmt.Errorf("field %q matched no values", raw)
	}
	return out, nil
}

func addPart(dst map[int]struct{}, part string, minV, maxV int, names map[string]int, wrap bool) error {
	step := 1
	rangePart := part
	if i := strings.IndexByte(part, '/'); i >= 0 {
		rangePart = part[:i]
		n, err := strconv.Atoi(part[i+1:])
		if err != nil || n <= 0 {
			return fmt.Errorf("invalid step in %q", part)
		}
		step = n
	}
	start, end := minV, maxV
	switch rangePart {
	case "*", "?":
		// full range with step
	case "":
		return fmt.Errorf("invalid field %q", part)
	default:
		if j := strings.IndexByte(rangePart, '-'); j >= 0 {
			a, err1 := parseFieldValue(rangePart[:j], names)
			b, err2 := parseFieldValue(rangePart[j+1:], names)
			if err1 != nil || err2 != nil {
				if err1 != nil && strings.Contains(err1.Error(), "unsupported Quartz token") {
					return err1
				}
				if err2 != nil && strings.Contains(err2.Error(), "unsupported Quartz token") {
					return err2
				}
				return fmt.Errorf("invalid range %q", rangePart)
			}
			start, end = a, b
		} else {
			n, err := parseFieldValue(rangePart, names)
			if err != nil {
				if strings.Contains(err.Error(), "unsupported Quartz token") {
					return err
				}
				return fmt.Errorf("invalid value %q", rangePart)
			}
			if strings.Contains(part, "/") {
				start, end = n, maxV
			} else {
				start, end = n, n
			}
		}
	}
	if wrap && start > end && start >= minV && start <= maxV && end >= minV && end <= maxV {
		// Circular Quartz day-of-week range (e.g. SAT-SUN / 7-1 or FRI-MON / 6-2).
		sVal := start
		if sVal == 0 {
			sVal = 1
		}
		eVal := end
		if eVal == 0 {
			eVal = 1
		}
		var ring []int
		for v := sVal; v <= 7; v++ {
			ring = append(ring, v)
		}
		for v := 1; v <= eVal; v++ {
			ring = append(ring, v)
		}
		for i := 0; i < len(ring); i += step {
			dst[ring[i]] = struct{}{}
		}
		return nil
	}
	if start < minV || end > maxV || start > end {
		return fmt.Errorf("value out of range %d-%d in %q", minV, maxV, part)
	}
	for v := start; v <= end; v += step {
		dst[v] = struct{}{}
	}
	return nil
}

// Next returns the next fire time strictly after from, in the schedule location.
func (s *Schedule) Next(from time.Time) time.Time {
	t := from.In(s.Location).Add(time.Second).Truncate(time.Second)
	limit := t.AddDate(5, 0, 0)
	for t.Before(limit) {
		if !s.year.match(t.Year()) {
			next := time.Date(t.Year()+1, 1, 1, 0, 0, 0, 0, s.Location)
			if !next.After(t) {
				next = t.Add(time.Hour)
			}
			t = next
			continue
		}
		if !s.month.match(int(t.Month())) {
			next := time.Date(t.Year(), t.Month()+1, 1, 0, 0, 0, 0, s.Location)
			if !next.After(t) {
				next = t.Add(time.Hour)
			}
			t = next
			continue
		}
		if !s.matchDay(t) {
			next := time.Date(t.Year(), t.Month(), t.Day()+1, 0, 0, 0, 0, s.Location)
			if !next.After(t) {
				next = t.Add(time.Hour)
			}
			t = next
			continue
		}
		if !s.hour.match(t.Hour()) {
			next := time.Date(t.Year(), t.Month(), t.Day(), t.Hour()+1, 0, 0, 0, s.Location)
			if !next.After(t) {
				next = t.Add(time.Hour - time.Duration(t.Minute())*time.Minute - time.Duration(t.Second())*time.Second)
			}
			t = next
			continue
		}
		if !s.min.match(t.Minute()) {
			next := time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute()+1, 0, 0, s.Location)
			if !next.After(t) {
				next = t.Add(time.Minute - time.Duration(t.Second())*time.Second)
			}
			t = next
			continue
		}
		if !s.sec.match(t.Second()) {
			t = t.Add(time.Second)
			continue
		}
		if !t.After(from) {
			t = t.Add(time.Second)
			continue
		}
		return t
	}
	return time.Time{}
}

func (s *Schedule) matchDay(t time.Time) bool {
	domOK := s.dom.match(t.Day())
	dowOK := s.matchDow(t.Weekday())
	switch {
	case s.domSet && s.dowSet:
		// Quartz: if both day-of-month and day-of-week are specified, OR them.
		return domOK || dowOK
	case s.domSet:
		return domOK
	case s.dowSet:
		return dowOK
	default:
		return true
	}
}

// Quartz Sunday=1 … Saturday=7; we also accept 0 as Sunday.
func (s *Schedule) matchDow(wd time.Weekday) bool {
	if s.dow.any {
		return true
	}
	quartz := int(wd) + 1 // Sunday=1
	if s.dow.match(quartz) {
		return true
	}
	if wd == time.Sunday && s.dow.match(0) {
		return true
	}
	return false
}

// PrevOrEqual returns the latest fire time at or before from, searching back
// at most lookback. Used for misfire catch-up.
func (s *Schedule) PrevOrEqual(from time.Time, lookback time.Duration) time.Time {
	from = from.In(s.Location)
	start := from.Add(-lookback)
	var prev time.Time
	cursor := start
	for {
		n := s.Next(cursor)
		if n.IsZero() || n.After(from) {
			return prev
		}
		if !n.After(cursor) {
			cursor = cursor.Add(time.Second)
			continue
		}
		prev = n
		cursor = n
	}
}

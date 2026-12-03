// Package cronsched parses and evaluates standard 5-field cron expressions
// with IANA timezones for Drop's unified control-plane scheduler.
package cronsched

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata"
)

const (
	MaxExprLen = 128
	MaxTZLen   = 64
)

var (
	ErrInvalidExpr     = errors.New("invalid cron expression")
	ErrInvalidTimezone = errors.New("invalid timezone")
	ErrNoNextRun       = errors.New("schedule has no future occurrence within 4 years")
)

var aliases = map[string]string{
	"@yearly":   "0 0 1 1 *",
	"@annually": "0 0 1 1 *",
	"@monthly":  "0 0 1 * *",
	"@weekly":   "0 0 * * 0",
	"@daily":    "0 0 * * *",
	"@midnight": "0 0 * * *",
	"@hourly":   "0 * * * *",
}

var monthNames = map[string]int{
	"jan": 1, "feb": 2, "mar": 3, "apr": 4, "may": 5, "jun": 6,
	"jul": 7, "aug": 8, "sep": 9, "oct": 10, "nov": 11, "dec": 12,
}

var dowNames = map[string]int{
	"sun": 0, "mon": 1, "tue": 2, "wed": 3, "thu": 4, "fri": 5, "sat": 6,
}

// Schedule is a parsed 5-field cron expression.
type Schedule struct {
	minute        uint64 // bits 0..59
	hour          uint32 // bits 0..23
	dom           uint32 // bits 1..31
	month         uint16 // bits 1..12
	dow           uint8  // bits 0..6 (0=Sun)
	domRestricted bool
	dowRestricted bool
}

// Parse validates and compiles a 5-field cron expression or standard alias.
func Parse(expr string) (*Schedule, error) {
	expr = strings.TrimSpace(expr)
	if expr == "" || len(expr) > MaxExprLen {
		return nil, fmt.Errorf("%w: must be 1-%d characters", ErrInvalidExpr, MaxExprLen)
	}
	if strings.HasPrefix(expr, "@") {
		expanded, ok := aliases[strings.ToLower(expr)]
		if !ok {
			return nil, fmt.Errorf("%w: unsupported alias %q", ErrInvalidExpr, expr)
		}
		expr = expanded
	}
	fields := strings.Fields(expr)
	if len(fields) != 5 {
		return nil, fmt.Errorf("%w: expected 5 fields (minute hour day month weekday)", ErrInvalidExpr)
	}
	minMask, _, err := parseField(fields[0], 0, 59, nil, false)
	if err != nil {
		return nil, fmt.Errorf("%w: minute: %v", ErrInvalidExpr, err)
	}
	hourMask, _, err := parseField(fields[1], 0, 23, nil, false)
	if err != nil {
		return nil, fmt.Errorf("%w: hour: %v", ErrInvalidExpr, err)
	}
	domMask, domRestricted, err := parseField(fields[2], 1, 31, nil, false)
	if err != nil {
		return nil, fmt.Errorf("%w: day-of-month: %v", ErrInvalidExpr, err)
	}
	monthMask, _, err := parseField(fields[3], 1, 12, monthNames, false)
	if err != nil {
		return nil, fmt.Errorf("%w: month: %v", ErrInvalidExpr, err)
	}
	dowMask, dowRestricted, err := parseField(fields[4], 0, 7, dowNames, true)
	if err != nil {
		return nil, fmt.Errorf("%w: day-of-week: %v", ErrInvalidExpr, err)
	}
	return &Schedule{
		minute:        minMask,
		hour:          uint32(hourMask),
		dom:           uint32(domMask),
		month:         uint16(monthMask),
		dow:           uint8(dowMask),
		domRestricted: domRestricted,
		dowRestricted: dowRestricted,
	}, nil
}

// LoadTimezone validates and loads an IANA timezone name (rejecting "Local").
func LoadTimezone(name string) (*time.Location, error) {
	if name == "" {
		return time.UTC, nil
	}
	if len(name) > MaxTZLen || strings.EqualFold(name, "local") || strings.ContainsAny(name, " \t\r\n\\") || strings.Contains(name, "..") || strings.HasPrefix(name, "/") {
		return nil, fmt.Errorf("%w: %q", ErrInvalidTimezone, name)
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return nil, fmt.Errorf("%w: %q", ErrInvalidTimezone, name)
	}
	return loc, nil
}

func (s *Schedule) matchesDay(month time.Month, day int, dow time.Weekday) bool {
	if (s.month & (1 << uint(month))) == 0 {
		return false
	}
	domMatch := (s.dom & (1 << uint(day))) != 0
	dowMatch := (s.dow & (1 << uint(dow))) != 0
	if s.domRestricted && s.dowRestricted {
		return domMatch || dowMatch
	}
	return domMatch && dowMatch
}

// NextAfter returns the earliest wall-clock occurrence strictly after `after`
// in `loc`. During DST spring-forward gaps, skipped times are shifted forward
// to the transition instant; during fall-back overlaps, repeated wall times
// run once on the first occurrence.
func (s *Schedule) NextAfter(after time.Time, loc *time.Location) (time.Time, error) {
	if loc == nil {
		loc = time.UTC
	}
	t := after.In(loc).Truncate(time.Minute).Add(time.Minute)
	limit := t.AddDate(4, 0, 0)
	for !t.After(limit) {
		if (s.month & (1 << uint(t.Month()))) == 0 {
			t = time.Date(t.Year(), t.Month()+1, 1, 0, 0, 0, 0, loc)
			continue
		}
		if !s.matchesDay(t.Month(), t.Day(), t.Weekday()) {
			t = time.Date(t.Year(), t.Month(), t.Day()+1, 0, 0, 0, 0, loc)
			continue
		}
		if (s.hour & (1 << uint(t.Hour()))) == 0 {
			t = t.Add(time.Duration(60-t.Minute()) * time.Minute)
			continue
		}
		if (s.minute & (1 << uint(t.Minute()))) == 0 {
			t = t.Add(time.Minute)
			continue
		}
		if !t.After(after) {
			t = t.Add(time.Minute)
			continue
		}
		// Deduplicate fall-back repeated wall times: only fire on the first
		// occurrence of an ambiguous local hour.
		earlier := t.Add(-time.Hour)
		if earlier.Hour() == t.Hour() && earlier.Minute() == t.Minute() && earlier.Day() == t.Day() && earlier.Month() == t.Month() {
			t = t.Add(time.Minute)
			continue
		}
		return t.UTC(), nil
	}
	return time.Time{}, ErrNoNextRun
}

// NextN returns up to n upcoming UTC run times strictly after `after`.
func (s *Schedule) NextN(after time.Time, loc *time.Location, n int) ([]time.Time, error) {
	if n <= 0 {
		return nil, nil
	}
	out := make([]time.Time, 0, n)
	cur := after
	for range n {
		next, err := s.NextAfter(cur, loc)
		if err != nil {
			return nil, err
		}
		out = append(out, next)
		cur = next
	}
	return out, nil
}

// MinInterval returns the shortest interval between consecutive runs across a
// sample window (up to 64 transitions) starting from `ref`.
func (s *Schedule) MinInterval(ref time.Time, loc *time.Location) (time.Duration, error) {
	times, err := s.NextN(ref, loc, 64)
	if err != nil {
		return 0, err
	}
	if len(times) < 2 {
		return 24 * time.Hour, nil
	}
	best := times[1].Sub(times[0])
	for i := 2; i < len(times); i++ {
		if d := times[i].Sub(times[i-1]); d < best {
			best = d
		}
	}
	return best, nil
}

func parseField(field string, minVal, maxVal int, names map[string]int, foldSeven bool) (uint64, bool, error) {
	if field == "" {
		return 0, false, errors.New("empty field")
	}
	restricted := !(field == "*" || strings.HasPrefix(field, "*/"))
	var mask uint64
	for part := range strings.SplitSeq(field, ",") {
		if part == "" {
			return 0, false, errors.New("empty list item")
		}
		rangePart, stepPart, hasStep := strings.Cut(part, "/")
		step := 1
		if hasStep {
			n, err := strconv.Atoi(stepPart)
			if err != nil || n < 1 || n > maxVal-minVal+1 {
				return 0, false, fmt.Errorf("bad step %q", stepPart)
			}
			step = n
		}
		var lo, hi int
		switch {
		case rangePart == "*":
			lo, hi = minVal, maxVal
		case strings.Contains(rangePart, "-"):
			a, b, ok := strings.Cut(rangePart, "-")
			if !ok || strings.Contains(b, "-") {
				return 0, false, fmt.Errorf("bad range %q", rangePart)
			}
			var err error
			lo, err = parseAtom(a, minVal, maxVal, names)
			if err != nil {
				return 0, false, err
			}
			hi, err = parseAtom(b, minVal, maxVal, names)
			if err != nil {
				return 0, false, err
			}
			if lo > hi {
				return 0, false, fmt.Errorf("range %d-%d out of order", lo, hi)
			}
		default:
			v, err := parseAtom(rangePart, minVal, maxVal, names)
			if err != nil {
				return 0, false, err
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
			if foldSeven && bit == 7 {
				bit = 0
			}
			mask |= 1 << uint(bit)
		}
	}
	if mask == 0 {
		return 0, false, errors.New("matches nothing")
	}
	return mask, restricted, nil
}

func parseAtom(s string, minVal, maxVal int, names map[string]int) (int, error) {
	if names != nil {
		if v, ok := names[strings.ToLower(s)]; ok {
			return v, nil
		}
	}
	v, err := strconv.Atoi(s)
	if err != nil || v < minVal || v > maxVal {
		return 0, fmt.Errorf("value %q out of range %d..%d", s, minVal, maxVal)
	}
	return v, nil
}

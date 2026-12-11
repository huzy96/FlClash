package script

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// CronSchedule is a parsed 5- or 6-field cron expression in the device's
// local timezone. Supported syntax: `*`, lists, ranges and steps; names and
// macros are deliberately outside the subset.
type CronSchedule struct {
	sec  uint64 // bits 0-59
	min  uint64 // bits 0-59
	hour uint32 // bits 0-23
	dom  uint32 // bits 1-31
	mon  uint16 // bits 1-12
	dow  uint8  // bits 0-6, Sunday is 0

	domStar bool
	dowStar bool
}

// ParseCron reads a 5-field (`min hour dom mon dow`, seconds fixed at 0) or
// 6-field (`sec min hour dom mon dow`) expression.
func ParseCron(expr string) (*CronSchedule, error) {
	fields := strings.Fields(expr)
	switch len(fields) {
	case 5:
		fields = append([]string{"0"}, fields...)
	case 6:
	default:
		return nil, fmt.Errorf("cron expression %q needs 5 or 6 fields", expr)
	}
	schedule := &CronSchedule{}
	if err := parseInto(&schedule.sec, fields[0], 0, 59); err != nil {
		return nil, fmt.Errorf("cron seconds: %w", err)
	}
	if err := parseInto(&schedule.min, fields[1], 0, 59); err != nil {
		return nil, fmt.Errorf("cron minutes: %w", err)
	}
	var hour uint64
	if err := parseInto(&hour, fields[2], 0, 23); err != nil {
		return nil, fmt.Errorf("cron hours: %w", err)
	}
	schedule.hour = uint32(hour)
	var dom uint64
	if err := parseInto(&dom, fields[3], 1, 31); err != nil {
		return nil, fmt.Errorf("cron day-of-month: %w", err)
	}
	schedule.dom = uint32(dom)
	schedule.domStar = fields[3] == "*" || fields[3] == "?"
	var mon uint64
	if err := parseInto(&mon, fields[4], 1, 12); err != nil {
		return nil, fmt.Errorf("cron month: %w", err)
	}
	schedule.mon = uint16(mon)
	dowField := fields[5]
	if dowField == "?" {
		dowField = "*"
	}
	var dow uint64
	if err := parseInto(&dow, dowField, 0, 7); err != nil {
		return nil, fmt.Errorf("cron day-of-week: %w", err)
	}
	// Both 0 and 7 are Sunday; fold 7 into 0.
	if dow&(1<<7) != 0 {
		dow |= 1
		dow &^= 1 << 7
	}
	schedule.dow = uint8(dow)
	schedule.dowStar = dowField == "*"
	return schedule, nil
}

// parseInto sets the bits named by one field: `*`, `*/n`, `a`, `a-b`,
// `a/n` and comma-joined combinations of those.
func parseInto(bits *uint64, field string, lo, hi int) error {
	if field == "" {
		return fmt.Errorf("empty field")
	}
	if field == "?" {
		field = "*"
	}
	for _, part := range strings.Split(field, ",") {
		step := 1
		base := part
		if i := strings.IndexByte(part, '/'); i >= 0 {
			base = part[:i]
			parsed, err := strconv.Atoi(part[i+1:])
			if err != nil || parsed <= 0 {
				return fmt.Errorf("invalid step in %q", part)
			}
			step = parsed
		}
		start, end := lo, hi
		switch {
		case base == "*":
		case strings.Contains(base, "-"):
			bounds := strings.SplitN(base, "-", 2)
			first, err := strconv.Atoi(bounds[0])
			if err != nil {
				return fmt.Errorf("invalid range in %q", part)
			}
			last, err := strconv.Atoi(bounds[1])
			if err != nil {
				return fmt.Errorf("invalid range in %q", part)
			}
			start, end = first, last
		default:
			value, err := strconv.Atoi(base)
			if err != nil {
				return fmt.Errorf("invalid value in %q", part)
			}
			start = value
			if strings.Contains(part, "/") {
				end = hi
			} else {
				end = value
			}
		}
		if start < lo || end > hi || start > end {
			return fmt.Errorf("value out of range in %q", part)
		}
		for v := start; v <= end; v += step {
			*bits |= 1 << v
		}
	}
	return nil
}

// Next returns the first fire time strictly after `after`, evaluated in the
// device's local timezone. A zero time means the expression can never fire
// (for example February 30), which the caller reports as a diagnostic.
func (c *CronSchedule) Next(after time.Time) time.Time {
	t := after.In(time.Local).Add(time.Second).Truncate(time.Second)
	// Field-wise fast-forward, bounded so impossible expressions terminate.
	for guard := 0; guard < 5*366+8; {
		month := int(t.Month())
		if c.mon&(1<<month) == 0 {
			t = time.Date(t.Year(), t.Month()+1, 1, 0, 0, 0, 0, time.Local)
			guard++
			continue
		}
		if !c.dayMatches(t) {
			t = time.Date(t.Year(), t.Month(), t.Day()+1, 0, 0, 0, 0, time.Local)
			guard++
			continue
		}
		if c.hour&(1<<t.Hour()) == 0 {
			t = t.Truncate(time.Hour).Add(time.Hour)
			continue
		}
		if c.min&(1<<t.Minute()) == 0 {
			t = t.Truncate(time.Minute).Add(time.Minute)
			continue
		}
		if c.sec&(1<<t.Second()) == 0 {
			t = t.Add(time.Second)
			continue
		}
		return t
	}
	return time.Time{}
}

// dayMatches follows the cron rule: when both day fields are restricted
// either one may match; otherwise the restricted one must.
func (c *CronSchedule) dayMatches(t time.Time) bool {
	dom := c.dom&(1<<t.Day()) != 0
	dow := c.dow&(1<<int(t.Weekday())) != 0
	switch {
	case c.domStar && c.dowStar:
		return true
	case c.domStar:
		return dow
	case c.dowStar:
		return dom
	default:
		return dom || dow
	}
}

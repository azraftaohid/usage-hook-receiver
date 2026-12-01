package payload

import (
	"fmt"
	"time"
)

// ParseISOOffsetDateTime parses ISO-8601 offset timestamps produced by
// java.time.OffsetDateTime.toString():
//
//	YYYY-MM-DDTHH:MM[:SS[.f{1,9}]](Z|±HH:MM)
//
// Unlike Go's time.RFC3339, seconds (:SS) are optional when seconds and
// fractional seconds are both zero (e.g. "2026-11-29T00:00+06:00" or
// "2026-11-29T00:00Z").
func ParseISOOffsetDateTime(s string) (time.Time, int64, error) {
	// Minimum length is "YYYY-MM-DDTHH:MMZ" (17 chars).
	if len(s) < 17 {
		return time.Time{}, 0, fmt.Errorf("invalid ISO-8601 timestamp %q: too short", s)
	}

	year, ok := parseDigits(s[0:4])
	if !ok || s[4] != '-' {
		return time.Time{}, 0, fmt.Errorf("invalid ISO-8601 timestamp %q: bad year", s)
	}
	month, ok := parseDigits(s[5:7])
	if !ok || month < 1 || month > 12 || s[7] != '-' {
		return time.Time{}, 0, fmt.Errorf("invalid ISO-8601 timestamp %q: bad month", s)
	}
	day, ok := parseDigits(s[8:10])
	if !ok || day < 1 || day > daysInMonth(year, month) {
		return time.Time{}, 0, fmt.Errorf("invalid ISO-8601 timestamp %q: bad day", s)
	}
	if s[10] != 'T' {
		return time.Time{}, 0, fmt.Errorf("invalid ISO-8601 timestamp %q: missing 'T' separator", s)
	}

	hour, ok := parseDigits(s[11:13])
	if !ok || hour > 23 || s[13] != ':' {
		return time.Time{}, 0, fmt.Errorf("invalid ISO-8601 timestamp %q: bad hour", s)
	}
	minute, ok := parseDigits(s[14:16])
	if !ok || minute > 59 {
		return time.Time{}, 0, fmt.Errorf("invalid ISO-8601 timestamp %q: bad minute", s)
	}

	pos := 16
	second := 0
	nsec := 0

	// Optional :SS and optional .fractional (1..9 digits, only allowed when :SS is present).
	if pos < len(s) && s[pos] == ':' {
		if pos+3 > len(s) {
			return time.Time{}, 0, fmt.Errorf("invalid ISO-8601 timestamp %q: truncated seconds", s)
		}
		sec, ok := parseDigits(s[pos+1 : pos+3])
		if !ok || sec > 59 {
			return time.Time{}, 0, fmt.Errorf("invalid ISO-8601 timestamp %q: bad second", s)
		}
		second = sec
		pos += 3

		if pos < len(s) && s[pos] == '.' {
			pos++
			fracStart := pos
			for pos < len(s) && s[pos] >= '0' && s[pos] <= '9' {
				pos++
			}
			fracLen := pos - fracStart
			if fracLen < 1 || fracLen > 9 {
				return time.Time{}, 0, fmt.Errorf("invalid ISO-8601 timestamp %q: fractional seconds must have 1 to 9 digits", s)
			}
			val, _ := parseDigits(s[fracStart:pos])
			for i := fracLen; i < 9; i++ {
				val *= 10
			}
			nsec = val
		}
	}

	// Required timezone offset: 'Z' or '±HH:MM'.
	if pos >= len(s) {
		return time.Time{}, 0, fmt.Errorf("invalid ISO-8601 timestamp %q: missing timezone offset", s)
	}

	var loc *time.Location
	switch s[pos] {
	case 'Z':
		if pos+1 != len(s) {
			return time.Time{}, 0, fmt.Errorf("invalid ISO-8601 timestamp %q: trailing characters after 'Z'", s)
		}
		loc = time.UTC
	case '+', '-':
		if pos+6 != len(s) || s[pos+3] != ':' {
			return time.Time{}, 0, fmt.Errorf("invalid ISO-8601 timestamp %q: malformed numeric offset", s)
		}
		sign := 1
		if s[pos] == '-' {
			sign = -1
		}
		offHour, okH := parseDigits(s[pos+1 : pos+3])
		offMin, okM := parseDigits(s[pos+4 : pos+6])
		if !okH || !okM || offHour > 23 || offMin > 59 {
			return time.Time{}, 0, fmt.Errorf("invalid ISO-8601 timestamp %q: out-of-range offset", s)
		}
		offsetSec := sign * (offHour*3600 + offMin*60)
		loc = time.FixedZone("", offsetSec)
	default:
		return time.Time{}, 0, fmt.Errorf("invalid ISO-8601 timestamp %q: unexpected character %q", s, s[pos])
	}

	t := time.Date(year, time.Month(month), day, hour, minute, second, nsec, loc)
	return t, t.UnixMilli(), nil
}

// ValidateLocalDate checks that s is a valid calendar date in YYYY-MM-DD format.
func ValidateLocalDate(s string) error {
	if len(s) != 10 || s[4] != '-' || s[7] != '-' {
		return fmt.Errorf("invalid date %q: expected YYYY-MM-DD", s)
	}
	year, okY := parseDigits(s[0:4])
	month, okM := parseDigits(s[5:7])
	day, okD := parseDigits(s[8:10])
	if !okY || !okM || !okD || month < 1 || month > 12 || day < 1 || day > daysInMonth(year, month) {
		return fmt.Errorf("invalid calendar date %q", s)
	}
	return nil
}

// ValidateUUID checks the canonical 8-4-4-4-12 hexadecimal UUID format from the schema.
func ValidateUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i := 0; i < 36; i++ {
		c := s[i]
		if i == 8 || i == 13 || i == 18 || i == 23 {
			if c != '-' {
				return false
			}
			continue
		}
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

func parseDigits(s string) (int, bool) {
	if len(s) == 0 {
		return 0, false
	}
	n := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < '0' || c > '9' {
			return 0, false
		}
		n = n*10 + int(c-'0')
	}
	return n, true
}

func daysInMonth(year, month int) int {
	switch month {
	case 1, 3, 5, 7, 8, 10, 12:
		return 31
	case 4, 6, 9, 11:
		return 30
	case 2:
		if (year%4 == 0 && year%100 != 0) || year%400 == 0 {
			return 29
		}
		return 28
	default:
		return 0
	}
}

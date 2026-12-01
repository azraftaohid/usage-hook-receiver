package payload

import (
	"testing"
	"time"
)

func TestParseISOOffsetDateTime(t *testing.T) {
	tests := []struct {
		name        string
		input       string
		wantUTC     time.Time
		wantEpochMs int64
		wantErr     bool
	}{
		{
			name:        "omitted seconds with positive offset",
			input:       "2026-11-29T00:00+06:00",
			wantUTC:     time.Date(2026, 11, 28, 18, 0, 0, 0, time.UTC),
			wantEpochMs: time.Date(2026, 11, 28, 18, 0, 0, 0, time.UTC).UnixMilli(),
		},
		{
			name:        "omitted seconds with negative offset",
			input:       "2026-03-08T00:00-08:00",
			wantUTC:     time.Date(2026, 3, 8, 8, 0, 0, 0, time.UTC),
			wantEpochMs: time.Date(2026, 3, 8, 8, 0, 0, 0, time.UTC).UnixMilli(),
		},
		{
			name:        "omitted seconds with Z",
			input:       "2026-11-29T00:00Z",
			wantUTC:     time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC),
			wantEpochMs: time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC).UnixMilli(),
		},
		{
			name:        "with seconds no fraction",
			input:       "2026-11-29T23:28:32+06:00",
			wantUTC:     time.Date(2026, 11, 29, 17, 28, 32, 0, time.UTC),
			wantEpochMs: time.Date(2026, 11, 29, 17, 28, 32, 0, time.UTC).UnixMilli(),
		},
		{
			name:        "with 1 fractional digit",
			input:       "2026-11-29T23:28:32.5Z",
			wantUTC:     time.Date(2026, 11, 29, 23, 28, 32, 500_000_000, time.UTC),
			wantEpochMs: time.Date(2026, 11, 29, 23, 28, 32, 500_000_000, time.UTC).UnixMilli(),
		},
		{
			name:        "with 3 fractional digits (ms)",
			input:       "2026-11-29T23:28:32.230+06:00",
			wantUTC:     time.Date(2026, 11, 29, 17, 28, 32, 230_000_000, time.UTC),
			wantEpochMs: time.Date(2026, 11, 29, 17, 28, 32, 230_000_000, time.UTC).UnixMilli(),
		},
		{
			name:        "with 9 fractional digits (ns)",
			input:       "2026-11-29T23:28:32.123456789-05:30",
			wantUTC:     time.Date(2026, 11, 30, 4, 58, 32, 123_456_789, time.UTC),
			wantEpochMs: time.Date(2026, 11, 30, 4, 58, 32, 123_000_000, time.UTC).UnixMilli(),
		},
		{
			name:        "leap day valid",
			input:       "2024-02-29T12:30Z",
			wantUTC:     time.Date(2024, 2, 29, 12, 30, 0, 0, time.UTC),
			wantEpochMs: time.Date(2024, 2, 29, 12, 30, 0, 0, time.UTC).UnixMilli(),
		},
		// Invalid cases
		{name: "empty", input: "", wantErr: true},
		{name: "missing offset", input: "2026-11-29T00:00:00", wantErr: true},
		{name: "lowercase t", input: "2026-11-29t00:00Z", wantErr: true},
		{name: "lowercase z", input: "2026-11-29T00:00z", wantErr: true},
		{name: "fraction without seconds", input: "2026-11-29T00:00.123Z", wantErr: true},
		{name: "empty fraction after dot", input: "2026-11-29T00:00:00.Z", wantErr: true},
		{name: "10 fractional digits", input: "2026-11-29T00:00:00.1234567890Z", wantErr: true},
		{name: "non-leap Feb 29", input: "2026-02-29T00:00Z", wantErr: true},
		{name: "invalid month 13", input: "2026-13-01T00:00Z", wantErr: true},
		{name: "invalid hour 24", input: "2026-11-29T24:00Z", wantErr: true},
		{name: "invalid minute 60", input: "2026-11-29T00:60Z", wantErr: true},
		{name: "invalid second 60", input: "2026-11-29T00:00:60Z", wantErr: true},
		{name: "offset missing colon", input: "2026-11-29T00:00+0600", wantErr: true},
		{name: "offset hour 24", input: "2026-11-29T00:00+24:00", wantErr: true},
		{name: "offset min 60", input: "2026-11-29T00:00+06:60", wantErr: true},
		{name: "trailing garbage after Z", input: "2026-11-29T00:00Zextra", wantErr: true},
		{name: "trailing garbage after offset", input: "2026-11-29T00:00+06:00 ", wantErr: true},
		{name: "truncated seconds", input: "2026-11-29T00:00:1Z", wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			gotTime, gotMs, err := ParseISOOffsetDateTime(tc.input)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("ParseISOOffsetDateTime(%q) succeeded (%v), want error", tc.input, gotTime)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseISOOffsetDateTime(%q) unexpected error: %v", tc.input, err)
			}
			if !gotTime.UTC().Equal(tc.wantUTC) {
				t.Errorf("UTC time = %v, want %v", gotTime.UTC(), tc.wantUTC)
			}
			if gotMs != tc.wantEpochMs {
				t.Errorf("epochMs = %d, want %d", gotMs, tc.wantEpochMs)
			}
		})
	}
}

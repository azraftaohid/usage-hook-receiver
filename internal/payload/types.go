package payload

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

const (
	SupportedSchemaVersion = 1
	EventSync              = "usage_hook.sync"
	EventTest              = "usage_hook.test"

	TriggerAuto     = "AUTO"
	TriggerManual   = "MANUAL"
	TriggerBackfill = "BACKFILL"
	TriggerTest     = "TEST"

	DataSourceEvents     = "events"
	DataSourceDailyStats = "daily_stats"

	MaxDaysPerBatch = 7
)

// ValidationError represents a client payload schema/contract violation (HTTP 400).
type ValidationError struct {
	Message string
}

func (e *ValidationError) Error() string {
	return e.Message
}

func validationErr(format string, args ...any) error {
	return &ValidationError{Message: fmt.Sprintf(format, args...)}
}

// Raw JSON wire structures (unknown fields are intentionally ignored for forward compatibility).

type rawEnvelope struct {
	SchemaVersion *int          `json:"schemaVersion"`
	Event         string        `json:"event"`
	SyncID        string        `json:"syncId"`
	Trigger       string        `json:"trigger"`
	SentAt        string        `json:"sentAt"`
	Device        *rawDevice    `json:"device"`
	Timezone      *string       `json:"timezone"`
	Days          *[]rawDay     `json:"days"`
}

type rawDevice struct {
	ID         string `json:"id"`
	Label      string `json:"label"`
	AndroidSDK *int   `json:"androidSdk"`
	AppVersion string `json:"appVersion"`
}

type rawDay struct {
	Date                 string    `json:"date"`
	WindowStart          string    `json:"windowStart"`
	WindowEnd            string    `json:"windowEnd"`
	IsFinal              *bool     `json:"isFinal"`
	TotalScreenOnMs      *int64    `json:"totalScreenOnMs"`
	TotalAppForegroundMs *int64    `json:"totalAppForegroundMs"`
	ScreenOnCount        *int      `json:"screenOnCount"`
	UnlockCount          *int      `json:"unlockCount"`
	Apps                 *[]rawApp `json:"apps"`
	DataSource           string    `json:"dataSource"`
}

type rawApp struct {
	PackageName  string `json:"packageName"`
	AppName      string `json:"appName"`
	ForegroundMs *int64 `json:"foregroundMs"`
	LaunchCount  *int   `json:"launchCount"`
	LastUsedAt   string `json:"lastUsedAt"`
	IsLaunchable *bool  `json:"isLaunchable"`
}

// Validated domain models with parsed UTC epoch-millisecond timestamps.

type Envelope struct {
	SchemaVersion int
	Event         string
	SyncID        string
	Trigger       string
	SentAt        string
	SentEpochMs   int64
	Device        Device
	Timezone      string
	Days          []DayUsage
}

type Device struct {
	ID         string
	Label      string
	AndroidSDK int
	AppVersion string
}

type DayUsage struct {
	Date                 string
	WindowStart          string
	WindowStartEpochMs   int64
	WindowEnd            string
	WindowEndEpochMs     int64
	IsFinal              bool
	TotalScreenOnMs      int64
	TotalAppForegroundMs int64
	ScreenOnCount        int
	UnlockCount          int
	DataSource           string
	Apps                 []AppUsage
}

type AppUsage struct {
	PackageName    string
	AppName        string
	ForegroundMs   int64
	LaunchCount    int
	LastUsedAt     string
	LastUsedEpochMs int64
	IsLaunchable   bool
}

// ParseAndValidate decodes a JSON webhook payload in forward-compatible mode
// (unknown additive fields are ignored), rejects trailing JSON tokens, and
// validates all Usage Hook Webhook Spec v1 invariants.
func ParseAndValidate(body []byte) (*Envelope, error) {
	if len(bytes.TrimSpace(body)) == 0 {
		return nil, validationErr("request body is empty")
	}

	dec := json.NewDecoder(bytes.NewReader(body))
	var raw rawEnvelope
	if err := dec.Decode(&raw); err != nil {
		return nil, validationErr("malformed JSON payload")
	}

	// Reject any trailing tokens/garbage after the first JSON value.
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return nil, validationErr("unexpected trailing data after JSON payload")
	}

	if raw.SchemaVersion == nil {
		return nil, validationErr("missing required field: schemaVersion")
	}
	if *raw.SchemaVersion != SupportedSchemaVersion {
		return nil, validationErr("unsupported schemaVersion: %d", *raw.SchemaVersion)
	}

	if !ValidateUUID(raw.SyncID) {
		return nil, validationErr("invalid or missing syncId")
	}

	_, sentEpochMs, err := ParseISOOffsetDateTime(raw.SentAt)
	if err != nil {
		return nil, validationErr("invalid sentAt timestamp")
	}

	if raw.Device == nil {
		return nil, validationErr("missing required field: device")
	}
	if !ValidateUUID(raw.Device.ID) {
		return nil, validationErr("invalid or missing device.id")
	}
	if strings.TrimSpace(raw.Device.Label) == "" {
		return nil, validationErr("missing or blank device.label")
	}
	if raw.Device.AndroidSDK == nil || *raw.Device.AndroidSDK < 29 {
		return nil, validationErr("device.androidSdk must be an integer >= 29")
	}
	if strings.TrimSpace(raw.Device.AppVersion) == "" {
		return nil, validationErr("missing or blank device.appVersion")
	}

	env := &Envelope{
		SchemaVersion: *raw.SchemaVersion,
		Event:         raw.Event,
		SyncID:        strings.ToLower(raw.SyncID),
		Trigger:       raw.Trigger,
		SentAt:        raw.SentAt,
		SentEpochMs:   sentEpochMs,
		Device: Device{
			ID:         strings.ToLower(raw.Device.ID),
			Label:      raw.Device.Label,
			AndroidSDK: *raw.Device.AndroidSDK,
			AppVersion: raw.Device.AppVersion,
		},
	}

	switch raw.Event {
	case EventTest:
		if raw.Trigger != TriggerTest {
			return nil, validationErr("usage_hook.test requires trigger 'TEST'")
		}
		if raw.Timezone != nil || raw.Days != nil {
			return nil, validationErr("usage_hook.test must not include timezone or days")
		}
		return env, nil

	case EventSync:
		switch raw.Trigger {
		case TriggerAuto, TriggerManual, TriggerBackfill:
		default:
			return nil, validationErr("invalid trigger for usage_hook.sync: %q", raw.Trigger)
		}
		if raw.Timezone == nil || strings.TrimSpace(*raw.Timezone) == "" {
			return nil, validationErr("missing or blank timezone")
		}
		if raw.Days == nil {
			return nil, validationErr("missing required field: days")
		}
		if len(*raw.Days) > MaxDaysPerBatch {
			return nil, validationErr("days batch exceeds maximum of %d items", MaxDaysPerBatch)
		}

		env.Timezone = *raw.Timezone
		days := make([]DayUsage, 0, len(*raw.Days))
		seenDates := make(map[string]struct{}, len(*raw.Days))

		for i, rd := range *raw.Days {
			day, err := validateDay(i, rd)
			if err != nil {
				return nil, err
			}
			if _, exists := seenDates[day.Date]; exists {
				return nil, validationErr("duplicate date in days batch: %s", day.Date)
			}
			seenDates[day.Date] = struct{}{}
			days = append(days, day)
		}
		env.Days = days
		return env, nil

	default:
		return nil, validationErr("unsupported event: %q", raw.Event)
	}
}

func validateDay(idx int, rd rawDay) (DayUsage, error) {
	if err := ValidateLocalDate(rd.Date); err != nil {
		return DayUsage{}, validationErr("days[%d]: invalid date", idx)
	}
	_, startMs, err := ParseISOOffsetDateTime(rd.WindowStart)
	if err != nil {
		return DayUsage{}, validationErr("days[%d]: invalid windowStart", idx)
	}
	_, endMs, err := ParseISOOffsetDateTime(rd.WindowEnd)
	if err != nil {
		return DayUsage{}, validationErr("days[%d]: invalid windowEnd", idx)
	}
	if endMs < startMs {
		return DayUsage{}, validationErr("days[%d]: windowEnd precedes windowStart", idx)
	}
	if rd.IsFinal == nil {
		return DayUsage{}, validationErr("days[%d]: missing isFinal", idx)
	}
	if rd.TotalScreenOnMs == nil || *rd.TotalScreenOnMs < 0 {
		return DayUsage{}, validationErr("days[%d]: invalid totalScreenOnMs", idx)
	}
	if rd.TotalAppForegroundMs == nil || *rd.TotalAppForegroundMs < 0 {
		return DayUsage{}, validationErr("days[%d]: invalid totalAppForegroundMs", idx)
	}
	if rd.ScreenOnCount == nil || *rd.ScreenOnCount < 0 {
		return DayUsage{}, validationErr("days[%d]: invalid screenOnCount", idx)
	}
	if rd.UnlockCount == nil || *rd.UnlockCount < 0 {
		return DayUsage{}, validationErr("days[%d]: invalid unlockCount", idx)
	}
	if rd.Apps == nil {
		return DayUsage{}, validationErr("days[%d]: missing apps array", idx)
	}
	switch rd.DataSource {
	case DataSourceEvents, DataSourceDailyStats:
	default:
		return DayUsage{}, validationErr("days[%d]: invalid dataSource %q", idx, rd.DataSource)
	}
	if rd.DataSource == DataSourceDailyStats && !*rd.IsFinal {
		return DayUsage{}, validationErr("days[%d]: dataSource 'daily_stats' requires isFinal=true", idx)
	}

	apps := make([]AppUsage, 0, len(*rd.Apps))
	seenPkgs := make(map[string]struct{}, len(*rd.Apps))
	for j, ra := range *rd.Apps {
		if strings.TrimSpace(ra.PackageName) == "" {
			return DayUsage{}, validationErr("days[%d].apps[%d]: missing packageName", idx, j)
		}
		if _, dup := seenPkgs[ra.PackageName]; dup {
			return DayUsage{}, validationErr("days[%d]: duplicate packageName %q", idx, ra.PackageName)
		}
		seenPkgs[ra.PackageName] = struct{}{}

		if strings.TrimSpace(ra.AppName) == "" {
			return DayUsage{}, validationErr("days[%d].apps[%d]: missing appName", idx, j)
		}
		if ra.ForegroundMs == nil || *ra.ForegroundMs < 0 {
			return DayUsage{}, validationErr("days[%d].apps[%d]: invalid foregroundMs", idx, j)
		}
		if ra.LaunchCount == nil || *ra.LaunchCount < 0 {
			return DayUsage{}, validationErr("days[%d].apps[%d]: invalid launchCount", idx, j)
		}
		_, lastUsedMs, err := ParseISOOffsetDateTime(ra.LastUsedAt)
		if err != nil {
			return DayUsage{}, validationErr("days[%d].apps[%d]: invalid lastUsedAt", idx, j)
		}
		if ra.IsLaunchable == nil {
			return DayUsage{}, validationErr("days[%d].apps[%d]: missing isLaunchable", idx, j)
		}

		apps = append(apps, AppUsage{
			PackageName:     ra.PackageName,
			AppName:         ra.AppName,
			ForegroundMs:    *ra.ForegroundMs,
			LaunchCount:     *ra.LaunchCount,
			LastUsedAt:      ra.LastUsedAt,
			LastUsedEpochMs: lastUsedMs,
			IsLaunchable:    *ra.IsLaunchable,
		})
	}

	return DayUsage{
		Date:                 rd.Date,
		WindowStart:          rd.WindowStart,
		WindowStartEpochMs:   startMs,
		WindowEnd:            rd.WindowEnd,
		WindowEndEpochMs:     endMs,
		IsFinal:              *rd.IsFinal,
		TotalScreenOnMs:      *rd.TotalScreenOnMs,
		TotalAppForegroundMs: *rd.TotalAppForegroundMs,
		ScreenOnCount:        *rd.ScreenOnCount,
		UnlockCount:          *rd.UnlockCount,
		DataSource:           rd.DataSource,
		Apps:                 apps,
	}, nil
}

// IsValidationError reports whether err is a *ValidationError.
func IsValidationError(err error) bool {
	var ve *ValidationError
	return errors.As(err, &ve)
}

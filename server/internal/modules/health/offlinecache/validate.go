package offlinecache

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// MaxSummaryPayloadBytes is the hard upper bound for a single PUT /offline-cache/summary payload (256 KiB).
const MaxSummaryPayloadBytes = 256 << 10

const (
	maxFutureSkew = 5 * time.Minute
	maxWindowDays = 90
	maxTimeZone   = 128
)

type metricBound struct {
	minVal    float64
	maxVal    float64
	strictMin bool
	isObject  bool
}

// allowedMetrics mirrors Apple's HealthTool.swift 12 daily summary metrics with strict type & range bounds.
var allowedMetrics = map[string]metricBound{
	"steps":              {minVal: 0, maxVal: 200000},
	"distance":           {minVal: 0, maxVal: 500000},
	"active_energy":      {minVal: 0, maxVal: 50000},
	"resting_energy":     {minVal: 0, maxVal: 50000},
	"dietary_energy":     {minVal: 0, maxVal: 50000},
	"protein":            {minVal: 0, maxVal: 10000},
	"carbs":              {minVal: 0, maxVal: 10000},
	"fat":                {minVal: 0, maxVal: 10000},
	"weight":             {minVal: 0, maxVal: 500, strictMin: true},
	"resting_heart_rate": {minVal: 0, maxVal: 300, strictMin: true},
	"sleep":              {minVal: 0, maxVal: 24},
	"heart_rate":         {minVal: 0, maxVal: 300, strictMin: true, isObject: true},
}

// IsAllowedMetric reports whether name is one of the 12 supported daily health summary metrics.
func IsAllowedMetric(name string) bool {
	_, ok := allowedMetrics[name]
	return ok
}

type summaryUploadPayload struct {
	AsOf       string                                `json:"as_of"`
	TimeZone   string                                `json:"time_zone"`
	WindowDays int                                   `json:"window_days"`
	Metrics    []string                              `json:"metrics"`
	Rows       map[string]map[string]json.RawMessage `json:"rows"`
}

type validatedSummary struct {
	AsOf          time.Time
	ExpiresAt     time.Time
	TimeZone      string
	WindowDays    int
	Metrics       []string
	RowsJSON      json.RawMessage
	ContentSHA256 []byte
	PayloadBytes  int
}

func validateSummaryUpload(body []byte, now time.Time) (validatedSummary, error) {
	if len(body) < 2 || len(body) > MaxSummaryPayloadBytes {
		return validatedSummary{}, errors.New("payload size out of bounds")
	}
	var p summaryUploadPayload
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return validatedSummary{}, errors.New("invalid json payload")
	}
	if err := dec.Decode(new(any)); !errors.Is(err, io.EOF) {
		return validatedSummary{}, errors.New("trailing json content")
	}

	asOf, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(p.AsOf))
	if err != nil {
		return validatedSummary{}, errors.New("invalid as_of timestamp")
	}
	asOf = asOf.UTC()
	now = now.UTC()
	if asOf.After(now.Add(maxFutureSkew)) {
		return validatedSummary{}, errors.New("as_of is in the future")
	}
	if now.Sub(asOf) > assistantwire.HealthOfflineCacheTTL {
		return validatedSummary{}, errors.New("snapshot exceeds 48h TTL")
	}
	if p.WindowDays < 1 || p.WindowDays > maxWindowDays {
		return validatedSummary{}, errors.New("window_days out of bounds")
	}
	tz := strings.TrimSpace(p.TimeZone)
	if len(tz) > maxTimeZone {
		return validatedSummary{}, errors.New("time_zone too long")
	}
	loc := time.UTC
	if tz != "" {
		loaded, err := time.LoadLocation(tz)
		if err != nil {
			return validatedSummary{}, errors.New("invalid time_zone")
		}
		loc = loaded
	}

	if len(p.Metrics) == 0 || len(p.Metrics) > len(allowedMetrics) {
		return validatedSummary{}, errors.New("invalid metrics list")
	}
	seenMetrics := make(map[string]bool, len(p.Metrics))
	metrics := make([]string, 0, len(p.Metrics))
	for _, m := range p.Metrics {
		if !IsAllowedMetric(m) || seenMetrics[m] {
			return validatedSummary{}, errors.New("unknown or duplicate metric")
		}
		seenMetrics[m] = true
		metrics = append(metrics, m)
	}

	if p.Rows == nil {
		return validatedSummary{}, errors.New("rows object is required")
	}
	if len(p.Rows) > maxWindowDays {
		return validatedSummary{}, errors.New("too many day rows")
	}
	lastAllowedDay := asOf.In(loc).Format("2006-01-02")

	normalizedRows := make(map[string]map[string]any, len(p.Rows))
	for day, dayMetrics := range p.Rows {
		if len(day) != 10 {
			return validatedSummary{}, errors.New("invalid date key")
		}
		parsedDay, err := time.Parse("2006-01-02", day)
		if err != nil || parsedDay.Format("2006-01-02") != day {
			return validatedSummary{}, errors.New("invalid calendar date")
		}
		if day > lastAllowedDay {
			return validatedSummary{}, errors.New("row date is after as_of")
		}
		if dayMetrics == nil {
			return validatedSummary{}, errors.New("invalid row map")
		}
		normDay := make(map[string]any, len(dayMetrics))
		for metric, rawVal := range dayMetrics {
			if !seenMetrics[metric] {
				return validatedSummary{}, errors.New("undeclared metric in rows")
			}
			bound, ok := allowedMetrics[metric]
			if !ok {
				return validatedSummary{}, errors.New("unknown metric in rows")
			}
			val, err := validateMetricValue(metric, bound, rawVal)
			if err != nil {
				return validatedSummary{}, err
			}
			normDay[metric] = val
		}
		normalizedRows[day] = normDay
	}

	canonicalRows, err := json.Marshal(normalizedRows)
	if err != nil {
		return validatedSummary{}, errors.New("failed to encode normalized rows")
	}
	if len(canonicalRows) > MaxSummaryPayloadBytes {
		return validatedSummary{}, errors.New("normalized rows exceed size limit")
	}

	sortedMetrics := slices.Clone(metrics)
	slices.Sort(sortedMetrics)
	digest := computeContentSHA256(tz, p.WindowDays, sortedMetrics, canonicalRows)

	return validatedSummary{
		AsOf:          asOf,
		ExpiresAt:     asOf.Add(assistantwire.HealthOfflineCacheTTL),
		TimeZone:      tz,
		WindowDays:    p.WindowDays,
		Metrics:       metrics,
		RowsJSON:      canonicalRows,
		ContentSHA256: digest,
		PayloadBytes:  len(body),
	}, nil
}

func validateMetricValue(metric string, bound metricBound, raw json.RawMessage) (any, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, fmt.Errorf("invalid %s value", metric)
	}
	if bound.isObject {
		return validateHeartRateValue(trimmed, bound)
	}
	return validateScalarValue(metric, trimmed, bound)
}

func validateScalarValue(metric string, raw []byte, bound metricBound) (float64, error) {
	if raw[0] == '"' || raw[0] == '{' || raw[0] == '[' || raw[0] == 't' || raw[0] == 'f' {
		return 0, fmt.Errorf("invalid %s scalar type", metric)
	}
	var v float64
	if err := json.Unmarshal(raw, &v); err != nil {
		return 0, fmt.Errorf("invalid %s number", metric)
	}
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, fmt.Errorf("non-finite %s value", metric)
	}
	if bound.strictMin {
		if v <= bound.minVal || v > bound.maxVal {
			return 0, fmt.Errorf("%s out of range", metric)
		}
	} else {
		if v < bound.minVal || v > bound.maxVal {
			return 0, fmt.Errorf("%s out of range", metric)
		}
	}
	return v, nil
}

type heartRateValue struct {
	Average *float64 `json:"average"`
	Min     *float64 `json:"min,omitempty"`
	Max     *float64 `json:"max,omitempty"`
}

func validateHeartRateValue(raw []byte, bound metricBound) (heartRateValue, error) {
	if raw[0] != '{' {
		return heartRateValue{}, errors.New("heart_rate must be an object")
	}
	var hr heartRateValue
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&hr); err != nil {
		return heartRateValue{}, errors.New("invalid heart_rate object")
	}
	if err := dec.Decode(new(any)); !errors.Is(err, io.EOF) {
		return heartRateValue{}, errors.New("trailing heart_rate json")
	}
	if hr.Average == nil {
		return heartRateValue{}, errors.New("heart_rate average is required")
	}
	validBPM := func(v float64) bool {
		return !math.IsNaN(v) && !math.IsInf(v, 0) && v > bound.minVal && v <= bound.maxVal
	}
	if !validBPM(*hr.Average) {
		return heartRateValue{}, errors.New("heart_rate average out of range")
	}
	if hr.Min != nil {
		if !validBPM(*hr.Min) || *hr.Min > *hr.Average {
			return heartRateValue{}, errors.New("heart_rate min out of range")
		}
	}
	if hr.Max != nil {
		if !validBPM(*hr.Max) || *hr.Max < *hr.Average {
			return heartRateValue{}, errors.New("heart_rate max out of range")
		}
	}
	if hr.Min != nil && hr.Max != nil && *hr.Min > *hr.Max {
		return heartRateValue{}, errors.New("heart_rate min exceeds max")
	}
	return hr, nil
}

func computeContentSHA256(timeZone string, windowDays int, sortedMetrics []string, canonicalRows []byte) []byte {
	h := sha256.New()
	envelope, _ := json.Marshal(struct {
		TimeZone   string          `json:"time_zone"`
		WindowDays int             `json:"window_days"`
		Metrics    []string        `json:"metrics"`
		Rows       json.RawMessage `json:"rows"`
	}{
		TimeZone:   timeZone,
		WindowDays: windowDays,
		Metrics:    sortedMetrics,
		Rows:       canonicalRows,
	})
	h.Write(envelope)
	return h.Sum(nil)
}

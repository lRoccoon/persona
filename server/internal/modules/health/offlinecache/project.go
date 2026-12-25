package offlinecache

import (
	"encoding/json"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

const timeRFC3339 = time.RFC3339

type summaryToolArgs struct {
	Metrics []string `json:"metrics"`
	Days    *int     `json:"days"`
}

// ProjectSummary projects one cached snapshot into a phone_health_summary-shaped ToolResult
// carrying source="hub_cache", as_of, partial on the final day, and sanitized cached_device.
// Returns (ToolResult{}, false) when expired, arguments are invalid, or no rows fall within the window.
func ProjectSummary(rec *assistantwire.HealthOfflineSnapshotRecord, rawArgs json.RawMessage, now time.Time) (proto.ToolResult, bool) {
	if rec == nil {
		return proto.ToolResult{}, false
	}
	now = now.UTC()
	if now.Sub(rec.AsOf.UTC()) > assistantwire.HealthOfflineCacheTTL || !rec.ExpiresAt.UTC().After(now) {
		return proto.ToolResult{}, false
	}

	requested, days, ok := parseSummaryToolArgs(rawArgs)
	if !ok {
		return proto.ToolResult{}, false
	}

	loc := time.UTC
	if tz := strings.TrimSpace(rec.TimeZone); tz != "" {
		if loaded, err := time.LoadLocation(tz); err == nil {
			loc = loaded
		}
	}

	var rows map[string]map[string]json.RawMessage
	if err := json.Unmarshal(rec.RowsJSON, &rows); err != nil || len(rows) == 0 {
		return proto.ToolResult{}, false
	}

	end := rec.AsOf.In(loc)
	y, m, d := end.Date()
	start := time.Date(y, m, d-(days-1), 0, 0, 0, 0, loc)
	firstDay := start.Format("2006-01-02")
	lastDay := end.Format("2006-01-02")

	var matchedDays []string
	keptByDay := make(map[string]map[string]json.RawMessage)
	for day, metricsMap := range rows {
		if day < firstDay || day > lastDay {
			continue
		}
		kept := make(map[string]json.RawMessage, len(requested))
		for _, metric := range requested {
			if val, exists := metricsMap[metric]; exists && len(val) > 0 {
				kept[metric] = val
			}
		}
		if len(kept) > 0 {
			matchedDays = append(matchedDays, day)
			keptByDay[day] = kept
		}
	}
	if len(matchedDays) == 0 {
		return proto.ToolResult{}, false
	}
	slices.Sort(matchedDays)

	data := make([]map[string]any, 0, len(matchedDays))
	for _, day := range matchedDays {
		row := make(map[string]any, len(keptByDay[day])+2)
		row["date"] = day
		for metric, rawVal := range keptByDay[day] {
			row[metric] = rawVal
		}
		if day == lastDay {
			row["partial"] = true
		}
		data = append(data, row)
	}

	cachedDevice := sanitizeDeviceName(rec.DeviceName)
	if cachedDevice == "" {
		cachedDevice = "iPhone"
	}

	out := struct {
		Start        string           `json:"start"`
		End          string           `json:"end"`
		Days         int              `json:"days"`
		Metrics      []string         `json:"metrics"`
		Data         []map[string]any `json:"data"`
		Source       string           `json:"source"`
		AsOf         string           `json:"as_of"`
		CachedDevice string           `json:"cached_device"`
	}{
		Start:        start.Format(timeRFC3339),
		End:          end.Format(timeRFC3339),
		Days:         days,
		Metrics:      requested,
		Data:         data,
		Source:       "hub_cache",
		AsOf:         end.Format(timeRFC3339),
		CachedDevice: cachedDevice,
	}
	encoded, err := json.Marshal(out)
	if err != nil {
		return proto.ToolResult{}, false
	}
	return proto.TextResult(string(encoded), false), true
}

func parseSummaryToolArgs(raw json.RawMessage) ([]string, int, bool) {
	var in summaryToolArgs
	if len(strings.TrimSpace(string(raw))) > 0 {
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, 0, false
		}
	}
	days := 7
	if in.Days != nil {
		days = *in.Days
		if days < 1 {
			days = 1
		}
		if days > maxWindowDays {
			days = maxWindowDays
		}
	}
	var requested []string
	for _, m := range in.Metrics {
		if !IsAllowedMetric(m) {
			return nil, 0, false
		}
		if !slices.Contains(requested, m) {
			requested = append(requested, m)
		}
	}
	if len(requested) == 0 {
		requested = []string{"steps"}
	}
	return requested, days, true
}

// sanitizeDeviceName removes control characters and caps length for safe model-facing output.
func sanitizeDeviceName(name string) string {
	var b strings.Builder
	b.Grow(len(name))
	for _, r := range strings.TrimSpace(name) {
		if unicode.IsControl(r) {
			continue
		}
		b.WriteRune(r)
		if b.Len() >= 64 {
			break
		}
	}
	return strings.TrimSpace(b.String())
}

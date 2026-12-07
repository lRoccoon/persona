package cachemonitor

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/i18n"
)

const (
	PageID     = "cache"
	OverviewID = "summary"
)

func (m *monitor) view(ctx context.Context, p wire.UIParams, dirs []string, allowed bool) *wire.View {
	selected, detail := strings.CutSuffix(p.State, ":detail")
	card := p.Contribution == OverviewID
	if p.Action == "window" {
		selected = p.Values["window"]
	}
	if p.Action == "detail" {
		detail = true // clients without push support call the action
	}
	if p.Action == "back" {
		detail = false
	}
	index := slices.IndexFunc(windows[:], func(w window) bool { return w.id == selected })
	if card || index < 0 {
		index = 1
	}
	l := i18n.Resolve(p.Locale)
	var s *snapshot
	if allowed {
		s = m.snapshot(ctx, dirs)
	}
	return draw(l, index, card, detail && !card, s)
}

func draw(l i18n.Lang, index int, card, detail bool, data *snapshot) *wire.View {
	id := windows[index].id
	v := &wire.View{Title: i18n.T(l, "hub-cache_monitor.name"), State: id, RefreshAfter: int(ttl.Seconds())}
	if !card {
		v.Tabs = &wire.Tabs{Name: "window", Value: id, Action: wire.Action{ID: "window", Submit: true}}
		for _, w := range windows {
			v.Tabs.Items = append(v.Tabs.Items, wire.Tab{Value: w.id})
		}
	}
	if detail {
		v.Title = i18n.T(l, "hub-cache_monitor.details")
		v.State += ":detail"
	}
	if data == nil || data.err != nil {
		v.Sections = []wire.Section{{Items: []wire.Component{{Type: wire.ComponentText, Text: i18n.T(l, "hub-cache_monitor.unavailable")}}}}
		return v
	}
	s := data.samples[index]
	if s.total.steps == 0 {
		v.Sections = []wire.Section{{Items: []wire.Component{{Type: wire.ComponentText, Text: i18n.T(l, "hub-cache_monitor.empty")}}}}
		return v
	}
	if detail {
		v.Sections = details(l, s)
		return v
	}
	v.Sections = append(v.Sections, summary(l, s.total))
	if card {
		v.Title = i18n.T(l, "hub-cache_monitor.overview")
		return v
	}
	v.Sections[0].Link = &wire.SectionLink{Title: i18n.T(l, "hub-cache_monitor.details"), Action: wire.Action{
		ID: "detail", Push: &wire.Push{State: id + ":detail"},
	}}
	v.Sections = append(v.Sections, engines(l, s)...)
	return v
}

func summary(l i18n.Lang, m metrics) wire.Section {
	hit, hasInput := m.hit()
	label := i18n.T(l, "hub-cache_monitor.hit")
	value := wire.Component{Type: wire.ComponentMetric, Label: label, Value: percent(m)}
	steps := wire.Component{Type: wire.ComponentText, Style: wire.TextStyleSecondary, Text: i18n.T(l, "hub-cache_monitor.summary",
		i18n.Args{"steps": count(m.steps), "cold": count(m.cold)})}
	items := []wire.Component{value, steps}
	if hasInput {
		badge, tone := i18n.T(l, "hub-cache_monitor.at_target"), wire.TonePositive
		if hit < 0.9 {
			badge, tone = i18n.T(l, "hub-cache_monitor.below_target"), wire.ToneDanger
		}
		items[0].Tone = tone
		items = append(items, wire.Component{Type: wire.ComponentRow, Title: i18n.T(l, "hub-cache_monitor.target"),
			Badge: &wire.Badge{Text: badge, Tone: tone}})
	}
	return wire.Section{Items: items}
}

func percent(m metrics) string {
	ratio, ok := m.hit()
	if !ok {
		return "—"
	}
	return fmt.Sprintf("%.1f%%", 100*ratio)
}

func count(n int64) string { return strconv.FormatInt(n, 10) }

func modelLabel(l i18n.Lang, g group) string {
	if g.model != "" {
		return g.model
	}
	return i18n.T(l, "hub-cache_monitor.other_models")
}

func progress(l i18n.Lang, label string, m metrics) wire.Component {
	detail := i18n.T(l, "hub-cache_monitor.steps", i18n.Args{"count": count(m.steps)})
	ratio, ok := m.hit()
	if !ok {
		return wire.Component{Type: wire.ComponentMetric, Label: label, Value: "—", Detail: detail}
	}
	tone := wire.TonePositive
	if ratio < 0.9 {
		tone = wire.ToneDanger
	}
	detail = i18n.T(l, "hub-cache_monitor.progress", i18n.Args{"hit": percent(m), "steps": count(m.steps)})
	return wire.Component{Type: wire.ComponentProgress, Label: label, Detail: detail, Ratio: &ratio, Tone: tone}
}

func engines(l i18n.Lang, s sample) []wire.Section {
	chart := wire.Component{Type: wire.ComponentChart, Kind: wire.ChartKindBar, Series: []wire.ChartSeries{
		{Name: i18n.T(l, "hub-cache_monitor.fresh_input")},
		{Name: i18n.T(l, "hub-cache_monitor.cache_write")},
		{Name: i18n.T(l, "hub-cache_monitor.cache_read")},
	}}
	names := slices.Sorted(maps.Keys(s.engines))
	groups := sortedGroups(s)
	out := []wire.Section{{Title: i18n.T(l, "hub-cache_monitor.by_engine"), Items: []wire.Component{chart}}}
	for _, engine := range names {
		total := s.engines[engine].total
		for i, value := range [...]int64{total.input, total.write, total.read} {
			series := &chart.Series[i]
			series.Points = append(series.Points, wire.ChartPoint{Label: engine, Value: float64(value), Display: i18n.TokenCount(value)})
		}
		out[0].Items = append(out[0].Items, progress(l, engine, total))
		section := wire.Section{Title: engine}
		for _, g := range groups {
			if g.engine == engine {
				section.Items = append(section.Items, progress(l, modelLabel(l, g), s.groups[g]))
			}
		}
		out = append(out, section)
	}
	out[0].Items[0] = chart
	return out
}

func details(l i18n.Lang, s sample) []wire.Section {
	intervals := [...]string{i18n.T(l, "hub-cache_monitor.first_step"), "≤1m", "1–5m", "5–10m", "10–60m", ">60m"}
	matrix := wire.Component{Type: wire.ComponentTable, Columns: []wire.TableColumn{{Title: i18n.T(l, "hub-cache_monitor.gap")}}}
	for _, engine := range slices.Sorted(maps.Keys(s.engines)) {
		matrix.Columns = append(matrix.Columns, wire.TableColumn{Title: engine})
	}
	all := wire.Component{Type: wire.ComponentTable, Columns: []wire.TableColumn{
		{Title: i18n.T(l, "hub-cache_monitor.gap")}, {Title: i18n.T(l, "hub-cache_monitor.hit")},
		{Title: i18n.T(l, "hub-cache_monitor.step_count")}, {Title: i18n.T(l, "hub-cache_monitor.cold_wakes")},
	}}
	for i, gap := range intervals {
		m := s.gaps[i]
		all.Rows = append(all.Rows, []string{gap, percent(m), count(m.steps), count(m.cold)})
		row := []string{gap}
		for _, col := range matrix.Columns[1:] {
			row = append(row, percent(s.engines[col.Title].gaps[i]))
		}
		matrix.Rows = append(matrix.Rows, row)
	}
	cold := wire.Component{Type: wire.ComponentTable, Columns: []wire.TableColumn{
		{Title: i18n.T(l, "hub-cache_monitor.engine")}, {Title: i18n.T(l, "hub-cache_monitor.model")},
		{Title: i18n.T(l, "hub-cache_monitor.cold_wakes")}, {Title: i18n.T(l, "hub-cache_monitor.fresh_input")},
	}}
	for _, g := range sortedGroups(s) {
		if m := s.groups[g]; m.cold > 0 {
			cold.Rows = append(cold.Rows, []string{g.engine, modelLabel(l, g), count(m.cold), i18n.TokenCount(m.coldInput)})
		}
	}
	// The protocol limits each table to 100 rows.
	var coldItems []wire.Component
	for rows := range slices.Chunk(cold.Rows, 100) {
		table := cold
		table.Rows = rows
		coldItems = append(coldItems, table)
	}
	if len(coldItems) == 0 {
		coldItems = []wire.Component{{Type: wire.ComponentText, Text: i18n.T(l, "hub-cache_monitor.no_cold_wakes")}}
	}
	return []wire.Section{
		{Title: i18n.T(l, "hub-cache_monitor.intervals"), Items: []wire.Component{all, matrix}},
		{Title: i18n.T(l, "hub-cache_monitor.cold_wakes"), Footer: i18n.T(l, "hub-cache_monitor.cold_definition"), Items: coldItems},
		{Items: []wire.Component{{Type: wire.ComponentButton, Title: i18n.T(l, "hub-cache_monitor.back"), Action: &wire.Action{ID: "back"}}}},
	}
}

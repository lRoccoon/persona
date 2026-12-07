package cachemonitor

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/tokenuse"
)

func TestProtocolViewsUseLocalizedSafeAggregates(t *testing.T) {
	end := time.Date(2026, 1, 1, 1, 0, 0, 0, time.UTC)
	const private = "private-model-example@example.invalid"
	records := []tokenuse.Record{
		fixtureStep(t, end.Add(-2*time.Minute), "agy", "/private/session", "one", "gemini-2.5-pro", `{"cacheRead":100}`),
		fixtureStep(t, end.Add(-time.Minute), "agy", "/private/session", "/private/request", private, `{"input":50000}`),
		fixtureStep(t, end.Add(-time.Minute), "claude", "empty", "zero", "", ""),
	}
	m := &monitor{now: func() time.Time { return end }, prepare: prepareTestScan(func(context.Context, time.Time, time.Time) ([]tokenuse.Record, error) {
		return records, nil
	})}
	for _, tc := range []struct {
		locale, title, detail, first, other string
	}{
		{"en-US", "Prompt cache · 24h", "Step intervals and cold wakes", "First step", "Other models"},
		{"zh-Hans", "提示词缓存 · 24 小时", "步间隔与冷唤醒", "首步", "其他模型"},                // i18n-ignore
		{"ja", "プロンプトキャッシュ · 24 時間", "ステップ間隔とコールドウェイク", "初回ステップ", "その他のモデル"}, // i18n-ignore
	} {
		t.Run(tc.locale, func(t *testing.T) {
			card := m.view(t.Context(), wire.UIParams{Locale: tc.locale, Contribution: OverviewID, State: "7d:detail"}, nil, true)
			if card.Title != tc.title || card.State != "24h" || card.Tabs != nil {
				t.Fatalf("overview card: %+v", card)
			}
			items := card.Sections[0].Items
			if items[0].Type != wire.ComponentMetric || items[0].Value != "0.2%" || items[2].Badge == nil ||
				items[2].Badge.Tone != wire.ToneDanger {
				t.Fatalf("overview metrics: %+v", items)
			}
			main := m.view(t.Context(), wire.UIParams{Locale: tc.locale, Contribution: PageID, Action: "window", Values: map[string]string{"window": "7d"}}, nil, true)
			if main.State != "7d" || main.Tabs == nil || len(main.Tabs.Items) != 3 {
				t.Fatalf("main view: %+v", main)
			}
			chart := main.Sections[1].Items[0]
			if chart.Type != wire.ComponentChart || chart.Kind != wire.ChartKindBar || chart.Stacked || len(chart.Series) != 3 ||
				len(chart.Series[0].Points) != 1 || main.Sections[1].Items[1].Type != wire.ComponentProgress {
				t.Fatalf("per-engine view: %+v", main.Sections[1])
			}
			link := main.Sections[0].Link
			if link == nil || link.Action.Push == nil || link.Action.Push.State != "7d:detail" {
				t.Fatalf("detail link: %+v", link)
			}
			detail := m.view(t.Context(), wire.UIParams{Locale: tc.locale, Contribution: PageID, State: link.Action.Push.State}, nil, true)
			if detail.Title != tc.detail || len(detail.Sections[0].Items[0].Rows) != 6 || detail.Sections[0].Items[0].Rows[0][0] != tc.first ||
				detail.Sections[1].Items[0].Rows[0][1] != tc.other || detail.Sections[1].Items[0].Rows[0][3] != "50K" {
				t.Fatalf("detail view: %+v", detail)
			}
			for _, view := range []*wire.View{card, main, detail} {
				raw, err := json.Marshal(view)
				if err != nil {
					t.Fatal(err)
				}
				if err := wire.CheckViewJSON(raw); err != nil {
					t.Fatal(err)
				}
				for _, denied := range []string{private, "/private", "claude", "example.invalid"} {
					if strings.Contains(string(raw), denied) {
						t.Fatalf("view exposed %q", denied)
					}
				}
			}
		})
	}
	if got := summary(i18n.En, metrics{steps: 1, read: 90, input: 10}).Items[2].Badge.Tone; got != wire.TonePositive {
		t.Fatalf("at target: %s", got)
	}
}

func TestScanFailureIsLocalizedWithoutSourceText(t *testing.T) {
	const private = "account@example.invalid: /private/transcript"
	view := NewView(prepareTestScan(func(context.Context, time.Time, time.Time) ([]tokenuse.Record, error) {
		return nil, errors.New(private)
	}))(t.Context(), wire.UIParams{Locale: "ja", State: private, Values: map[string]string{"window": private}}, nil, true)
	raw, err := json.Marshal(view)
	if err != nil || strings.Contains(string(raw), private) || view.State != "24h" ||
		view.Sections[0].Items[0].Text != i18n.T(i18n.Ja, "hub-cache_monitor.unavailable") {
		t.Fatalf("invalid error view: %s, %v", raw, err)
	}
}

func TestSnapshotTTLConcurrentWindowsAndScope(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	var calls atomic.Int32
	started := make(chan struct{})
	release := make(chan struct{})
	m := &monitor{now: func() time.Time { return now }, prepare: prepareTestScan(func(ctx context.Context, _, _ time.Time) ([]tokenuse.Record, error) {
		if calls.Add(1) == 1 {
			close(started)
			select {
			case <-release:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return nil, nil
	})}
	var wg sync.WaitGroup
	for _, w := range windows {
		wg.Go(func() { m.view(t.Context(), wire.UIParams{State: w.id}, nil, true) })
	}
	<-started
	close(release)
	wg.Wait()
	now = now.Add(59 * time.Second)
	m.snapshot(t.Context(), nil)
	if calls.Load() != 1 {
		t.Fatalf("scans inside TTL = %d", calls.Load())
	}
	now = now.Add(time.Second)
	m.snapshot(t.Context(), nil)
	m.snapshot(t.Context(), []string{"new-private-space"})
	if calls.Load() != 3 {
		t.Fatalf("scans across TTL and privacy changes = %d", calls.Load())
	}
}

func prepareTestScan(scan func(context.Context, time.Time, time.Time) ([]tokenuse.Record, error)) Prepare {
	return func(dirs []string) ([32]byte, func(context.Context, time.Time, time.Time) ([]tokenuse.Record, error), error) {
		return sha256.Sum256([]byte(strings.Join(dirs, "\x00"))), scan, nil
	}
}

package main

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/health/internal/intake"
)

func TestHealthGuidance(t *testing.T) {
	tests := []struct {
		name     string
		items    []intake.ItemID
		want     []string
		unwanted []string
	}{
		{
			name:  "all enabled",
			items: []intake.ItemID{intake.ItemWater, intake.ItemProtein, intake.ItemStrength, intake.ItemActivity, intake.ItemTrends},
			want: []string{
				"Disabled Health items: none.",
				"log directly for stated amounts (water in ml, protein in g)",
				"Confirm estimated amounts with ask_user before logging",
				"Check health_intake list before retrying",
				"When protein sync is on, Apple Health's protein total already includes Persona's synced protein",
				"health_strength find to match exercise names or aliases",
				"use create and keep the user's term as an alias",
				"save it with update",
				"health_strength draft for a full workout or estimated sets and wait for confirmation on the card",
				"Direct log records sets and may leave the workout count unchanged",
				"Check health_strength history before retrying",
			},
			unwanted: []string{"add_item"},
		},
		{
			name:  "water and protein only",
			items: []intake.ItemID{intake.ItemWater, intake.ItemProtein},
			want: []string{
				"Enabled Health items: water, protein.",
				"Disabled Health items: strength, activity, trends.",
				"ask once with ask_user. After consent, call health_intake add_item",
			},
			unwanted: []string{"health_strength"},
		},
		{
			name:     "water only",
			items:    []intake.ItemID{intake.ItemWater},
			want:     []string{"log directly for stated amounts (water in ml)"},
			unwanted: []string{"protein in g", "Apple Health's protein"},
		},
		{
			name:     "protein only",
			items:    []intake.ItemID{intake.ItemProtein},
			want:     []string{"log directly for stated amounts (protein in g)", "Keep the two totals separate"},
			unwanted: []string{"water in ml"},
		},
		{
			name:     "none enabled",
			want:     []string{"Enabled Health items: none.", "After consent, call health_intake add_item"},
			unwanted: []string{"health_intake log", "Apple Health's protein", "health_strength"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assertHealthGuidance(t, healthGuidance(tt.items), tt.want, tt.unwanted)
		})
	}
}

func TestCompatIntakeGuidanceFollowsItems(t *testing.T) {
	env := newCompatTestEnv(t)
	assertHealthGuidance(t, compatListGuidance(t, env.svc), []string{
		"Enabled Health items: water, protein, activity, trends.",
		"Disabled Health items: strength.",
		"health_intake add_item",
	}, []string{"health_strength draft"})

	code, body, raw := x4Post(t, env.svc, compatToolsIntakePath,
		x4ToolBody("add_item", map[string]any{"item": "strength"}, "conv-1"))
	if code != http.StatusOK || body["ok"] != true {
		t.Fatalf("add strength: code=%d body=%s", code, raw)
	}
	var added struct {
		Items    []string `json:"items"`
		Revision int64    `json:"revision"`
	}
	x4ResultJSON(t, body, &added)
	if added.Revision != 1 || !slices.Contains(added.Items, "strength") {
		t.Fatalf("add_item result = %+v", added)
	}
	assertHealthGuidance(t, compatListGuidance(t, env.svc), []string{
		"Enabled Health items: water, protein, activity, trends, strength.",
		"Disabled Health items: none.",
		"health_strength draft",
	}, []string{"health_intake add_item"})

	rec := compatTestRequest(t, env.svc.compatHTTP(), http.MethodPut, compatItemsPath,
		`{"items":[],"revision":1}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("disable all items: code=%d body=%s", rec.Code, rec.Body)
	}
	assertHealthGuidance(t, compatListGuidance(t, env.svc), []string{
		"Enabled Health items: none.",
		"Disabled Health items: water, protein, strength, activity, trends.",
		"ask_user",
	}, []string{"health_intake log", "health_strength draft"})

	for _, kind := range []string{"water", "protein"} {
		code, body, raw := x4Post(t, env.svc, compatToolsIntakePath,
			x4ToolBody("log", map[string]any{"kind": kind, "amount": 20}, "conv-1"))
		if code != http.StatusOK || body["ok"] != true {
			t.Errorf("disabled %s log: code=%d body=%s", kind, code, raw)
			continue
		}
		assertHealthGuidance(t, x4ResultString(t, body), []string{
			kind + " is not added to Health", "ask_user", "item=" + kind,
		}, []string{"Recorded"})
	}
}

type unavailableItemsStore struct{ *compatFakeIntakeStore }

func (unavailableItemsStore) LoadItems(context.Context) (intake.ItemState, error) {
	return intake.ItemState{}, context.DeadlineExceeded
}

func TestCompatGuidanceWhenItemSettingsAreUnavailable(t *testing.T) {
	env := newX4Env(t)
	in, err := intake.New(intake.Options{Store: unavailableItemsStore{env.store}, Clock: env.svc.clock, Location: time.UTC})
	if err != nil {
		t.Fatal(err)
	}
	env.svc.setIntake(in)

	if got := compatListGuidance(t, env.svc); got != "" {
		t.Errorf("list guidance with unavailable settings = %q", got)
	}
	code, body, raw := x4Post(t, env.svc, compatToolsIntakePath,
		x4ToolBody("log", map[string]any{"kind": "water", "amount": 250}, "conv-1"))
	if code != http.StatusServiceUnavailable || body["code"] != "internal" {
		t.Fatalf("intake log with unavailable settings: code=%d body=%s", code, raw)
	}
	code, body, raw = x4Post(t, env.svc, compatToolsStrengthPath,
		x4ToolBody("draft", map[string]any{}, "conv-1"))
	if code != http.StatusOK || body["ok"] != true || body["draft"] != nil {
		t.Fatalf("strength draft with unavailable settings: code=%d body=%s", code, raw)
	}
	assertHealthGuidance(t, x4ResultString(t, body), []string{"Could not check"}, []string{"add_item"})
}

func compatListGuidance(t *testing.T, svc *service) string {
	t.Helper()
	code, body, raw := x4Post(t, svc, compatToolsIntakePath, x4ToolBody("list", map[string]any{"days": 1}, "conv-1"))
	if code != http.StatusOK || body["ok"] != true {
		t.Fatalf("intake list: code=%d body=%s", code, raw)
	}
	var list struct {
		Guidance string `json:"guidance"`
	}
	x4ResultJSON(t, body, &list)
	return list.Guidance
}

func assertHealthGuidance(t *testing.T, got string, want, unwanted []string) {
	t.Helper()
	for _, text := range want {
		if !strings.Contains(got, text) {
			t.Errorf("guidance %q is missing %q", got, text)
		}
	}
	for _, text := range unwanted {
		if strings.Contains(got, text) {
			t.Errorf("guidance %q unexpectedly contains %q", got, text)
		}
	}
}

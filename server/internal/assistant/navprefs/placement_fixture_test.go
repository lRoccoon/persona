package navprefs_test

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/navprefs"
)

func TestPlacementFixtureLegacyNavigationWrite(t *testing.T) {
	data, err := os.ReadFile("../../../../spec/fixtures/ui-placements/activation.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Cases []struct {
			Input struct {
				RetiredNavigation navprefs.Record `json:"retired_navigation"`
				LegacyWrite       navprefs.Record `json:"legacy_write"`
			}
			Expected struct {
				LegacyNavigation navprefs.Record `json:"legacy_navigation"`
			}
		}
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	c := fixture.Cases[0]
	if err := c.Input.LegacyWrite.Check(); err != nil {
		t.Fatal(err)
	}
	navigation := c.Input.RetiredNavigation
	changed := navigation.Apply(c.Input.LegacyWrite)
	if want := c.Expected.LegacyNavigation; !reflect.DeepEqual(navigation, want) {
		t.Fatalf("navigation after reconnect = %+v, want %+v", navigation, want)
	}
	if changed.Pages == nil || changed.Overview == nil || changed.Start != nil || changed.Tabs != nil {
		t.Fatalf("reconnect must only write pages and overview: %+v", changed)
	}
	if navigation.Tabs == nil || len(*navigation.Tabs) != 0 {
		t.Fatal("reconnect lost the explicit empty phone pins")
	}
}

func TestPlacementBehaviorSidebar(t *testing.T) {
	data, err := os.ReadFile("../../../../spec/fixtures/ui-placements/behavior.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Sidebar struct {
			Initial, Legacy, Expected navprefs.Record
			SettingsOmittable         bool `json:"settings_omittable"`
		}
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	sample := fixture.Sidebar
	if !sample.SettingsOmittable {
		t.Fatal("expected settings_omittable=true in sidebar behavior fixture")
	}
	var record navprefs.Record
	for _, write := range []navprefs.Record{sample.Initial, sample.Legacy} {
		if err := write.Check(); err != nil {
			t.Fatal(err)
		}
		changed := record.Apply(write)
		if !reflect.DeepEqual(changed.SidebarOmitted, write.SidebarOmitted) {
			t.Fatalf("write changed unrelated mask: %+v", changed)
		}
		if !reflect.DeepEqual(changed.SidebarEnabled, write.SidebarEnabled) {
			t.Fatalf("write changed unrelated enabled set: %+v", changed)
		}
	}
	if !reflect.DeepEqual(record, sample.Expected) {
		t.Fatalf("after legacy reorder = %+v, want %+v", record, sample.Expected)
	}
	omittedWithSettings, err := navprefs.EditSidebarOmitted(record.SidebarOmitted, "omit_page", "settings")
	if err != nil || !reflect.DeepEqual(omittedWithSettings, append(append([]string{}, sample.Expected.SidebarOmitted...), "settings")) {
		t.Fatalf("omitting settings failed: %v, %v", omittedWithSettings, err)
	}
	if got := navprefs.ProjectSidebarOmitted(omittedWithSettings); !reflect.DeepEqual(got, omittedWithSettings) {
		t.Fatalf("projected omittable settings: %v", got)
	}
}

func TestSidebarDefaultHiddenFixture(t *testing.T) {
	data, err := os.ReadFile("../../../../spec/fixtures/navigation/sidebar-default-hidden.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Version    int    `json:"version"`
		Capability string `json:"capability"`
		Cases      []struct {
			Name        string `json:"name"`
			Description string `json:"description"`
			Source      string `json:"source"`
			Input       struct {
				Catalog []struct {
					K string `json:"k"`
				} `json:"catalog"`
				Record navprefs.Record `json:"record"`
			} `json:"input"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	if fixture.Version != 1 {
		t.Fatalf("version = %d, want 1", fixture.Version)
	}
	if fixture.Capability != "navigation_sidebar_visibility_v2" {
		t.Fatalf("capability = %q", fixture.Capability)
	}
	if len(fixture.Cases) < 5 {
		t.Fatalf("expected at least 5 cases, got %d", len(fixture.Cases))
	}
	for _, tc := range fixture.Cases {
		if tc.Name == "" || tc.Description == "" || tc.Source == "" || len(tc.Input.Catalog) == 0 {
			t.Errorf("%s: missing required fixture metadata or catalog", tc.Name)
		}
		if tc.Input.Record.HasLegacyFields() || tc.Input.Record.SidebarOmitted != nil || tc.Input.Record.SidebarEnabled != nil {
			if err := tc.Input.Record.Check(); err != nil {
				t.Errorf("%s: Check() = %v", tc.Name, err)
			}
		}
	}
}

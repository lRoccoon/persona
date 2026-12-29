//go:build !assistant_shard || assistant_todo

package assistant

import (
	"context"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	directionowner "github.com/nwverse/persona/server/internal/assistant/conversation/direction"
	"github.com/nwverse/persona/server/internal/kb"
)

// A direction's project name is read from that project's own meta.json, not found among every project's (#21958):
// projectNames answers only the slugs it is asked for; a slug the knowledge base lacks, or an empty one, gets no name;
// and a project directory whose meta.json names another slug is not that slug's project, as when every project was
// listed and matched on its slug. The directions are named from the projects they are filed under (directionProjects).
func TestProjectNamesReadOnlyTheNamedProjects(t *testing.T) {
	s := newKBService(t, newFakeHub())
	e := kbEng(t, s)
	ctx := context.Background()
	for _, p := range []*kb.Project{{Slug: "weather", Name: "Weather app", Status: "active"}, {Slug: "infra", Name: "Infra", Status: "active"}} {
		if err := e.Store.PutProject(p); err != nil {
			t.Fatal(err)
		}
	}
	names, ok := s.projectNames(ctx, "weather", "weather", "gone", "")
	if !ok || !maps.Equal(names, map[string]string{"weather": "Weather app"}) {
		t.Fatalf("names %v, ok %v; want weather's alone", names, ok)
	}
	if names, ok := s.projectNames(ctx); !ok || len(names) != 0 {
		t.Fatalf("asked for none: %v, ok %v", names, ok)
	}
	other := e.Store.Path(kb.KindProject, "moved", "meta.json")
	raw, _ := json.Marshal(kb.Project{Slug: "elsewhere", Name: "Elsewhere", Status: "active"})
	if err := os.MkdirAll(filepath.Dir(other), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(other, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if names, _ := s.projectNames(ctx, "moved"); len(names) != 0 {
		t.Fatalf("a meta.json naming another slug answered for its directory: %v", names)
	}

	editDirections(t, s, func(m map[string]*directionowner.Direction) {
		m["conv_weather"] = &directionowner.Direction{MachineID: "server", Project: "weather", By: directionowner.ByUser, At: time.Now()}
		m["conv_none"] = &directionowner.Direction{MachineID: "server", By: directionowner.ByUser, At: time.Now(), Name: "Unfiled"}
	})
	got := s.directions().Projects(ctx, "derived")
	slices.Sort(got)
	if !slices.Equal(got, []string{"derived", "weather"}) {
		t.Fatalf("direction projects %v; want derived (asked for) and weather (filed under)", got)
	}
	if got := s.leaderNames(ctx, []string{"conv_weather", "conv_none"}); got["conv_weather"] != "Weather app" || got["conv_none"] != "Unfiled" {
		t.Fatalf("leader names %v; want the project's name for the filed direction", got)
	}
}

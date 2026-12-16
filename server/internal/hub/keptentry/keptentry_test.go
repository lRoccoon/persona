package keptentry

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOfKeepsAnEntryWithoutItsSecrets(t *testing.T) {
	for _, tc := range []struct{ name, raw, id, want string }{
		{"the tailcat address stays with the manager, unknown keys are kept",
			`{"id":"box","kind":"ssh","tailcat_addr":"tc-s3cret","future":{"n":1}}`, "box", `{"future":{"n":1},"id":"box","kind":"ssh"}`},
		{"a proxy's password is dropped, its user kept",
			`{"id":"box","proxy":"http://me:s3cret@proxy.example:8080"}`, "box", `{"id":"box","proxy":"http://me@proxy.example:8080"}`},
		{"a proxy without credentials is kept as it is",
			`{"id":"box","proxy":"http://proxy.example:8080"}`, "box", `{"id":"box","proxy":"http://proxy.example:8080"}`},
		{"a proxy with credentials that does not read is dropped",
			`{"id":"box","proxy":"me:s3cret@%zz"}`, "box", `{"id":"box"}`},
		{"a proxy that is no text is dropped", `{"id":"box","proxy":{"url":"me:s3cret@x"}}`, "box", `{"id":"box"}`},
		{"another machine's entry is none", `{"id":"desk"}`, "box", ""},
		{"an entry without an id is none", `{"name":"box"}`, "box", ""},
		{"no entry is none", ``, "box", ""},
		{"null is none", `null`, "box", ""},
		{"what does not read is none", `{"id":"box"`, "box", ""},
	} {
		if got := string(Of(json.RawMessage(tc.raw), tc.id)); got != tc.want {
			t.Errorf("%s: Of(%s, %q) = %s, want %s", tc.name, tc.raw, tc.id, got, tc.want)
		}
	}
}

func TestHasTailcat(t *testing.T) {
	for raw, want := range map[string]bool{
		`{"id":"box","tailcat_addr":"tc-1"}`: true,
		`{"id":"box","tailcat_addr":""}`:     false,
		`{"id":"box"}`:                       false,
		`{"id":"box","tailcat_addr":7}`:      false,
		``:                                   false,
	} {
		if got := HasTailcat(json.RawMessage(raw)); got != want {
			t.Errorf("HasTailcat(%s) = %v, want %v", raw, got, want)
		}
	}
}

func TestSameIsByValueNotByText(t *testing.T) {
	a := json.RawMessage(`{"id":"box","kind":"ssh","future":{"b":2,"a":1}}`)
	for _, tc := range []struct {
		name string
		a, b json.RawMessage
		want bool
	}{
		{"another key order and spacing", a, json.RawMessage(`{ "future": {"a":1, "b":2}, "kind":"ssh", "id":"box" }`), true},
		{"another value", a, json.RawMessage(`{"id":"box","kind":"link","future":{"b":2,"a":1}}`), false},
		{"a key more", a, json.RawMessage(`{"id":"box","kind":"ssh","future":{"b":2,"a":1},"name":"Box"}`), false},
		{"no entry is never the same", nil, nil, false},
		{"an entry against none", a, nil, false},
	} {
		if got := Same(tc.a, tc.b); got != tc.want {
			t.Errorf("%s: Same(%s, %s) = %v, want %v", tc.name, tc.a, tc.b, got, tc.want)
		}
	}
	if got := Canonical(json.RawMessage(`{"b":1, "a":[2, 3]}`)); got != `{"a":[2,3],"b":1}` {
		t.Errorf("Canonical = %s", got)
	}
	if got := Canonical(json.RawMessage(`{"b":`)); got != "" {
		t.Errorf("Canonical of what does not read = %q, want none", got)
	}
}

func TestWriteMovedCopyKeepsTheEntriesBesideHubJSON(t *testing.T) {
	dir := t.TempDir()
	moved := []json.RawMessage{json.RawMessage(`{"id":"box","tailcat_addr":"tc-s3cret","future":1}`)}
	if err := WriteMovedCopy(dir, moved); err != nil {
		t.Fatal(err)
	}
	copies, _ := filepath.Glob(filepath.Join(dir, "hub.json.machines-kept-*"))
	if len(copies) != 1 {
		t.Fatalf("copies: %v", copies)
	}
	b, _ := os.ReadFile(copies[0])
	var got struct{ Machines []json.RawMessage }
	if err := json.Unmarshal(b, &got); err != nil || len(got.Machines) != 1 || !strings.Contains(string(got.Machines[0]), "tc-s3cret") {
		t.Fatalf("the copy is not the entries as they were (secrets too): %s %v", b, err)
	}
	if st, err := os.Stat(copies[0]); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("the copy's mode: %v %v", st, err)
	}
}

func TestWithIsACopy(t *testing.T) {
	m := map[string]string{"box": "a", "desk": "b"}
	if got := With(m, "lap", "c"); len(got) != 3 || got["lap"] != "c" || len(m) != 2 {
		t.Fatalf("set: %v, from %v", got, m)
	}
	if got := With(m, "box", ""); len(got) != 1 || got["desk"] != "b" || m["box"] != "a" {
		t.Fatalf("taken out: %v, from %v", got, m)
	}
	if got := With(nil, "box", "a"); got["box"] != "a" {
		t.Fatalf("from none: %v", got)
	}
}

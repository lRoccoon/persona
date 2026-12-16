// Package keptentry reads a manager's own entry of a computer (one element of its manager.json "machines") for the
// hub: the part of it the hub keeps, and whether two entries are the same; and it writes the copy of the entries moved
// out of hub.json. An entry is JSON the hub passes on as it is, the keys it does not know too, so nothing here decodes
// it into a fixed shape.
//
//persona:layer library
package keptentry

import (
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Of is entry id as the hub keeps it, nil when raw is no entry with that id: without its secrets (the tailcat
// address, a proxy's password), which stay with its manager; the rest as the manager has it, keys the hub does not
// know too.
func Of(raw json.RawMessage, id string) json.RawMessage {
	var o map[string]json.RawMessage
	if len(raw) == 0 || json.Unmarshal(raw, &o) != nil || o == nil {
		return nil
	}
	var got string
	if json.Unmarshal(o["id"], &got) != nil || got != id {
		return nil
	}
	delete(o, "tailcat_addr")
	if p, ok := o["proxy"]; ok {
		var s string
		if json.Unmarshal(p, &s) != nil {
			delete(o, "proxy")
		} else if strings.Contains(s, "@") {
			if u, err := url.Parse(s); err == nil && u.User != nil {
				u.User = url.User(u.User.Username())
				o["proxy"], _ = json.Marshal(u.String())
			} else {
				delete(o, "proxy")
			}
		}
	}
	b, err := json.Marshal(o)
	if err != nil {
		return nil
	}
	return b
}

// HasTailcat: entry raw has a tailcat address.
func HasTailcat(raw json.RawMessage) bool {
	var e struct {
		TailcatAddr string `json:"tailcat_addr"`
	}
	return json.Unmarshal(raw, &e) == nil && e.TailcatAddr != ""
}

// Same: a and b are the same entry (as JSON values). An empty a is no entry, and never the same.
func Same(a, b json.RawMessage) bool { return len(a) > 0 && Canonical(a) == Canonical(b) }

// Canonical is raw as one JSON text whatever its key order and spacing ("" when it does not read).
func Canonical(raw json.RawMessage) string {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return ""
	}
	b, _ := json.Marshal(v)
	return string(b)
}

// WriteMovedCopy writes the entries moved out of hub.json beside it in dir, for an older build switched back to (copy
// them back into hub.json's machines): hub.json.machines-kept-<time>, 0600.
func WriteMovedCopy(dir string, moved []json.RawMessage) error {
	b, err := json.MarshalIndent(map[string]any{"machines": moved}, "", "  ")
	if err != nil {
		return err
	}
	name := filepath.Join(dir, "hub.json.machines-kept-"+time.Now().UTC().Format("20060102T150405.000000000Z"))
	return os.WriteFile(name, append(b, '\n'), 0o600)
}

// With is m with k set to v, or taken out when v is "": a copy, m is left as it is.
func With(m map[string]string, k, v string) map[string]string {
	next := make(map[string]string, len(m)+1)
	for mk, mv := range m {
		next[mk] = mv
	}
	if v == "" {
		delete(next, k)
	} else {
		next[k] = v
	}
	return next
}

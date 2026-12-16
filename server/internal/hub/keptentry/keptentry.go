// Package keptentry reads a manager's own entry of a computer (one element of its manager.json "machines") for the
// hub: the part of it the hub keeps, and whether two entries are the same. An entry is JSON the hub passes on as it
// is, the keys it does not know too, so nothing here decodes it into a fixed shape.
//
//persona:layer library
package keptentry

import (
	"encoding/json"
	"net/url"
	"strings"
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

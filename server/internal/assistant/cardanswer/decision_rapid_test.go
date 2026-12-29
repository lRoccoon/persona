package cardanswer

import (
	"errors"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/outboundtext"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// oracleSenderOK is the independent whitelist specification for ValidateSenderSelection.
func oracleSenderOK(ix proto.Interaction, r proto.Resolution) bool {
	if len(ix.SenderOptions) == 0 {
		return r.SelectedSender == ""
	}
	if r.Dismiss || r.Cancel || r.Allow == nil || !*r.Allow {
		return r.SelectedSender == ""
	}
	if r.Always || r.AlwaysAllow != nil || r.Remembered {
		return false
	}
	key := r.SelectedSender
	if key == "" {
		key = ix.DefaultSender
	}
	if key == "" {
		return false
	}
	for _, opt := range ix.SenderOptions {
		if opt.Key == key {
			return !opt.Disabled
		}
	}
	return false
}

// TestRapidSenderSelectionWhitelist checks the strict sender whitelist against
// an independent spec across randomized options, selections and resolution flags.
func TestRapidSenderSelectionWhitelist(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		keyPool := []string{"alice", "bob", "carol"}
		n := rapid.IntRange(0, 4).Draw(t, "nOpts")
		opts := make([]proto.SenderOption, n)
		for i := range opts {
			opts[i] = proto.SenderOption{
				Key:      proto.SenderKey(rapid.SampledFrom(keyPool).Draw(t, "key")),
				Disabled: rapid.Bool().Draw(t, "disabled"),
			}
		}
		ix := proto.Interaction{
			SenderOptions: opts,
			DefaultSender: proto.SenderKey(rapid.SampledFrom(append(append([]string{}, keyPool...), "")).Draw(t, "default")),
		}

		r := proto.Resolution{
			SelectedSender: proto.SenderKey(rapid.SampledFrom(append(append([]string{}, keyPool...), "dave", "plug:user", "")).Draw(t, "selected")),
			Dismiss:        rapid.Bool().Draw(t, "dismiss"),
			Cancel:         rapid.Bool().Draw(t, "cancel"),
			Always:         rapid.Bool().Draw(t, "always"),
			Remembered:     rapid.Bool().Draw(t, "remembered"),
		}
		switch rapid.IntRange(0, 2).Draw(t, "allow") {
		case 1:
			b := false
			r.Allow = &b
		case 2:
			b := true
			r.Allow = &b
		}
		if rapid.Bool().Draw(t, "alwaysAllow") {
			r.AlwaysAllow = &proto.AutoAllowChoice{}
		}

		err := ValidateSenderSelection(ix, r)
		wantOK := oracleSenderOK(ix, r)
		if (err == nil) != wantOK {
			t.Fatalf("ValidateSenderSelection err=%v wantOK=%v (opts=%+v default=%q r=%+v)", err, wantOK, opts, ix.DefaultSender, r)
		}
		if err != nil && !errors.Is(err, ErrInvalidSenderSelection) {
			t.Fatalf("sender error must be ErrInvalidSenderSelection, got %v", err)
		}
	})
}

// TestRapidEditedAnswerGate asserts the security preconditions for an edited
// answer across randomized cards and resolutions.
func TestRapidEditedAnswerGate(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		ix := proto.Interaction{
			Kind:         rapid.SampledFrom([]string{proto.IxPermission, "ix_question", "ix_other"}).Draw(t, "kind"),
			EditableText: rapid.SampledFrom([]string{"edit me", ""}).Draw(t, "editable"),
			ToolName:     rapid.SampledFrom([]string{"", "Bash", "message_send"}).Draw(t, "tool"),
		}
		if rapid.Bool().Draw(t, "hasFields") {
			ix.Fields = []proto.Field{{Key: "q"}}
		}
		if rapid.Bool().Draw(t, "hasSenders") {
			ix.SenderOptions = []proto.SenderOption{{Key: "alice"}}
		}

		var edited string
		switch rapid.IntRange(0, 3).Draw(t, "editKind") {
		case 0:
			edited = ""
		case 1:
			edited = "  \t\n "
		case 2:
			edited = "a\xff\xfe b" // invalid UTF-8
		case 3:
			if rapid.Bool().Draw(t, "longEdit") {
				edited = strings.Repeat("a", outboundtext.MaxMessageBytes+1)
			} else {
				edited = rapid.StringN(1, 40, 40).Draw(t, "edited")
			}
		}
		r := proto.Resolution{
			EditedText:     edited,
			SelectedSender: proto.SenderKey(rapid.SampledFrom([]string{"", "alice", "bob"}).Draw(t, "sender")),
		}
		if rapid.Bool().Draw(t, "allow") {
			b := true
			r.Allow = &b
		}

		allowed := EditedAnswerAllowed(ix, r, outboundtext.MaxMessageBytes)
		if edited == "" {
			if !allowed {
				t.Fatal("an empty EditedText must always be allowed (no edit requested)")
			}
			return
		}
		if !allowed {
			return
		}
		// Any allowed non-empty edit must satisfy every hard gate.
		if ix.Kind != proto.IxPermission || ix.EditableText == "" || len(ix.Fields) != 0 ||
			!utf8.ValidString(edited) || strings.TrimSpace(edited) == "" || !r.PlainAllowWithEditedText() {
			t.Fatalf("edited answer allowed without a hard gate: ix=%+v edited=%q r=%+v", ix, edited, r)
		}
		if r.SelectedSender != "" && len(ix.SenderOptions) == 0 {
			t.Fatalf("edited answer with sender but no options allowed")
		}
		if ix.ToolName == "message_send" && len(edited) > outboundtext.MaxMessageBytes {
			t.Fatalf("oversized message_send edit allowed: %d bytes", len(edited))
		}
	})
}

// TestRapidDeclaredValuesFilters keeps only keys the card declares, preserving
// the declared value verbatim.
func TestRapidDeclaredValuesFilters(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		keyPool := []string{"a", "b", "c"}
		n := rapid.IntRange(0, 4).Draw(t, "nFields")
		ix := proto.Interaction{}
		declared := map[string]bool{}
		for i := 0; i < n; i++ {
			k := rapid.SampledFrom(keyPool).Draw(t, "fieldKey")
			ix.Fields = append(ix.Fields, proto.Field{Key: k})
			declared[k] = true
		}
		values := map[string]string{}
		for _, k := range append(append([]string{}, keyPool...), "x", "y") {
			if rapid.Bool().Draw(t, "present") {
				values[k] = rapid.StringN(0, 8, 8).Draw(t, "val")
			}
		}

		out := DeclaredValues(ix, values)
		for k, v := range out {
			if !declared[k] {
				t.Fatalf("undeclared key %q leaked into declared values", k)
			}
			if values[k] != v {
				t.Fatalf("declared value for %q changed: %q != %q", k, v, values[k])
			}
		}
		for k := range declared {
			if v, ok := values[k]; ok {
				if got, ok2 := out[k]; !ok2 || got != v {
					t.Fatalf("declared key %q missing or altered", k)
				}
			}
		}
	})
}

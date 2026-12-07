package kb

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// botGroup is the chat shape every bot-sender selection test judges: a chat-domain group whose kind
// rule stays off (the defaults), so only the personal mentions/mine level can store a message.
func botGroup() ChatFacts {
	return ChatFacts{Source: "chat", ID: "g", Kind: "group", ChatDomain: true}
}

// botMentionSelection is the default selection with the mentions rule's IgnoreBotSenders and context
// set explicitly; it must validate before a test judges messages with it.
func botMentionSelection(t *testing.T, ignore *bool, mentionCtx *int) Selection {
	t.Helper()
	s := Defaults()
	r := s.Messages.Rules[RuleMentions]
	r.IgnoreBotSenders = ignore
	r.Context = mentionCtx
	s.Messages.Rules[RuleMentions] = r
	if err := s.Validate(); err != nil {
		t.Fatalf("fixture selection invalid: %v", err)
	}
	return s
}

// SenderIsBot is the one sender-class normalization: bot/agent (case- and space-insensitive) are
// automated; user, empty and anything else is a human (fail open).
func TestSenderIsBot(t *testing.T) {
	cases := []struct {
		raw  string
		want bool
	}{
		{"bot", true},
		{"BOT", true},
		{" Bot ", true},
		{"agent", true},
		{"Agent", true},
		{"AGENT", true},
		{"user", false},
		{"User", false},
		{"", false},
		{"human", false},
		{"app", false},
	}
	for _, tc := range cases {
		if got := SenderIsBot(tc.raw); got != tc.want {
			t.Errorf("SenderIsBot(%q) = %v, want %v", tc.raw, got, tc.want)
		}
	}
}

// The unified mention predicate and Evaluate agree on the full sender matrix: with IgnoreBotSenders
// on, bot/agent named mentions and @all are rejected; user and unreported senders pass (fail open);
// nil/false keeps the historical behavior for every sender.
func TestIgnoreBotSendersMentionEvaluation(t *testing.T) {
	ret := Retention{TextDays: 365}
	group := botGroup()
	on := boolp(true)
	off := boolp(false)

	type msgCase struct {
		name string
		m    MessageFacts
	}
	blocked := []msgCase{
		{"bot named mention", MessageFacts{Mentioned: true, SenderBot: true}},
		{"agent named mention", MessageFacts{Mentioned: true, SenderBot: true}},
		{"bot at-all", MessageFacts{MentionedAll: true, SenderBot: true}},
		{"agent at-all", MessageFacts{MentionedAll: true, SenderBot: true}},
	}
	passed := []msgCase{
		{"user named mention", MessageFacts{Mentioned: true, SenderBot: false}},
		{"empty sender class named mention", MessageFacts{Mentioned: true, SenderBot: false}},
		{"user at-all", MessageFacts{MentionedAll: true, SenderBot: false}},
	}

	t.Run("filter on blocks automated senders", func(t *testing.T) {
		s := botMentionSelection(t, on, nil)
		for _, tc := range blocked {
			t.Run(tc.name, func(t *testing.T) {
				d := s.Evaluate(ret, group, tc.m)
				if d.Store {
					t.Fatalf("automated mention stored under IgnoreBotSenders=true: %+v", d)
				}
				if s.MentionOwns(group.Source, tc.m) {
					t.Fatalf("MentionOwns true for excluded %s", tc.name)
				}
			})
		}
		for _, tc := range passed {
			t.Run(tc.name, func(t *testing.T) {
				d := s.Evaluate(ret, group, tc.m)
				if !d.Store || d.Rule != RuleMentions {
					t.Fatalf("human/unreported mention not stored by mentions: %+v", d)
				}
				if !s.MentionOwns(group.Source, tc.m) {
					t.Fatalf("MentionOwns false for passing %s", tc.name)
				}
			})
		}
	})

	t.Run("nil and false keep legacy behavior", func(t *testing.T) {
		for _, ignore := range []*bool{nil, off} {
			s := botMentionSelection(t, ignore, nil)
			for _, tc := range blocked {
				d := s.Evaluate(ret, group, tc.m)
				if !d.Store || d.Rule != RuleMentions {
					t.Fatalf("ignore=%v: %s must keep storing as mentions, got %+v", ignore, tc.name, d)
				}
			}
		}
	})

	// A NearMention context neighbour is kept as the context of a valid anchor even when the neighbour
	// itself is a bot sender: the filter changes which messages are anchors, not which context is retained.
	t.Run("near-mention context of a human anchor survives for bot neighbour", func(t *testing.T) {
		s := botMentionSelection(t, on, intp(5))
		m := MessageFacts{NearMention: true, SenderBot: true}
		d := s.Evaluate(ret, group, m)
		if !d.Store || d.Rule != RuleMentions {
			t.Fatalf("bot NearMention neighbour must stay as mention context: %+v", d)
		}
	})
}

// The sender filter resolves through the same EffectiveMessageRule path as every other mentions field:
// a per-source override and a history view override apply only to their source, and ReadChat records
// the resolved flag in the plan fingerprint.
func TestIgnoreBotSendersResolvesThroughEffectiveRule(t *testing.T) {
	ret := Retention{TextDays: 365}
	group := botGroup()

	t.Run("per-source override", func(t *testing.T) {
		s := Defaults()
		s.Messages.Sources = map[string]map[string]MessageRule{
			"chat": {RuleMentions: {On: true, IncludeAll: boolp(true), IgnoreBotSenders: boolp(true)}},
		}
		if err := s.Validate(); err != nil {
			t.Fatal(err)
		}
		botMention := MessageFacts{Mentioned: true, SenderBot: true}
		if s.MentionOwns("chat", botMention) {
			t.Fatal("source override must filter bot mentions for chat")
		}
		if !s.MentionOwns("other", botMention) {
			t.Fatal("the global rule (no filter) must still count bot mentions for another source")
		}
		p := s.ReadChat(ret, group)
		if !p.IgnoreBotSenders {
			t.Fatalf("ReadChat for the overridden source must carry the fingerprint flag: %+v", p)
		}
		other := ChatFacts{Source: "other", ID: "g", Kind: "group"}
		if p2 := s.ReadChat(ret, other); p2.IgnoreBotSenders {
			t.Fatalf("a source without the override must not carry the flag: %+v", p2)
		}
	})

	t.Run("history view override is isolated from daily rules", func(t *testing.T) {
		s := Defaults()
		mr := Defaults().Messages
		mr.Rules[RuleMentions] = MessageRule{On: true, IncludeAll: boolp(true), Context: intp(4), IgnoreBotSenders: boolp(true)}
		s.History["chat"] = HistorySelection{Messages: &mr}
		if err := s.Validate(); err != nil {
			t.Fatal(err)
		}
		hp := s.HistoryReadChat(ret, "chat", group)
		if !hp.IgnoreBotSenders || hp.MentionContext != 4 {
			t.Fatalf("history plan must carry the filter and mention context: %+v", hp)
		}
		if dp := s.ReadChat(ret, group); dp.IgnoreBotSenders {
			t.Fatalf("the daily plan must stay on the global rule without the filter: %+v", dp)
		}
		hview := s.HistoryView("chat")
		if hview.MentionOwns("chat", MessageFacts{Mentioned: true, SenderBot: true}) {
			t.Fatal("history view predicate must exclude the bot mention")
		}
		if !hview.MentionOwns("chat", MessageFacts{Mentioned: true}) {
			t.Fatal("history view predicate must still count a human mention")
		}
	})
}

// The shared validator rejects ignore_bot_senders on every rule except mentions, at the top level, in
// per-source overrides and inside history.<source>.messages (the three shapes validateMessageRules covers).
func TestIgnoreBotSendersValidation(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*Selection)
		want   string
	}{
		{
			name: "top-level group rule",
			mutate: func(s *Selection) {
				r := s.Messages.Rules[RuleGroup]
				r.IgnoreBotSenders = boolp(true)
				s.Messages.Rules[RuleGroup] = r
			},
			want: "messages.group: ignore_bot_senders is only for mentions",
		},
		{
			name: "top-level mine rule",
			mutate: func(s *Selection) {
				r := s.Messages.Rules[RuleMine]
				r.IgnoreBotSenders = boolp(true)
				s.Messages.Rules[RuleMine] = r
			},
			want: "messages.mine: ignore_bot_senders is only for mentions",
		},
		{
			name: "per-source override on group",
			mutate: func(s *Selection) {
				s.Messages.Sources = map[string]map[string]MessageRule{
					"chat": {RuleGroup: {On: true, IgnoreBotSenders: boolp(true)}},
				}
			},
			want: "messages.sources.chat.group: ignore_bot_senders is only for mentions",
		},
		{
			name: "history override on mine",
			mutate: func(s *Selection) {
				mr := Defaults().Messages
				mr.Rules[RuleMine] = MessageRule{On: true, Context: intp(50), IgnoreBotSenders: boolp(true)}
				s.History["chat"] = HistorySelection{Messages: &mr}
			},
			want: "history.chat.messages.mine: ignore_bot_senders is only for mentions",
		},
		{
			name: "history per-source override on mentions is allowed",
			mutate: func(s *Selection) {
				mr := Defaults().Messages
				mr.Sources = map[string]map[string]MessageRule{
					"other": {RuleMentions: {On: true, IgnoreBotSenders: boolp(true)}},
				}
				s.History["chat"] = HistorySelection{Messages: &mr}
			},
			want: "",
		},
		{
			name: "top-level mentions is allowed",
			mutate: func(s *Selection) {
				r := s.Messages.Rules[RuleMentions]
				r.IgnoreBotSenders = boolp(true)
				s.Messages.Rules[RuleMentions] = r
			},
			want: "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := Defaults()
			tc.mutate(&s)
			err := s.Validate()
			if tc.want == "" {
				if err != nil {
					t.Fatalf("expected valid document, got %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("expected validation error containing %q", tc.want)
			}
			if !errors.Is(err, ErrSelection) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %v does not wrap ErrSelection or contain %q", err, tc.want)
			}
		})
	}
}

// The field is expand-only in the JSON document: a document with the flag round-trips through strict
// ParseSelection, and a document written before the field existed restores a nil pointer (behavior unchanged).
func TestIgnoreBotSendersJSONRoundTripAndLegacy(t *testing.T) {
	s := Defaults()
	r := s.Messages.Rules[RuleMentions]
	r.IgnoreBotSenders = boolp(true)
	r.Context = intp(7)
	s.Messages.Rules[RuleMentions] = r
	raw, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"ignore_bot_senders":true`) {
		t.Fatalf("marshalled selection missing the field: %s", raw)
	}
	parsed, err := ParseSelection(raw)
	if err != nil {
		t.Fatalf("ParseSelection with the new field: %v", err)
	}
	got := parsed.Messages.Rules[RuleMentions].IgnoreBotSenders
	if got == nil || !*got {
		t.Fatalf("IgnoreBotSenders not round-tripped: %+v", parsed.Messages.Rules[RuleMentions])
	}

	legacy, err := json.Marshal(Defaults())
	if err != nil {
		t.Fatal(err)
	}
	old, err := ParseSelection(legacy)
	if err != nil {
		t.Fatalf("legacy default document must parse: %v", err)
	}
	if old.Messages.Rules[RuleMentions].IgnoreBotSenders != nil {
		t.Fatalf("an omitted field must restore nil, got %+v", old.Messages.Rules[RuleMentions])
	}
}

// The ReadPlan fingerprint treats re-enabling bot senders (current false over an approved/state true)
// as a widening, and enabling the filter (true over false) as a narrowing; old zero-value records are
// the "no filter" side and never trigger a false revocation.
func TestReadPlanWiderIgnoreBotSenders(t *testing.T) {
	personal := func(ignore bool) ReadPlan {
		return ReadPlan{Read: true, Personal: true, Mine: true, Mentions: true, Context: 50, MentionContext: 4, IgnoreBotSenders: ignore}
	}
	cases := []struct {
		name string
		p, q ReadPlan
		want bool
	}{
		{"re-enable bot senders widens", personal(false), personal(true), true},
		{"enable bot filter narrows", personal(true), personal(false), false},
		{"both filtered equal", personal(true), personal(true), false},
		{"both unfiltered equal (old records)", personal(false), personal(false), false},
		{"current filtered over old approval without the field", personal(true), personal(false), false},
		{"current open over approval that filtered", personal(false), personal(true), true},
		{"filter change alone does not widen a shrinking context",
			ReadPlan{Read: true, Personal: true, Mine: true, Mentions: true, Context: 50, MentionContext: 1, IgnoreBotSenders: true},
			ReadPlan{Read: true, Personal: true, Mine: true, Mentions: true, Context: 50, MentionContext: 4, IgnoreBotSenders: true}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.p.Wider(tc.q); got != tc.want {
				t.Fatalf("Wider(%+v, %+v) = %v, want %v", tc.p, tc.q, got, tc.want)
			}
		})
	}
}

// Review round 1 defect A: the IgnoreBotSenders fingerprint bit belongs to the mentions read only,
// exactly like MentionContext (reported only when p.Mentions). A chat read only by mine
// (Mentions=false) or read whole must not carry the resolved bit, so toggling the filter cannot
// falsely widen an approval/state that never read mention senders.
func TestIgnoreBotSendersFingerprintOnlyOnMentionsPlan(t *testing.T) {
	ret := Retention{TextDays: 365}
	group := ChatFacts{Source: "chat", ID: "g", Kind: "group", ChatDomain: true}
	approvedFiltered := ReadPlan{Read: true, Personal: true, Mine: true, Mentions: true, Context: 50, MentionContext: 4, IgnoreBotSenders: true, Days: 365}

	// Mine-only personal plan: the mentions rule is off (its filter pointer is irrelevant), mine on.
	mineOnly := Defaults()
	mr := mineOnly.Messages.Rules[RuleMentions]
	mr.On = false
	mr.IgnoreBotSenders = boolp(true)
	mineOnly.Messages.Rules[RuleMentions] = mr
	if err := mineOnly.Validate(); err != nil {
		t.Fatal(err)
	}
	p := mineOnly.ReadChat(ret, group)
	if p.Whole || !p.Mine || p.Mentions {
		t.Fatalf("want mine-only personal plan, got %+v", p)
	}
	if p.IgnoreBotSenders {
		t.Fatalf("mine-only plan must not carry IgnoreBotSenders: %+v", p)
	}
	if p.Wider(approvedFiltered) {
		t.Fatalf("mine-only current plan must not widen over a filtered mentions approval: cur=%+v old=%+v", p, approvedFiltered)
	}
	// Positive control: a mentions plan with the filter reopened still widens over the filtered approval.
	reopened := ReadPlan{Read: true, Personal: true, Mine: true, Mentions: true, Context: 50, MentionContext: 4, Days: 365}
	if !reopened.Wider(approvedFiltered) {
		t.Fatal("re-enabling bot senders on a mentions plan must still widen")
	}

	// Whole plan (per-item store:true): ReadChat returns the whole early plan without the bit.
	whole := Defaults()
	wr := whole.Messages.Rules[RuleMentions]
	wr.IgnoreBotSenders = boolp(true)
	whole.Messages.Rules[RuleMentions] = wr
	whole.SetItem(SelectionItem{Source: "chat", Kind: ItemChat, ID: "g", Read: true, Store: true})
	if err := whole.Validate(); err != nil {
		t.Fatal(err)
	}
	wp := whole.ReadChat(ret, group)
	if !wp.Whole || !wp.Read {
		t.Fatalf("item store:true must read the chat whole: %+v", wp)
	}
	if wp.IgnoreBotSenders {
		t.Fatalf("whole plan must not carry IgnoreBotSenders: %+v", wp)
	}
	oldWholeFiltered := ReadPlan{Read: true, Whole: true, Days: 3650, IgnoreBotSenders: true}
	if wp.Wider(oldWholeFiltered) {
		t.Fatalf("whole plans compare on horizon only; the filter bit must not widen: %+v vs %+v", wp, oldWholeFiltered)
	}
}

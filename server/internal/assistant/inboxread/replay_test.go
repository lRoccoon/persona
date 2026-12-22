package inboxread

import "testing"

type replayArgs struct {
	chatID     string
	start      string
	end        string
	messageIDs []string
}

func (a replayArgs) validate() error {
	return ValidateReplayArgs(a.chatID, a.start, a.end, a.messageIDs)
}

func TestValidateReplayArgs(t *testing.T) {
	valid := replayArgs{
		chatID:     "oc_example_chat",
		start:      "2026-11-13T10:00:00Z",
		end:        "2026-11-13T10:30:00Z",
		messageIDs: []string{"om_first", "om_second"},
	}
	if err := valid.validate(); err != nil {
		t.Fatalf("valid args: %v", err)
	}

	cases := []struct {
		name string
		edit func(*replayArgs)
		want string
	}{
		{"chat id", func(a *replayArgs) { a.chatID = "xoc_example_chat" }, "chat_id must be a Lark chat ID beginning with oc_"},
		{"start", func(a *replayArgs) { a.start = "not-a-time" }, "start and end must be RFC3339 times spanning at most one hour"},
		{"window order", func(a *replayArgs) { a.end = "2026-11-13T09:30:00Z" }, "start and end must be RFC3339 times spanning at most one hour"},
		{"window length", func(a *replayArgs) { a.end = "2026-11-13T11:30:00Z" }, "start and end must be RFC3339 times spanning at most one hour"},
		{"no messages", func(a *replayArgs) { a.messageIDs = nil }, "message_ids must contain 1-10 message IDs"},
		{"too many messages", func(a *replayArgs) {
			a.messageIDs = make([]string, 11)
			for i := range a.messageIDs {
				a.messageIDs[i] = "om_message"
			}
		}, "message_ids must contain 1-10 message IDs"},
		{"message id", func(a *replayArgs) { a.messageIDs = []string{"not-an-id"} }, "message_ids must be Lark message IDs beginning with om_"},
		{"duplicate", func(a *replayArgs) { a.messageIDs = []string{"om_target", "om_target"} }, "message_ids must be distinct"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			args := valid
			args.messageIDs = append([]string(nil), valid.messageIDs...)
			tc.edit(&args)
			err := args.validate()
			if err == nil || err.Error() != tc.want {
				t.Fatalf("error = %v, want %q", err, tc.want)
			}
		})
	}
}

package larkmeetingwire

import (
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"strings"
)

// Named identifier types for Feishu video conferencing (VC) bot APIs and events.
type (
	MeetingID   string
	CallID      string
	OpenID      string
	EventID     string
	SentenceID  string
	MessageID   string
	ShareID     string
	VersionID   string
	DocObjType  string
	DocToken    string
	ChatMsgType string
	ResourceKey string
)

// MeetingStatus is the meeting lifecycle state reported by GET /open-apis/vc/v1/meetings/{id}.
type MeetingStatus int

const (
	MeetingStatusUnknown    MeetingStatus = 0
	MeetingStatusCalling    MeetingStatus = 1
	MeetingStatusInProgress MeetingStatus = 2
	MeetingStatusEnded      MeetingStatus = 3
)

// IsEnded reports whether the meeting status is the ended state (3).
func (s MeetingStatus) IsEnded() bool { return s == MeetingStatusEnded }

// ShareAction indicates whether a magic-share document event started or ended sharing.
type ShareAction string

const (
	ShareStarted ShareAction = "started"
	ShareEnded   ShareAction = "ended"
)

// ParticipantAction indicates whether a meeting participant joined or left.
type ParticipantAction string

const (
	ParticipantJoined ParticipantAction = "joined"
	ParticipantLeft   ParticipantAction = "left"
)

// ConfigureIssue is why applying or publishing meeting app permissions stopped.
type ConfigureIssue string

const (
	IssueNone          ConfigureIssue = ""
	IssueBotCapability ConfigureIssue = "bot_capability"
	IssuePatchScope    ConfigureIssue = "patch_scope"
	IssueNotSelfBuilt  ConfigureIssue = "not_self_built"
	IssueUnderReview   ConfigureIssue = "under_review"
	IssueIncompatible  ConfigureIssue = "incompatible"
	IssueUnreachable   ConfigureIssue = "unreachable"
	IssueNoApp         ConfigureIssue = "no_app"
)

// ErrMeetingEnded is returned when Feishu reports that a meeting has already ended (for example,
// bots/events code 20001 or a "meeting has ended" response).
var ErrMeetingEnded = errors.New("lark meeting has ended")

// MeetingScopes are the tenant scopes required for the bot to join meetings, poll meeting events,
// read meeting status, and connect to the realtime audio endpoint.
var MeetingScopes = []string{
	"vc:meeting.bot.join:write",
	"vc:meeting.meetingevent:read",
	"vc:meeting:readonly",
	"vc:meeting.bot.realtime:write",
}

// OptionalMaterialScopes are optional tenant scopes that let the meeting bot read the text of
// shared Feishu cloud documents (docx, wiki, sheets, bitable) and download in-meeting chat images.
// They are never required to configure the bot or join a meeting; without them, shared materials
// degrade cleanly to title, link, and an unreadable reason.
var OptionalMaterialScopes = []string{
	"docx:document:readonly",
	"wiki:node:read",
	"sheets:spreadsheet:readonly",
	"bitable:app:readonly",
	"im:resource",
}

// MeetingEvents are the schema-2.0 long-connection event types subscribed for meetings.
var MeetingEvents = []string{
	"vc.bot.meeting_invited_v1",
	"vc.bot.meeting_ended_v1",
}

// ApplyURL builds the Open Platform one-click permission request link for an app's meeting scopes.
// Returns "" when consoleBase or appID is empty (for example, an unknown private deployment).
func ApplyURL(consoleBase, appID string) string {
	return applyScopesURL(consoleBase, appID, MeetingScopes)
}

// MaterialApplyURL builds the Open Platform one-click permission request link for optional
// shared-material reading scopes (docs, wiki, sheets, bitable, chat resources).
// Returns "" when consoleBase or appID is empty.
func MaterialApplyURL(consoleBase, appID string) string {
	return applyScopesURL(consoleBase, appID, OptionalMaterialScopes)
}

func applyScopesURL(consoleBase, appID string, scopes []string) string {
	base := strings.TrimRight(strings.TrimSpace(consoleBase), "/")
	id := strings.TrimSpace(appID)
	if base == "" || id == "" || len(scopes) == 0 {
		return ""
	}
	return base + "/" + url.PathEscape(id) + "/auth?q=" + strings.Join(scopes, ",")
}

// RealtimeEndpoint holds a pre-authenticated meeting realtime WebSocket URL returned by
// GET /open-apis/vc/v1/realtime/endpoint. The URL embeds live credentials, so String, GoString,
// MarshalText, and MarshalJSON always return a redacted placeholder; call WebSocketURL only when dialing.
type RealtimeEndpoint struct {
	websocketURL string
}

const redactedRealtimeEndpoint = "<redacted realtime endpoint>"

// NewRealtimeEndpoint wraps a pre-authenticated realtime WebSocket URL.
func NewRealtimeEndpoint(websocketURL string) RealtimeEndpoint {
	return RealtimeEndpoint{websocketURL: strings.TrimSpace(websocketURL)}
}

// WebSocketURL returns the raw pre-authenticated WebSocket URL for dialing. Callers must never log it.
func (e RealtimeEndpoint) WebSocketURL() string { return e.websocketURL }

// Empty reports whether no WebSocket URL is present.
func (e RealtimeEndpoint) Empty() bool { return e.websocketURL == "" }

func (e RealtimeEndpoint) String() string {
	if e.websocketURL == "" {
		return ""
	}
	return redactedRealtimeEndpoint
}

func (e RealtimeEndpoint) GoString() string {
	if e.websocketURL == "" {
		return "larkmeetingwire.RealtimeEndpoint{}"
	}
	return "larkmeetingwire.RealtimeEndpoint{<redacted>}"
}

func (e RealtimeEndpoint) MarshalText() ([]byte, error) {
	return []byte(e.String()), nil
}

func (e RealtimeEndpoint) MarshalJSON() ([]byte, error) {
	return json.Marshal(e.String())
}

// TranscriptItem is one in-meeting caption sentence from GET /open-apis/vc/v1/bots/events.
type TranscriptItem struct {
	Speaker       string     `json:"speaker,omitempty"`
	SpeakerOpenID OpenID     `json:"speaker_open_id,omitempty"`
	Text          string     `json:"text"`
	StartTimeMs   int64      `json:"start_time_ms,omitempty"`
	EndTimeMs     int64      `json:"end_time_ms,omitempty"`
	SentenceID    SentenceID `json:"sentence_id,omitempty"`
}

// ChatItem is one in-meeting chat message from GET /open-apis/vc/v1/bots/events.
type ChatItem struct {
	Sender       string      `json:"sender,omitempty"`
	SenderOpenID OpenID      `json:"sender_open_id,omitempty"`
	MsgType      ChatMsgType `json:"msg_type,omitempty"`
	Text         string      `json:"text"`
	ImageKey     ResourceKey `json:"image_key,omitempty"`
	FileKey      ResourceKey `json:"file_key,omitempty"`
	FileName     string      `json:"file_name,omitempty"`
	Links        []string    `json:"links,omitempty"`
	TimeMs       int64       `json:"time_ms,omitempty"`
	MessageID    MessageID   `json:"message_id,omitempty"`
}

// ShareItem is one magic-share document event (started or ended) from GET /open-apis/vc/v1/bots/events.
type ShareItem struct {
	Action         ShareAction `json:"action"`
	ShareID        ShareID     `json:"share_id,omitempty"`
	Title          string      `json:"title,omitempty"`
	URL            string      `json:"url,omitempty"`
	ObjType        DocObjType  `json:"obj_type,omitempty"`
	FileToken      DocToken    `json:"file_token,omitempty"`
	SharedBy       string      `json:"shared_by,omitempty"`
	SharedByOpenID OpenID      `json:"shared_by_open_id,omitempty"`
	TimeMs         int64       `json:"time_ms,omitempty"`
}

// SharedDoc is the result of attempting to read a shared Feishu cloud document with the bot's tenant token.
// UnreadableReason is set when content could not be read (for example missing scope or no document access).
type SharedDoc struct {
	Title            string     `json:"title,omitempty"`
	URL              string     `json:"url,omitempty"`
	ObjType          DocObjType `json:"obj_type,omitempty"`
	Token            DocToken   `json:"token,omitempty"`
	Content          string     `json:"content,omitempty"`
	UnreadableReason string     `json:"unreadable_reason,omitempty"`
}

// ParticipantEvent is a participant join or leave activity from GET /open-apis/vc/v1/bots/events.
type ParticipantEvent struct {
	Action   ParticipantAction `json:"action"`
	UserName string            `json:"user_name,omitempty"`
	OpenID   OpenID            `json:"open_id,omitempty"`
}

// EventsPage is one page of parsed in-meeting events from GET /open-apis/vc/v1/bots/events.
type EventsPage struct {
	Transcripts  []TranscriptItem   `json:"transcripts,omitempty"`
	Chats        []ChatItem         `json:"chats,omitempty"`
	Shares       []ShareItem        `json:"shares,omitempty"`
	Participants []ParticipantEvent `json:"participants,omitempty"`
	PageToken    string             `json:"page_token,omitempty"`
	HasMore      bool               `json:"has_more,omitempty"`
	Ended        bool               `json:"ended,omitempty"`
}

// MeetingParticipant is one participant returned by GET /open-apis/vc/v1/meetings/{id}.
type MeetingParticipant struct {
	UserName  string `json:"user_name,omitempty"`
	OpenID    OpenID `json:"open_id,omitempty"`
	UserType  int    `json:"user_type,omitempty"`
	JoinTime  int64  `json:"join_time,omitempty"`
	LeaveTime int64  `json:"leave_time,omitempty"`
}

// MeetingInfo is the meeting summary returned by GET /open-apis/vc/v1/meetings/{id}.
type MeetingInfo struct {
	MeetingID    MeetingID            `json:"meeting_id,omitempty"`
	MeetingNo    string               `json:"meeting_no,omitempty"`
	Topic        string               `json:"topic,omitempty"`
	Status       MeetingStatus        `json:"status,omitempty"`
	StartTime    int64                `json:"start_time,omitempty"`
	EndTime      int64                `json:"end_time,omitempty"`
	Participants []MeetingParticipant `json:"participants,omitempty"`
}

// Invite is a decoded vc.bot.meeting_invited_v1 event.
type Invite struct {
	EventID       EventID   `json:"event_id,omitempty"`
	MeetingID     MeetingID `json:"meeting_id,omitempty"`
	MeetingNo     string    `json:"meeting_no,omitempty"`
	Topic         string    `json:"topic,omitempty"`
	CallID        CallID    `json:"call_id,omitempty"`
	InviterOpenID OpenID    `json:"inviter_open_id,omitempty"`
	InviterName   string    `json:"inviter_name,omitempty"`
	BotOpenID     OpenID    `json:"bot_open_id,omitempty"`
}

// Ended is a decoded vc.bot.meeting_ended_v1 event.
type Ended struct {
	EventID   EventID   `json:"event_id,omitempty"`
	MeetingID MeetingID `json:"meeting_id,omitempty"`
	MeetingNo string    `json:"meeting_no,omitempty"`
	Topic     string    `json:"topic,omitempty"`
	BotOpenID OpenID    `json:"bot_open_id,omitempty"`
}

// ConfigureResult is the response body of POST /api/v1/bots/feishu/meetings/configure.
type ConfigureResult struct {
	OK               bool           `json:"ok"`
	Configured       bool           `json:"configured"`
	Published        bool           `json:"published"`
	Skipped          bool           `json:"skipped,omitempty"`
	VersionID        VersionID      `json:"version_id,omitempty"`
	Issue            ConfigureIssue `json:"issue,omitempty"`
	Reason           string         `json:"reason,omitempty"`
	ApplyURL         string         `json:"apply_url,omitempty"`
	MaterialApplyURL string         `json:"material_apply_url,omitempty"`
	ConsoleURL       string         `json:"console_url,omitempty"`
}

// IsEndedStatus reports whether a status string returned by bots/events unambiguously indicates the meeting
// has ended. Live or unknown values return false so transient or unrecognized statuses never terminate a live session.
func IsEndedStatus(status string) bool {
	s := strings.ToLower(strings.TrimSpace(status))
	if s == "" {
		return false
	}
	if s == "3" {
		return true
	}
	for _, live := range []string{"ongoing", "start", "in_meeting", "in meeting", "active", "join"} {
		if strings.Contains(s, live) {
			return false
		}
	}
	for _, ended := range []string{"ended", "finished", "finish", "over", "closed", "end"} {
		if strings.Contains(s, ended) {
			return true
		}
	}
	return false
}

// IsMeetingEndedMessage reports whether an Open Platform error message states that the meeting has ended.
func IsMeetingEndedMessage(msg string) bool {
	lower := strings.ToLower(msg)
	return strings.Contains(lower, "meeting has ended") || strings.Contains(msg, "会议已结束") // i18n-ignore: third-party Feishu error text
}

// DecodeInvite tolerantly decodes a vc.bot.meeting_invited_v1 payload in either its full schema-2.0 envelope
// form ({header:{event_id}, event:{call_id, bot, inviter, meeting}}) or its unwrapped inner event form.
// It returns ok=false when neither meeting_no nor meeting_id is present.
func DecodeInvite(raw []byte) (Invite, bool) {
	root, ok := decodeJSONObject(raw)
	if !ok {
		return Invite{}, false
	}
	header := objectField(root, "header")
	ev := objectField(root, "event")
	if ev == nil {
		ev = root
	}
	meeting := firstObject(objectField(ev, "meeting"), objectField(root, "meeting"))
	inviter := firstObject(objectField(ev, "inviter"), objectField(root, "inviter"))
	operator := firstObject(objectField(ev, "operator"), objectField(root, "operator"))
	bot := firstObject(objectField(ev, "bot"), objectField(root, "bot"))

	meetingNo := firstNonEmpty(
		stringField(meeting, "meeting_no"),
		stringField(ev, "meeting_no"),
		stringField(root, "meeting_no"),
	)
	meetingID := firstNonEmpty(
		stringField(meeting, "id"),
		stringField(meeting, "meeting_id"),
		stringField(ev, "meeting_id"),
		stringField(root, "meeting_id"),
	)
	if meetingNo == "" && meetingID == "" {
		return Invite{}, false
	}

	inviterOpenID := firstNonEmpty(
		entityOpenID(inviter),
		entityOpenID(operator),
		idValue(ev["operator_id"]),
		idValue(root["operator_id"]),
	)
	inviterName := firstNonEmpty(
		stringField(inviter, "user_name"),
		stringField(inviter, "name"),
		stringField(operator, "user_name"),
		stringField(operator, "name"),
	)
	callID := firstNonEmpty(
		stringField(ev, "call_id"),
		stringField(root, "call_id"),
		stringField(meeting, "call_id"),
	)

	return Invite{
		EventID:       EventID(firstNonEmpty(stringField(header, "event_id"), stringField(root, "event_id"))),
		MeetingID:     MeetingID(meetingID),
		MeetingNo:     meetingNo,
		Topic:         firstNonEmpty(stringField(meeting, "topic"), stringField(ev, "topic"), stringField(root, "topic")),
		CallID:        CallID(callID),
		InviterOpenID: OpenID(inviterOpenID),
		InviterName:   inviterName,
		BotOpenID:     OpenID(entityOpenID(bot)),
	}, true
}

// DecodeEnded tolerantly decodes a vc.bot.meeting_ended_v1 payload in either wrapped or unwrapped form.
// It returns ok=false when neither meeting_id nor meeting_no is present.
func DecodeEnded(raw []byte) (Ended, bool) {
	root, ok := decodeJSONObject(raw)
	if !ok {
		return Ended{}, false
	}
	header := objectField(root, "header")
	ev := objectField(root, "event")
	if ev == nil {
		ev = root
	}
	meeting := firstObject(objectField(ev, "meeting"), objectField(root, "meeting"))
	bot := firstObject(objectField(ev, "bot"), objectField(root, "bot"))

	meetingID := firstNonEmpty(
		stringField(meeting, "id"),
		stringField(meeting, "meeting_id"),
		stringField(ev, "meeting_id"),
		stringField(root, "meeting_id"),
	)
	meetingNo := firstNonEmpty(
		stringField(meeting, "meeting_no"),
		stringField(ev, "meeting_no"),
		stringField(root, "meeting_no"),
	)
	if meetingID == "" && meetingNo == "" {
		return Ended{}, false
	}
	return Ended{
		EventID:   EventID(firstNonEmpty(stringField(header, "event_id"), stringField(root, "event_id"))),
		MeetingID: MeetingID(meetingID),
		MeetingNo: meetingNo,
		Topic:     firstNonEmpty(stringField(meeting, "topic"), stringField(ev, "topic"), stringField(root, "topic")),
		BotOpenID: OpenID(entityOpenID(bot)),
	}, true
}

// PayloadShape describes an undecodable event payload by top-level key names and event_type only,
// omitting values so open IDs, meeting numbers, and topics never enter logs.
func PayloadShape(raw []byte) string {
	root, ok := decodeJSONObject(raw)
	if !ok {
		return "non-object"
	}
	keys := make([]string, 0, len(root))
	for k := range root {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	header := objectField(root, "header")
	evType := firstNonEmpty(stringField(header, "event_type"), stringField(root, "event_type"))
	joined := strings.Join(keys, ",")
	if evType != "" {
		return joined + " type=" + evType
	}
	return joined
}

func decodeJSONObject(raw []byte) (map[string]any, bool) {
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil || m == nil {
		return nil, false
	}
	return m, true
}

func objectField(m map[string]any, key string) map[string]any {
	if m == nil {
		return nil
	}
	sub, _ := m[key].(map[string]any)
	return sub
}

func firstObject(candidates ...map[string]any) map[string]any {
	for _, c := range candidates {
		if c != nil {
			return c
		}
	}
	return nil
}

func stringField(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	s, _ := m[key].(string)
	return strings.TrimSpace(s)
}

func entityOpenID(entity map[string]any) string {
	if entity == nil {
		return ""
	}
	return firstNonEmpty(idValue(entity["id"]), stringField(entity, "open_id"))
}

func idValue(v any) string {
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x)
	case map[string]any:
		return firstNonEmpty(stringField(x, "open_id"), stringField(x, "id"))
	default:
		return ""
	}
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

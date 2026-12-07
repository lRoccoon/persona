package prompts

// OwnerWordsTriage is the system prompt that sorts a batch of the owner's own messages into their tasks
// (assistant/owner_words_triage, docs/assistant/owner-utterances.md "Triage"). Its instructions are English; Language
// is the language its reasons and new task titles are written in, the owner's (the language's own name, "English",
// "日本語"; empty for Simplified Chinese).
type OwnerWordsTriage struct {
	Language string
}

// RenderOwnerWordsTriage renders the triage's system prompt.
func RenderOwnerWordsTriage(d OwnerWordsTriage) string {
	return render("assistant/owner_words_triage", d)
}

// OwnerWordsTriageInput is one batch as the triage model reads it: the user message, JSON data and never instructions.
// SortedAt is when it is sorted; Lines are the owner's messages, oldest first; Tasks the tasks open while they were written;
// Projects and Lanes what a new task may name;
// Corrections the owner's latest re-sortings, newest first.
type OwnerWordsTriageInput struct {
	SortedAt    string                       `json:"sorted_at"` // when the batch is sorted (RFC 3339): how old each line is
	Lines       []OwnerWordsTriageLine       `json:"lines"`
	Tasks       []OwnerWordsTriageTask       `json:"tasks"`
	Projects    []string                     `json:"projects"`
	Lanes       []OwnerWordsTriageLane       `json:"lanes"`
	Corrections []OwnerWordsTriageCorrection `json:"corrections"`
}

// OwnerWordsTriageLine is one of the owner's messages: its id, time (RFC 3339), channel (persona or terminal), the
// place it was written (tab, directory, conversation), its text, the turns around it, the lane it was sent to and
// where its session's recent messages went.
type OwnerWordsTriageLine struct {
	ID           string                 `json:"id"`
	At           string                 `json:"at"`
	Channel      string                 `json:"channel"`
	Tab          string                 `json:"tab,omitempty"`
	Directory    string                 `json:"directory,omitempty"`
	Conversation string                 `json:"conversation,omitempty"`
	Text         string                 `json:"text"`
	Before       []OwnerWordsTriageTurn `json:"before,omitempty"`
	After        []OwnerWordsTriageTurn `json:"after,omitempty"`
	Later        []OwnerWordsTriageTurn `json:"later,omitempty"` // how the conversation went on after "after" (#25154)
	Lane         string                 `json:"lane,omitempty"`
	SessionHint  *OwnerWordsTriageHint  `json:"session_hint,omitempty"`
}

// OwnerWordsTriageTurn is one turn around a message: who said it (user or assistant) and what, cut short.
type OwnerWordsTriageTurn struct {
	Role string `json:"role"`
	Text string `json:"text"`
}

// OwnerWordsTriageHint is where a session's recent messages went: the task, and how many of them.
type OwnerWordsTriageHint struct {
	Task  string `json:"task"`
	Lines int    `json:"lines"`
}

// OwnerWordsTriageTask is one of the owner's open tasks: its id, title, notes (cut short), project, the owner's latest
// messages already on it (newest first) and the Agents' sessions working on it.
type OwnerWordsTriageTask struct {
	ID      string   `json:"id"`
	Title   string   `json:"title"`
	Notes   string   `json:"notes,omitempty"`
	Project string   `json:"project,omitempty"`
	Created string   `json:"created,omitempty"` // when the to-do was made (a date), #25154
	Done    string   `json:"done,omitempty"`    // when it was finished, if it is
	Latest  []string `json:"latest,omitempty"`
	// Suggested: an earlier sort suggested this task and the owner has not confirmed it yet; it is not on their list.
	Suggested bool                      `json:"suggested,omitempty"`
	Sessions  []OwnerWordsTriageSession `json:"sessions,omitempty"`
}

// OwnerWordsTriageSession is an Agent's session working on a task: its title and directory.
type OwnerWordsTriageSession struct {
	Title     string `json:"title,omitempty"`
	Directory string `json:"directory,omitempty"`
}

// OwnerWordsTriageLane is an Agent's session a new task may name as its lane: the id the batch gives it, its tab,
// directory and title.
type OwnerWordsTriageLane struct {
	ID        string `json:"id"`
	Tab       string `json:"tab,omitempty"`
	Directory string `json:"directory,omitempty"`
	Title     string `json:"title,omitempty"`
}

// OwnerWordsTriageCorrection is how the owner re-sorted an earlier message: its text, what the triage made of it (was)
// and what the owner says it is (now: attach, new or not_task), with the task's title when known.
type OwnerWordsTriageCorrection struct {
	Text  string `json:"text"`
	Was   string `json:"was"`
	Now   string `json:"now"`
	Title string `json:"title,omitempty"`
}

package prompts

// AssistantStoppedTasks tells an assistant conversation, inside the delivered user message's leading
// <persona-context> block, which background tasks or monitors were stopped when the owner chose
// "stop background tasks and send".
type AssistantStoppedTasks struct {
	Tasks    []string
	Language string
}

// RenderAssistantStoppedTasks renders assistant/stopped_tasks as an attribute-free <persona-context> block
// that transcript.StripSnapshot hides from the user's bubble while delivering it to the model.
func RenderAssistantStoppedTasks(v AssistantStoppedTasks) string {
	if len(v.Tasks) == 0 {
		return ""
	}
	return render("assistant/stopped_tasks", v)
}

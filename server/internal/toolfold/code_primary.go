package toolfold

import "strings"

// CodePrimaryDirect keeps knowledge lookup, interaction, supervision, collaboration
// and structured-content tools directly callable in primary Code Mode.
// This is a loading policy over the session's already authorized catalog.
func CodePrimaryDirect(name string) bool {
	switch name {
	case "kb_search", "kb_get", "code_exec", "persona_tools_search", "persona_tool_call",
		"ask_user", "ask_user_withdraw", "ask_escalate", "interaction_answer", "notify_user",
		"supervision_finish", "task_review", "task_decided", "report_to_supervisor", "leader_progress", "wait_until",
		"conversation_send", "agent_send", "agent_send_advanced", "a2a_send", "task_plan", "task_plan_withdraw",
		"agent_start", "agent_interrupt", "agent_switch", "agent_modes", "task_spawn", "task_dispatch", "task_external_run",
		"page", "owner_action_prepare", "file_transfer", "todo_visual", "lark_image", "phone_photo_get", "phone_photos_contact_sheet",
		"mail_save_attachment", "meeting_artifacts", "meeting_photo_note", "computer_state", "computer_run", "browser_look":
		return true
	}
	return strings.HasPrefix(name, "view_") || strings.HasPrefix(name, "secret_") ||
		strings.HasPrefix(name, "artifact_") || strings.Contains(name, "oauth") || strings.HasSuffix(name, "_unlock")
}

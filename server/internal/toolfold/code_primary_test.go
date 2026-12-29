package toolfold

import "testing"

func TestCodePrimaryDirect(t *testing.T) {
	for _, name := range []string{
		"ask_user", "ask_user_withdraw", "ask_escalate", "interaction_answer", "notify_user",
		"supervision_finish", "task_review", "task_decided", "report_to_supervisor", "wait_until",
		"view_show", "view_update", "view_get", "secret_store", "secret_run", "connector_oauth_start",
		"conversation_send", "agent_send", "task_plan", "a2a_send", "file_transfer", "lark_image",
		"phone_photo_get", "phone_photos_contact_sheet",
		"kb_search", "kb_get", "page", "code_exec", "persona_tools_search",
	} {
		if !CodePrimaryDirect(name) {
			t.Errorf("%s must stay direct", name)
		}
	}
	for _, name := range []string{
		"todo_list", "todo_update", "agents_list", "agent_read",
		"conversation_read", "mail_search", "mail_send",
		"phone_photos_recent", "phone_photos_albums", "phone_photos_delete",
		"phone_photos_review_create", "phone_photos_review_status",
		"unclassified_tool",
	} {
		if CodePrimaryDirect(name) {
			t.Errorf("%s must be searchable", name)
		}
	}
}

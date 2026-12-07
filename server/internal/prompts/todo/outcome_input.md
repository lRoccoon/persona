{{if eq .Language "日本語"}}タスク：{{.Title}}
{{with .Prompt}}
依頼時の要件：
{{.}}
{{end}}{{range .Replies}}
Agent（{{.Machine}}{{with .Cwd}} · {{.}}{{end}}）の最終返信：
{{.Text}}
{{end}}{{with .Report}}
Agentの完了報告：
{{.}}
{{end}}{{with .Review}}
承認したレビュー：
{{with .Note}}{{.}}
{{end}}{{range .Checks}}- {{.Criterion}}：{{.Evidence}}
{{end}}{{end}}{{else if .Language}}Task: {{.Title}}
{{with .Prompt}}
Original requirements:
{{.}}
{{end}}{{range .Replies}}
Agent ({{.Machine}}{{with .Cwd}} · {{.}}{{end}})'s final reply:
{{.Text}}
{{end}}{{with .Report}}
The Agent's completion report:
{{.}}
{{end}}{{with .Review}}
The review that accepted it:
{{with .Note}}{{.}}
{{end}}{{range .Checks}}- {{.Criterion}}: {{.Evidence}}
{{end}}{{end}}{{else}}任务：{{.Title}}
{{with .Prompt}}
派活时的要求：
{{.}}
{{end}}{{range .Replies}}
Agent（{{.Machine}}{{with .Cwd}} · {{.}}{{end}}）最后的回复：
{{.Text}}
{{end}}{{with .Report}}
Agent 的完成报告：
{{.}}
{{end}}{{with .Review}}
验收通过的评审：
{{with .Note}}{{.}}
{{end}}{{range .Checks}}- {{.Criterion}}：{{.Evidence}}
{{end}}{{end}}{{end}}

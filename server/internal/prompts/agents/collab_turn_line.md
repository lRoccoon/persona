[{{.ID}}@{{.Revision}}{{if .RunID}} {{.RunID}}{{end}}] {{.Sender}}: {{.Text}}
{{- range .Notes}}
  ↳ {{.Kind}} ({{.By}}, {{.ID}}): {{.Text}}
{{- end -}}

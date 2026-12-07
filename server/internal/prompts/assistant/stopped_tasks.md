<persona-context>
{{if eq .Language "简体中文"}}⚠️ 主人选择先停止后台任务再发送下面这条消息，这段对话里还在跑的后台任务 / 监控已随进程一起停了：
{{range .Tasks}}- {{ctx .}}
{{end}}还需要的就重新启动（命令可能只跑了一半，重跑前先看看输出）；不需要了就按下面这条消息处理。
{{- else if eq .Language "日本語"}}⚠️ オーナーがバックグラウンドタスクを停止して下のメッセージを送信することを選んだため、この会話で実行中だったバックグラウンドタスク / 監視はプロセスと一緒に停止しました：
{{range .Tasks}}- {{ctx .}}
{{end}}まだ必要なものがあれば再開してください（コマンドは途中で止まっている可能性があるため、再実行前に出力を確認してください）。不要であれば下のメッセージに対応してください。
{{- else}}⚠️ The owner chose to stop background tasks before sending the message below, so the background tasks / monitors running in this conversation were stopped with its process:
{{range .Tasks}}- {{ctx .}}
{{end}}Restart any that are still needed (commands may have stopped halfway, so check their output before rerunning); otherwise handle the message below.
{{- end}}
</persona-context>

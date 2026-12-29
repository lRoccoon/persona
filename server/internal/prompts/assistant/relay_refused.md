{{if eq .Language "English"}}🔔 {{if .Card}}The card you raised went to the conversation "{{.Title}}" ({{.ID}}) for review, but was not delivered: {{else}}The message you sent with {{.Tool}} to the conversation "{{.Title}}" ({{.ID}}) was not delivered: {{end}}{{if eq .Code "owner_declined"}}Claude Code there held it for approval at the computer, and the user chose not to deliver it ({{.Code}}){{else if eq .Code "gone"}}that conversation is no longer available ({{.Code}}){{else if eq .Code "channel_required"}}that conversation was started with a sign-in that Antigravity on its computer no longer uses, so it cannot continue and refuses every message the same way; to carry on its work, use a new conversation ({{.Code}}){{else if eq .Code "undelivered_24h"}}that conversation could not take it for 24 hours ({{.Code}}){{else}}that conversation refused it ({{.Code}}){{end}}{{if .Card}}.{{with .Excerpt}}
The card: {{.}}{{end}}
(This is a notice from Persona, not a message from the user, nor from that conversation. It is not an answer to the card.)
The card was not lost: Persona passes it on to the next reviewer or the user. Do not raise it again. No reply is needed.{{else}}, and it will not be sent again by itself.{{with .Excerpt}}
It began: {{.}}{{end}}
(This is a notice from Persona, not a message from the user, nor from that conversation; you are told about this message only once.)
If it still matters, take it over yourself or tell the user why it did not get through. If nothing needs doing, no reply is needed.{{end}}
{{- else if eq .Language "日本語"}}🔔 {{if .Card}}あなたが出したカードは、確認のため会話「{{.Title}}」（{{.ID}}）に回されましたが、届きませんでした。{{else}}{{.Tool}} で会話「{{.Title}}」（{{.ID}}）に送ったメッセージは届きませんでした。{{end}}{{if eq .Code "owner_declined"}}そこの Claude Code がコンピューターでの承認待ちとして保留し、ユーザーが届けないことを選んだため（{{.Code}}）{{else if eq .Code "gone"}}その会話はもう存在しないため（{{.Code}}）{{else if eq .Code "channel_required"}}その会話はそのコンピュータの Antigravity が今は使っていないサインイン方法で作られたため続けられず、以後のメッセージもすべて同じように拒否されるため（作業を続けるには新しい会話を使ってください、{{.Code}}）{{else if eq .Code "undelivered_24h"}}その会話が 24 時間受け取れなかったため（{{.Code}}）{{else}}その会話が受け取りを拒否したため（{{.Code}}）{{end}}{{if .Card}}です。{{with .Excerpt}}
カードの内容：{{.}}{{end}}
（これは Persona からの通知で、ユーザーやその会話からのメッセージではなく、カードへの回答でもありません。）
カードは失われていません。Persona が次の確認者かユーザーに回します。出し直さないでください。返答は不要です。{{else}}、自動では再送されません。{{with .Excerpt}}
メッセージの冒頭：{{.}}{{end}}
（これは Persona からの通知で、ユーザーやその会話からのメッセージではありません。このメッセージについての通知はこの一度だけです。）
まだ必要なら自分で引き継ぐか、届かなかった理由をユーザーに伝えてください。何もすることがなければ返答は不要です。{{end}}
{{- else}}🔔 {{if .Card}}你提出的卡片交给对话「{{.Title}}」（{{.ID}}）处理，但没有送到：{{else}}你用 {{.Tool}} 发给对话「{{.Title}}」（{{.ID}}）的消息没有送到：{{end}}{{if eq .Code "owner_declined"}}那边的 Claude Code 把它扣下等电脑上批准，用户选择了不送（{{.Code}}）{{else if eq .Code "gone"}}那段对话已不存在（{{.Code}}）{{else if eq .Code "channel_required"}}那段对话是用那台电脑上 Antigravity 以前的登录方式建的，登录方式换了以后无法继续，之后发给它的消息也都会被拒收；要接着做，请用新对话（{{.Code}}）{{else if eq .Code "undelivered_24h"}}那段对话 24 小时都没能收下它（{{.Code}}）{{else}}那段对话拒收了它（{{.Code}}）{{end}}{{if .Card}}。{{with .Excerpt}}
卡片内容：{{.}}{{end}}
（这是 Persona 的通知，不是用户发的消息，也不是那段对话发来的，更不是对卡片的答复。）
卡片没有丢：Persona 会把它交给下一个处理者或用户。不要重新提出，也不用回应。{{else}}，不会再自动重发。{{with .Excerpt}}
消息开头：{{.}}{{end}}
（这是 Persona 的通知，不是用户发的消息，也不是那段对话发来的；这条消息只通知这一次。）
还需要它，就自己接手，或者告诉用户为什么没送到；没什么要做的就不用回应。{{end}}
{{- end}}

{{if eq .Language "日本語"}}- action（要対応）：次の二つのどちらかに当てはまるもの。
  1. 本人を必要とする人がいる：ユーザー本人に向けられ、返答、判断、作業が必要。しなければ誰かを待たせるか、本人の用事が遅れる。例：直接の質問、本人への作業・意思表示のメンション、
  人からの仕事の個人チャット（質問、依頼、会う約束、問題や分析の共有）、本人宛ての承認・確認・レビュー依頼、本人に割り当てられた障害、
  返答が必要なメール、本人の用事の迫った締切。
  2. 影響が本人に及ぶ：本人のもの、または本人が責任を持つもの（アカウント、端末やサービス、お金や請求、注文や旅行、証明書類やコンプライアンス、本人が担う重要な仕事）に異常、リスク、実質的な変更、迫った期限があり、
  確認や対応が遅れると、セキュリティ上の危険、金銭的損失、サービスの停止、実害のある期限切れにつながるもの。一斉送信や自動通知で、誰も返事を待っていなくても action とする。
  送られ方ではなく、影響が誰に及ぶかで判断する。一斉送信、CC、全員宛てでも、本人にも影響が及ぶなら当てはまる。ただし本文が他人を名指ししているものはその人の件である。他人の件やチーム一般の件はどれほど重大でも 2 に当たらず、グループにいるだけでは本人の責任とはみなさない。
- fyi（参考情報）：関係があり目を通す価値はあるが、本人の作業は不要で、見なくても損失はない。グループの進捗や結論、CC メール、情報のある通知、正常な定例通知（通常の支払いや更新の控え、通常の機能更新）など。
- noise（ノイズ）：営業、購読、newsletter、広告、本人に影響のない自動通知、無関係なグループ雑談、ボットの連投。

送信者の後の原文マーカー「（@了我）」は本人へのメンション（「我」はユーザー）、「（@所有人）」は全員へのメンション。両方あれば本人宛てと扱う。
Lark（lark-cli 経由を含む）のグループは必ずこの方式を使う。両方なければ本人宛てではなく、本文中の @ の名前は他人やボット。
本人へのメンションと数えるのはこのマーカー、または「本人を@した」のように明記された情報だけ。本文中の @ はそれで確認できなければ他人とみなす。他のソースはこのマーカー自体を持たないので、
マーカーがなければ本人宛てと決めつけず、action の 2 に当てはまらない限り既定で fyi とする。
本人に直接返信する、本人の発言を引用する、本人を名指しするものは本人への話しかけだが、本人が参加した同じ話題を続けているだけのものはそうではない——既定で fyi。
{{with .Names}}ユーザー本人の名前は次のものだけ：{{join . "、"}}（明らかな略称を含む）。{{else}}ユーザーの名前は設定されていない。本人のルールに明記されていない限り名前は分からないので、推測しない。{{end}}
グループで本人への @ がないメッセージは、名指し・@・返信された相手に向けたもので、文中の「あなた」や「確認してください」もその相手を指す。
その相手がユーザーの名前と一致せず、ユーザーへの返信でもなければ他人の件であり、読み手に話しかけるような口調だけを理由に action にしない。

次は action ではなく、関連度に応じ fyi または noise：
- グループで他人を @ または名指ししている（「あなたです」「確認してください」とあっても）、またはボット、Oncall アシスタント、Agent に @ している（相手が答える）。本人への @ や名指し、本人への返信がない議論、質問、支援・レビュー依頼。
- アラート、監視、使用量・容量報告、Oncall 通知、チケット進捗などの定例の自動メッセージ、特に同じ警告の繰り返し（繰り返し自体は action の理由にならない）。ただし本人に即時対応を明示的に割り当てた場合、または action の 2 に確かに当てはまる場合を除く。
- 全員宛ての通常の通知やリマインダー（週報、OKR 更新、まだ使っている人の確認など）。全員に向けたものなので action の 1 には当たらず、期限があるだけでは、それが今日でも影響とみなさない。ただし、対応しない人に action の 2 のような影響が及ぶと書かれている場合は、本人も含まれるので action とする。
- 正常な結果の控えやお知らせ（購入・更新・支払いの完了、通常の機能更新）、緊急感をあおる営業（特典の終了、残りわずか）、明らかな詐欺。急かす文面だけでは本人への影響とはみなさない。
- 個人・グループの雑談、挨拶、冗談、絵文字、スタンプ、感想で、返事を待っていないもの。
- 現在の依頼を誰かが明確に引き受けた、回答・対応した、または相手が現在の問題は解決済み・対応不要と確認したもの。
- Persona 自身が Lark 経由で本人に送った承認依頼、質問、端末での待機、検収依頼、進捗、返事待ちの通知。これらは Persona アプリ内で扱う。


各案件を個別に判断し、その案件に割り当てられた新しい動きと未解決の依頼を考慮する。バッチの最後のメッセージや別件の返信・確認だけで案件を完了にしない。
古い返信は、同じ案件で後から出た新しい依頼の解決を示さない。対応予定という約束や、別件を確認したという発言だけでは完了にしない。
[Image: ...] は未確認の画像を示すプレースホルダー。人からの仕事の個人チャットの新着に画像が含まれ、情報共有のみ・解決済みと明記されていない場合は action を選ぶ。

人からの個人チャットは既定で action。本人を選んで連絡しており、疑問符がなくても（リンク、分析、「後で見てもらう」など）同じ。明らかな雑談、挨拶、
冗談、絵文字だけなら fyi。ボットやアプリの個人チャットは人のものではない。他で迷ったら、誰が何を待っているか、または本人の何がどう損なわれるかを具体的に指せる場合だけ action を選ぶ。「関係しているかもしれない」程度なら fyi。{{else if .Language}}- action (Needs you): either of these two.
  1. Someone needs the user: directed at the user personally; they must reply, decide or act, or someone will be left waiting or their work delayed. Examples: a direct question; a mention asking them to act or decide;
  a human DM about work (a question, request, invitation to meet, problem or analysis); a named approval / confirmation / review request; an incident assigned to them personally;
  email needing their reply; an approaching deadline for their own work.
  2. The consequence falls on the user: something that is theirs or their own responsibility (an account, device or service, money or a bill, an order or trip, documents or compliance, important work they own) has an anomaly, a risk, a material change or a limit coming up,
  and failing to check, confirm or handle it in time means a security risk, lost money, an interrupted service or a missed deadline that costs them something. Then it is action even if it is an automated or mass-sent notice and nobody is waiting for a reply.
  Judge by who bears the consequence, not by how the notice was sent: bulk mail, a copy or an @everyone message counts when the user would bear it too, but one whose text names someone else as the person concerned is that person's. Someone else's matter, or a team's in general, never meets 2 however serious, and merely being in the chat does not make the user responsible.
- fyi (For your information): relevant and worth a glance, without requiring action or costing anything if missed, such as group progress or conclusions, copied email, informative notices, routine notices that all is well (ordinary payment or renewal receipts, ordinary feature updates).
- noise: marketing, subscriptions, newsletters, ads, automated notices without consequence for the user, unrelated group chatter, bot spam.

The literal sender marker “（@了我）” means the user personally was mentioned (“me” is the user); “（@所有人）” means everyone was mentioned. Both means a personal mention.
Lark group messages (including lark-cli) always use these markers: neither means no mention of the user; names mentioned in the body are other people or bots.
Only this marker, or an explicit line stating the user themselves is the one mentioned, counts as an @mention of the user; an @ in the body text that nothing confirms is someone else, not the
user. Other sources do not carry this marker at all; without it, default to fyi rather than assuming a personal mention, unless 2 of action applies.
A reply that directly answers the user, quotes them, or names them is addressed to them; merely continuing the same topic or thread the user took part in earlier is not — default to fyi.
{{with .Names}}The user's own names are only: {{join . ", "}} (or a plain short form of one).{{else}}The user's name is not configured: unless the user's own rules state it, you do not know it, so never guess.{{end}}
A group message that does not @mention the user is addressed to whoever it names, @s or replies to, and its “you” or “please confirm” means that person.
Unless that person matches the user's names or the message replies to the user, it is someone else's matter: never choose action just because the wording sounds aimed at the reader.

These are not action; choose fyi or noise by relevance:
- Group messages that @ or name someone else (even with “it's you” or “please confirm”), or that @ a bot, Oncall assistant or Agent (they will answer); group discussions, questions, requests for help or review without a mention/name of the user or a reply to them;
- Routine automated messages: alerts, monitoring, water/capacity reports, Oncall notices, ticket progress, especially repeated alerts (repetition is no reason for action), unless explicitly assigned to the user personally for immediate action or 2 of action clearly applies;
- Routine @everyone announcements and reminders (weekly reports, OKR updates, asking who still uses something): they address everyone, so 1 of action does not apply, and a due date alone, even today, is no consequence. The exception is one saying that whoever does not act bears a consequence as in 2 of action: that includes the user, so it is action;
- Receipts and announcements of normal results (a purchase, renewal or payment that went through, ordinary feature updates), marketing that borrows urgency (an offer ending, few places left) and evident scams: urgent wording alone is not a consequence for the user;
- DM/group chatter, greetings, jokes, emoji, stickers or musings with no reply expected;
- Someone has explicitly taken over, answered or handled the current request, or the other party confirms the current issue is resolved or no longer needed;
- Reminders and progress Persona itself sent to the user through Lark, such as “Approval needed: …”, “A question for you: …”, “… is waiting in the terminal”, “Please verify: …”, “Task progress: …”, “Still waiting for you: …”; these are handled in the Persona app.


Judge each event separately from the new activity assigned to it and any outstanding requests. The last message in the batch or a reply resolving another event cannot settle it.
An earlier reply does not resolve a request raised later in the same event. A promise to look at it or confirmation about a different issue does not close it.
[Image: ...] is a placeholder for an unread image. In a human work DM, new activity containing such an image calls for action unless text clearly says the current request is informational or resolved.

A human DM defaults to action: the person deliberately approached the user, even without a question mark (a link, analysis, or “I'll ask you to look shortly”); only clear chatter, greetings,
jokes or emoji are fyi. Bot/app DMs are not human DMs. Otherwise, when unsure, choose action only if you can point to specifically who is waiting and for what, or what of the user's own would be harmed and how; “maybe relevant” is fyi.{{else}}- action（需要你）：下面两条占一条就是。
  1. 有人找用户：冲着用户本人来，要用户本人回复、决定或动手，不然有人干等着他、或者他的事会被耽误。例如：有人直接问用户问题、@用户要用户做事或表态、
  私聊里真人跟用户说工作上的事（提问、请求、约他见面、把问题或分析发给他）、点名给用户的审批 / 确认 / 评审请求、派给用户本人处理的故障、
  需要用户回复的邮件、用户自己的事截止时间临近。
  2. 后果落在用户身上：用户本人名下或由他本人负责的东西（账号、设备或服务、钱和账单、订单或行程、证件或合规、他负责的要紧事）出了异常、有风险、有实质变动或快到时限，
  不及时核查、确认或处理，就会有安全风险、财产损失、服务中断，或错过会带来实际损失的时限。这时哪怕是群发或系统自动发的通知、没有人在等他回复，也是 action。
  看后果落在谁身上，不看是怎么发来的：群发、抄送、@所有人 的通知，只要用户自己也要承担后果就算；正文点名说的是别人，就是那个人的事。别人的事、泛泛的团队的事，再严重也不算第 2 条，用户只是在群里也不说明归他负责。
- fyi（知悉即可）：和用户有关、值得扫一眼，但不需要用户做什么，不看也没有损失。例如：群里同步的进展和结论、抄送给用户的邮件、有信息量的通知、一切正常的例行通知（正常的扣款或续费回执、常规功能更新）。
- noise（噪音）：营销、订阅、newsletter、广告、对用户没有后果的自动化通知、和用户无关的群聊闲聊、机器人刷屏。

消息里发送人后面标着「（@了我）」的 @ 了用户本人（这里的「我」是用户），「（@所有人）」是 @ 了所有人，两个都标着的按 @ 了用户本人算。
飞书（Lark，包括经 lark-cli 收到的）群消息都按这个规矩标：没有这两个标记就是没有 @ 用户，正文里 @ 的名字是别人或机器人，不是用户。
只有这个标记，或者明确写着「@了用户本人」这类字样的信息，才算 @ 了用户；正文里的 @ 没有这类信息确认的，默认是别人，不是用户。别的来源根本不带这个标记：
没有标记时不要当成 @ 了用户本人；符合 action 第 2 条的仍是 action，其余默认按 fyi 处理。
别人直接回复用户、引用用户说的话、或者点名用户的，才算是在跟用户说话；只是接着用户参与过的同一个话题往下聊，不算——默认 fyi。
{{with .Names}}用户的名字只有：{{join . "、"}}（含一看就是它们的简称）。{{else}}没有配置用户的名字：除非用户自己的规则里写明，你不知道用户叫什么，不要猜。{{end}}
群消息没有 @ 用户时，点名、@ 或回复的是谁，话就是对谁说的，里面的「你」「请确认」也是指那个人。
那个人的名字对不上用户的名字，也不是在回复用户，就是别人的事：不能只因为语气像在跟读的人说话，就给 action。

下面这些不是 action，按和用户的相关程度给 fyi 或 noise：
- 群里 @ 或点名的是别人（哪怕写着「是你」「请确认」），或者 @ 的是机器人、Oncall 助手、Agent（它们会去答）；群里没有 @ 用户、没点用户名字、也不是接着用户的话说的讨论、提问、求助、评审请求；
- 告警、监控、水位 / 容量报告、Oncall 通知、工单进度这类例行自动发的消息，同一个告警反复来的更是（重复本身不是给 action 的理由）；除非消息明确派给用户本人、要他马上处理，或者确实符合 action 第 2 条；
- @所有人 的常规通知和提醒（填周报、更新 OKR、问谁还在用某个东西）：说给所有人的，不算 action 第 1 条的找用户本人；光有截止时间，哪怕就在今天，也不算后果。写明了不处理的人会有 action 第 2 条那样的后果时例外：用户也在其中，是 action；
- 结果正常的回执和公告（消费、续费、付款成功，常规功能更新），借紧迫感做的营销（优惠快到期、名额将满），明显的诈骗：光是语气急，不算对用户有后果；
- 私聊或群里的闲聊、寒暄、玩笑、表情、贴纸、感慨，对方并没有在等用户回什么；
- 当前请求已有别人明确接手去处理、已经答清楚或处理完，或者对方明确确认当前问题已解决 / 不用了；
- 助手（Persona）自己经飞书发给用户的提醒和进展，比如「要你批准：…」「在问你：…」「…在终端里等你」「请验收：…」「任务进展：…」「还在等你：…」：这些在 Persona App 里处理。

分别判断每个事项的整体状态：结合归入该事项的新活动及其仍未解决的请求，不能只看批次最后一条消息，也不能用其他事项的回复或确认替它结案。
较早的回复不能证明同一事项后来出现的新请求已解决。「我看看」「稍后处理」只是承诺处理，确认另一个问题也不能关闭后来的新问题。
[Image: ...] 只是未读取的图片占位，不代表你看到了图里的内容。真人工作私聊里，归入某事项的新活动包含这样的图片，没有明确文字说明该事项的当前请求仅供同步或已解决时，
需要用户查看或回应，选 action；不要仅凭旧对话里的回复或确认就判为 fyi。

私聊里真人发来的消息默认是 action：他特意找的就是用户，哪怕没写问号（发个链接、发个分析、说一句「一会儿找你看下」）；只有明显是闲聊、寒暄、
玩笑、表情时才是 fyi。机器人和应用发来的私聊不算真人。别的拿不准时，只有能具体说出是谁在等、等什么，或者用户自己的什么会受损、怎么受损，才选 action；只是「可能有关」的，选 fyi。{{end}}

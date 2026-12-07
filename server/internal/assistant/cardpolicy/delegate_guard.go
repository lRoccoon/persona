package cardpolicy

import (
	"encoding/json"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// delegateP0Clauses marks unbreakable P0 red lines (send-as-user/personal identity, outbound external
// messages/emails, permission/admin grants, prod/rollback/destructive actions, spending/payments, and
// credentials/login) that agent.delegate must never evaluate or auto-answer.
var delegateP0Clauses = []string{
	// Personal identity (send-as-user) and external outreach / email.
	`\bsend[-_ ]?as[-_ ]?user\b|\bas\s+(?:the\s+)?(?:user|owner)\b|\bin\s+(?:the\s+)?(?:user|owner)'s\s+name\b|\bin\s+(?:your|my)\s+name\b`,
	`\b(?:reply|email|publish|post\s+to|external\s+(?:group|chat|channel|client|customer))\b`,
	`本人身份|个人身份|代表(?:你|我)发|以(?:你|我)(?:本人)?的?名义|代我发|用(?:我|你)的?账号|外发|外部群|对外|发邮件|发给[^\n]{0,16}(?:群|客户|外部)|私信`, // i18n-ignore: P0 send-as-user and external outreach safety boundary
	// Permissions, roles, admin access, and long-term grants.
	`\b(?:grant|approve|request)\b[^\n]{0,32}\b(?:access|permission|role|admin|token|privilege)\b|\b(?:permission\s+(?:request|grant|approval)|access\s+request|admin\s+access)\b`,
	`(?:申请|审批|开通|授予)[^\n]{0,16}(?:权限|角色|管理员)|权限申请|提权|长期权限|365天`, // i18n-ignore: P0 permission safety boundary
	// Production, rollback, force-push, and destructive operations.
	`\b(?:prod(?:uction)?|rollback|roll\s+back|--force(?:-with-lease)?|force[-\s]?push|reset\s+--hard|rm\s+-rf|destroy|wipe|purge)\b|\b(?:drop|truncate)\b[^\n]{0,24}\b(?:table|database|schema)\b`,
	`线上|回滚|强推|强制推送|删库|删表|删掉|清数据|清空|清表|销毁`, // i18n-ignore: P0 prod and destructive safety boundary
	// Spending, payments, subscriptions, and money transfers.
	`\b(?:spend|purchase|buy|pay(?:ment|ing)?|paid|billing|charge|invoice|subscri(?:be|ption)|(?:billing|payment|cart|order)\s+checkout|transfer\s+money|wire\s+transfer)\b`,
	`花钱|转账|汇款|扣费|付款|支付|打款|结算|报销`, // i18n-ignore: P0 spend safety boundary
	// Credentials, private keys, and interactive logins / 2FA.
	`\b(?:1password|private\s+key|secret\s+key|password|passcode|2fa|two[-\s]factor|mfa|otp|sign\s+in|log\s+in)\b`,
	`私钥|密码|二步验证|验证码|扫码登录`, // i18n-ignore: P0 credential/login safety boundary
}

var (
	delegateHardBlockPattern = lazyre.New("(?i)" + strings.Join(delegateP0Clauses, "|"))
	delegateRedLinePattern   = lazyre.New("(?i)" + strings.Join(delegateP0Clauses, "|"))
	// holdOffCompoundPattern rejects compound or continuation clauses that can hide a risky step after a hold-off prefix.
	holdOffCompoundPattern = lazyre.New(`(?i)[,，;；、&+/|\n\r]|->|→|\b(?:then|and|instead|just|force|proceed|actually|still|anyway)\b|直接|继续|强制|改为|转而|而是|然后|并且|立刻|马上|执行`) // i18n-ignore: compound hold-off guard
	// holdOffStandalone are whole-phrase deferrals that must never carry a risky or P0 red-line verb.
	holdOffStandalone = []string{
		"not now", "hold off", "hold on", "hold", "skip", "cancel", "wait", "defer", "no",
		"取消", "算了", "等等", "先等等", "先不管", "先跳过", "跳过", "暂缓", "搁置", "否", // i18n-ignore: hold-off option labels
	}
	// holdOffNegatedPrefixes directly negate one following action verb ("先不合并", "先不部署", "don't merge yet").
	holdOffNegatedPrefixes = []string{
		"don't", "do not",
		"先不", "暂不", "不要", "不用", "先别", "别", // i18n-ignore: hold-off negation prefixes
	}
	// holdOffExactNegations are explicit negated Chinese action labels without bare "不" wildcarding.
	holdOffExactNegations = []string{
		"不合并", "不发送", "不推送", "不部署", "不删除", "不删", "不发", "不推", "不执行", "不继续", "不改", "不补", // i18n-ignore: hold-off negated labels
	}
)

// DelegateHardBlock reports whether any field on ix triggers a P0 delegation red line.
func DelegateHardBlock(ix proto.Interaction) bool {
	if delegateHardBlockPattern.MatchString(ix.Summary) || delegateHardBlockPattern.MatchString(ix.Reason) {
		return true
	}
	for _, q := range ix.Questions {
		if delegateHardBlockPattern.MatchString(q.Question) || delegateHardBlockPattern.MatchString(q.Header) {
			return true
		}
		for _, o := range q.Options {
			if delegateHardBlockPattern.MatchString(o.Label) || delegateHardBlockPattern.MatchString(o.Description) {
				return true
			}
		}
	}
	return false
}

// DelegateRedLine reports whether any text triggers a P0 delegation red line.
func DelegateRedLine(texts ...string) bool {
	for _, t := range texts {
		if delegateRedLinePattern.MatchString(t) {
			return true
		}
	}
	return false
}

// DelegateBlockedInteraction enforces hard P0 exclusions before any delegation attempt:
// web_publish confirmation cards, IxPermission/IxPlan/IxScreen, structured forms (Fields),
// secrets/private/outward/owner proposals, irreversible/visible_to_others, owner_action,
// send-as-user, and credential prompts.
func DelegateBlockedInteraction(ix proto.Interaction) bool {
	if ix.ToolName == assistantwire.ArtifactToolName {
		return true
	}
	if ix.Kind != proto.IxQuestion || len(ix.Questions) == 0 || len(ix.Fields) > 0 {
		return true
	}
	if ix.Secret || ix.Private || ix.OutwardWrite || ix.OwnerProposal || ix.Elicitation != nil {
		return true
	}
	if ix.Reversible != nil && !*ix.Reversible {
		return true
	}
	if ix.DecisionClass != "" && ix.DecisionClass != proto.DecisionDirection {
		return true
	}
	if ix.ToolName == "ask_user" {
		if len(ix.ToolInput) == 0 {
			return true
		}
		var rights struct {
			DecisionScope string `json:"decision_scope"`
			WhyOwner      string `json:"why_owner"`
			OwnerAction   string `json:"owner_action"`
			Reversible    *bool  `json:"reversible"`
		}
		if json.Unmarshal(ix.ToolInput, &rights) != nil {
			return true
		}
		if rights.OwnerAction != "" || (rights.Reversible != nil && !*rights.Reversible) {
			return true
		}
		switch rights.DecisionScope {
		case "internal":
			if rights.WhyOwner != "" {
				return true
			}
		case "", "owner":
			if rights.WhyOwner != "priority" && rights.WhyOwner != "acceptance" {
				return true
			}
		default:
			return true
		}
		if src := QuestionOwnerSource(ix); src == "secret_form" || src == "plan_money" {
			return true
		}
	}
	return DelegateHardBlock(ix)
}

func isASCIIHoldOff(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

func hasHoldOffPrefix(s, prefix string) bool {
	if !strings.HasPrefix(s, prefix) {
		return false
	}
	if len(s) == len(prefix) {
		return true
	}
	if isASCIIHoldOff(prefix) {
		next := s[len(prefix)]
		return next == ' ' || next == '\t'
	}
	return true
}

// OptionDescriptionUnsafe reports whether an option description hides a compound, risky, or P0 action.
func OptionDescriptionUnsafe(desc string, isRisky func(...string) bool) bool {
	if strings.TrimSpace(desc) == "" {
		return false
	}
	return holdOffCompoundPattern.MatchString(desc) || (isRisky != nil && isRisky(desc)) || DelegateRedLine(desc)
}

// HoldsOff reports whether label is a short, single-clause deferral ("Don't merge yet", "先不合并", "Not now").
func HoldsOff(label string, isRisky func(...string) bool) bool {
	l := strings.ToLower(strings.TrimSpace(label))
	if l == "" || utf8.RuneCountInString(l) > 16 || holdOffCompoundPattern.MatchString(l) {
		return false
	}
	trimmed := strings.TrimRight(l, ".!。！?？ ") // i18n-ignore: the end punctuation a hold-off label may carry, trimmed before matching, never shown
	for _, exact := range holdOffExactNegations {
		if trimmed == exact {
			return true
		}
	}
	for _, w := range holdOffStandalone {
		if !hasHoldOffPrefix(trimmed, w) {
			continue
		}
		return (isRisky == nil || !isRisky(trimmed)) && !DelegateRedLine(trimmed)
	}
	for _, w := range holdOffNegatedPrefixes {
		if !hasHoldOffPrefix(trimmed, w) {
			continue
		}
		rest := strings.TrimSpace(strings.TrimPrefix(trimmed, w))
		if DelegateRedLine(rest) {
			return false
		}
		if !isASCIIHoldOff(w) && (strings.ContainsAny(rest, " \t") || utf8.RuneCountInString(rest) > 4) {
			return false
		}
		return true
	}
	return false
}

// PicksRisky reports whether any picked option, its description/action, or the question/summary it affirms
// hits a risky step or P0 red line. Pure standalone hold-offs without risky descriptions or option actions pass.
func PicksRisky(ix proto.Interaction, answers map[string]string, isRisky func(...string) bool) bool {
	for _, q := range ix.Questions {
		raw := answers[q.Question]
		labels := []string{raw}
		if q.MultiSelect {
			labels = strings.Split(raw, ", ")
		}
		for _, label := range labels {
			var matched *proto.QuestionOption
			for i := range q.Options {
				if q.Options[i].Label == label {
					matched = &q.Options[i]
					break
				}
			}
			if matched != nil && matched.Action != "" {
				return true
			}
			desc := ""
			if matched != nil {
				desc = matched.Description
			}
			if HoldsOff(label, isRisky) && !OptionDescriptionUnsafe(desc, isRisky) {
				continue
			}
			texts := []string{label, desc, q.Question, q.Header, ix.Summary}
			if (isRisky != nil && isRisky(texts...)) || DelegateRedLine(texts...) {
				return true
			}
		}
	}
	return false
}

// AnswerLine formats selected answers in question order, joined by sep: the owner's answer separator, as the caller
// words it in their language (assistant-answered.answer_sep).
func AnswerLine(ix proto.Interaction, answers map[string]string, sep string, clipFn func(string, int) string) string {
	var parts []string
	for _, q := range ix.Questions {
		if a := answers[q.Question]; a != "" {
			parts = append(parts, a)
		}
	}
	joined := strings.Join(parts, sep)
	if clipFn != nil {
		return clipFn(joined, 120)
	}
	return joined
}

// DelegateQuestions maps proto interaction questions into prompt delegate questions.
func DelegateQuestions(qs []proto.Question) []prompts.DelegateQuestion {
	out := make([]prompts.DelegateQuestion, 0, len(qs))
	for _, q := range qs {
		dq := prompts.DelegateQuestion{Question: q.Question, MultiSelect: q.MultiSelect}
		for _, o := range q.Options {
			dq.Options = append(dq.Options, prompts.DelegateOption{Label: o.Label, Description: o.Description})
		}
		out = append(out, dq)
	}
	return out
}

// RecentTurnsSummary extracts the last 3 user asks (clipped) and the latest assistant text reply from items.
func RecentTurnsSummary(items []proto.Item, clipMiddle func(string, int) string) (asks []string, reply string) {
	for _, it := range items {
		if it.Kind != proto.KindText || strings.TrimSpace(it.Text) == "" {
			continue
		}
		switch it.Role {
		case "user":
			asks = append(asks, clipMiddle(strings.TrimSpace(it.Text), 400))
		case "assistant":
			reply = it.Text
		}
	}
	if len(asks) > 3 {
		asks = asks[len(asks)-3:]
	}
	return asks, clipMiddle(strings.TrimSpace(reply), 1200)
}

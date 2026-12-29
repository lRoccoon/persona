package outboundscan

import (
	"slices"
	"testing"
)

func TestOutboundPrivacyNumericPIIRefinement(t *testing.T) {
	for _, tc := range []struct {
		name string
		text string
		want bool
	}{
		// Plain engineering/platform/Snowflake/task/chat IDs must NOT trigger false positives.
		{name: "19-digit snowflake chat ID", text: "Please review MR !42 in group thread 7001234567890123456.", want: false},
		{name: "17-digit task ID", text: "Pipeline run 19000012345678901 finished green.", want: false},
		{name: "16-digit non-card platform ID", text: "Cluster job 8800123456789012 is healthy.", want: false},
		{name: "14-digit timestamp", text: "Snapshot 20261201143000 uploaded.", want: false},
		{name: "approval card wording with snowflake ID", text: "Approval card ix_123 for thread 7001234567890123456 and token usage 19000012345678901.", want: false},
		// Bare 10-digit business IDs (requirement/board/batch tickets, numeric SHAs) must not look like US phones.
		{name: "requirement ID", text: "需求 7200000001 的低成功率仍需全量会话分析。", want: false},      // i18n-ignore: test fixture
		{name: "board ID", text: "核查 7200000001 看板及缺失的 8 条会话。", want: false},             // i18n-ignore: test fixture
		{name: "batch ID", text: "早批 POST 8000000001 于 12-27 09:50:40 成功。", want: false}, // i18n-ignore: test fixture
		{name: "numeric short commit SHA", text: "再次合并最新 main（4770000001/#16279）。", want: false},
		{name: "English requirement wording around 10-digit ID", text: "Requirement 7200000002 was rebound and recalculated.", want: false},
		{name: "batch instance ID in engineering prose", text: "Natural daily instance 8000000002 succeeded at 12:52:18.", want: false},
		{name: "phone context does not carry across blank line", text: "Call me back.\n\nRequirement 7200000001 is open.", want: false},
		{name: "18-digit invalid province ID", text: "Record 779999999999999999 synced.", want: false},
		{name: "18-digit invalid Resident ID checksum", text: "Build ID 110101199001010016 succeeded.", want: false},
		{name: "18-digit invalid calendar date", text: "Build ID 11010119900230001X succeeded.", want: false},
		{name: "16-digit non-Luhn Visa prefix without context", text: "Trace 4111111111111112 completed.", want: false},
		{name: "engineering ID after blank line does not inherit prior paragraph context", text: "Bank account summary complete.\n\nCluster job 8800123456789012 is healthy.", want: false},
		{name: "engineering service account ID stays clear", text: "Service account 8800123456789012 synced cleanly.", want: false},

		// Genuine phone numbers in every supported format MUST keep triggering.
		{name: "US bare 10-digit phone is now context-gated but explicit phone wording matches", text: "Call me at 4155550142.", want: true},
		{name: "US hyphenated phone", text: "reach me at 415-555-0142", want: true},
		{name: "US space-grouped phone", text: "phone 415 555 0142", want: true},
		{name: "US dot-separated phone", text: "tel. 415.555.0142", want: true},
		{name: "US parenthesized phone", text: "My number is (415) 555-0142.", want: true},
		{name: "US parenthesized no separator", text: "(415)5550142", want: true},
		{name: "E.164 phone with country code", text: "+1 (202) 555-0142", want: true},
		{name: "Chinese mobile", text: "手机号 13812345678", want: true},
		{name: "Chinese mobile bare without label still matches number shape", text: "13812345678", want: true},
		{name: "Chinese landline with area code", text: "座机 010-88886666", want: true},
		{name: "Chinese landline parenthesized area code", text: "电话 (010) 88886666", want: true},
		{name: "Chinese phone context around bare 10 digits", text: "联系电话：4155550142", want: true}, // i18n-ignore: test fixture
		{name: "English phone context around bare 10 digits", text: "Phone: 4155550142", want: true},
		{name: "international phone with country code", text: "+44 20 7946 0958", want: true},
		{name: "international phone no separators", text: "+8613812345678", want: true},
		{name: "version decimal plus digits is not a phone", text: "按MR均值+2.3 12345678 tokens截断", want: false},
		{name: "upgrade date path is not a landline", text: ".scratch/hindsight-upgrade-20261228-0123-45678901/REPORT.md", want: false},

		// Genuine Luhn-valid payment cards MUST trigger even without keywords.
		{name: "Visa 16-digit Luhn valid", text: "Card 4111111111111111", want: true},
		{name: "Visa hyphenated Luhn valid", text: "4111-1111-1111-1111", want: true},
		{name: "Mastercard 51-55 Luhn valid", text: "5500 0000 0000 0004", want: true},
		{name: "Mastercard 2221-2720 Luhn valid", text: "2221000000000009", want: true},
		{name: "UnionPay 16-digit Luhn valid", text: "6200000000000005", want: true},
		{name: "UnionPay 19-digit Luhn valid", text: "6222020000000000000", want: true},
		{name: "UnionPay 19-digit hyphenated Luhn valid", text: "622202-020000123456-2", want: true},
		{name: "UnionPay 19-digit space-grouped Luhn valid", text: "6222 0202 0000 1234 56 2", want: true},
		{name: "Amex 15-digit Luhn valid", text: "378282246310005", want: true},
		{name: "Discover 16-digit Luhn valid", text: "6011000990139424", want: true},
		{name: "JCB 16-digit Luhn valid", text: "3528000000000007", want: true},

		// Genuine 18-digit Resident IDs MUST trigger even without keywords.
		{name: "Resident ID valid numeric check digit", text: "110101199001010015", want: true},
		{name: "Resident ID valid uppercase X", text: "11010519491231002X", want: true},
		{name: "Resident ID valid lowercase x", text: "11010519491231002x", want: true},
		{name: "Resident ID grouped with spaces", text: "110105 19491231 002X", want: true},

		// Contextual financial/identity/credential signals MUST still trigger even for non-Luhn numbers or across single newlines.
		{name: "non-Luhn with credit card context", text: "My credit card is 4111111111111112.", want: true},
		{name: "non-Luhn with bank account context", text: "Bank account number 8800123456789012.", want: true},
		{name: "non-Luhn with Chinese bank context", text: "请转到银行卡 6200000000000001", want: true},    // i18n-ignore: test fixture
		{name: "multiline Chinese savings card context", text: "储蓄卡：\n6200000000000001", want: true}, // i18n-ignore: test fixture
		{name: "multiline English bank account context", text: "Bank account:\n8800123456789012", want: true},
		{name: "corporate account variant character", text: "对公帐号 8800123456789012", want: true}, // i18n-ignore: test fixture
		{name: "Account # label", text: "Account # 8800123456789012", want: true},
		{name: "Acct. label", text: "Acct. 8800123456789012", want: true},
		{name: "compact labeled IBAN", text: "IBAN: DE89370400440532013000", want: true},
		{name: "standalone canonical IBAN", text: "DE89370400440532013000", want: true},
		{name: "grouped canonical IBAN", text: "DE89 3704 0044 0532 0130 00", want: true},
		{name: "high-confidence API secret token", text: "Token sk-proj-synthetic0123456789abcdef leaked", want: true},
		{name: "PEM private key header", text: "-----BEGIN OPENSSH PRIVATE KEY-----", want: true},
		{name: "explicit api_key assignment", text: "api_key=synthetic_secret_987654", want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := HasSignal(tc.text); got != tc.want {
				t.Fatalf("HasSignal(%q) = %v, want %v", tc.text, got, tc.want)
			}
		})
	}
}

func TestCredentialKinds(t *testing.T) {
	for _, tc := range []struct {
		name string
		text string
		want []string
	}{
		{name: "ops account pool and quota inspection", text: "Account pool quota inspection passed; pay-as-you-go billing metrics are within budget.", want: nil},
		{name: "personal health note is not a credential", text: "Annual checkup lab results and medication schedule.", want: nil},
		{name: "personal finance note is not a credential", text: "Reviewed personal mortgage rate and annual tax return.", want: nil},
		// Obvious placeholders and template variables must NOT trigger false positives.
		{name: "placeholder YOUR_API_KEY", text: "api_key=YOUR_API_KEY", want: nil},
		{name: "placeholder angle bracket", text: `{"client_secret": "<redacted>"}`, want: nil},
		{name: "placeholder env var expansion", text: `api_token: "${API_TOKEN}"`, want: nil},
		{name: "placeholder bare env var", text: `access_token=$ACCESS_TOKEN`, want: nil},
		{name: "placeholder masked stars", text: `password: "********"`, want: nil},
		{name: "placeholder changeme", text: `db_password=changeme`, want: nil},
		{name: "placeholder repeated x token", text: "Token " + "sk-" + "proj-xxxxxxxxxxxxxxxxxxxx", want: nil},
		{name: "placeholder auth header", text: `Authorization: Bearer <token>`, want: nil},
		// Case-sensitive vendor prefixes must NOT match wrong-case prose/identifiers.
		{name: "lowercase akia is not AWS key", text: "Identifier akia0123456789abcdef in logs", want: nil},
		{name: "lowercase aiza is not Google API key", text: "String aizasysynthetickey0123456789abcdef1234567 in docs", want: nil},
		{name: "uppercase GHP_ is not GitHub PAT", text: "Symbol GHP_1234567890ABCDEFGHIJ in enum", want: nil},
		// Genuine high-confidence credentials MUST trigger.
		{name: "uppercase SK-PROJ still matches case-insensitive sk branch", text: "Exported " + "SK-" + "PROJ-SYNTHETIC0123456789ABCDEF", want: []string{"api_token"}},
		{name: "PEM private key", text: "-----BEGIN " + "RSA PRIVATE KEY-----\nMIIE...", want: []string{"private_key"}},
		{name: "OpenAI-style API token", text: "Exported " + "sk-" + "proj-synthetic0123456789abcdef to shell", want: []string{"api_token"}},
		{name: "GitHub PAT", text: "Token " + "github_" + "pat_1234567890abcdefghij", want: []string{"api_token"}},
		{name: "AWS temporary key", text: "Key " + "AS" + "IA0123456789ABCDEF", want: []string{"api_token"}},
		{name: "Google API key", text: "Key " + "AI" + "zaSySyntheticKey0123456789abcdef1234567", want: []string{"api_token"}},
		{name: "GitLab PAT", text: "Token " + "glp" + "at-synthetic0123456789abc", want: []string{"api_token"}},
		{name: "npm token", text: "Token " + "np" + "m_synthetic0123456789abcdefghijklmno", want: []string{"api_token"}},
		{name: "Hugging Face token", text: "Token " + "h" + "f_synthetic0123456789abcdef", want: []string{"api_token"}},
		{name: "Stripe restricted key", text: "Key " + "rk_" + "live_synthetic0123456789abc", want: []string{"api_token"}},
		{name: "explicit password assignment", text: "password=synthetic_pass_12345", want: []string{"credential_assignment"}},
		{name: "explicit api_key assignment", text: "api_key: synthetic_key_12345", want: []string{"credential_assignment"}},
		{name: "JSON quoted client_secret", text: `{"client_secret": "synthetic_client_987654"}`, want: []string{"credential_assignment"}},
		{name: "YAML quoted refresh_token", text: `'refresh_token': 'synthetic_refresh_987654'`, want: []string{"credential_assignment"}},
		{name: "Authorization Bearer header", text: `Authorization: Bearer synthetic_bearer_token_987654`, want: []string{"credential_assignment"}},
		{name: "multiple credential kinds in deterministic order", text: "-----BEGIN " + "OPENSSH PRIVATE KEY-----\napi_key=" + "sk-" + "proj-synthetic0123456789abcdef", want: []string{"private_key", "api_token", "credential_assignment"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := CredentialKinds(tc.text)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("CredentialKinds(%q) = %v, want %v", tc.text, got, tc.want)
			}
			if HasCredential(tc.text) != (len(tc.want) > 0) {
				t.Fatalf("HasCredential(%q) = %v, want %v", tc.text, HasCredential(tc.text), len(tc.want) > 0)
			}
		})
	}
}

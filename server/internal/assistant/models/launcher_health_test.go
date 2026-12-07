package models

import (
	"testing"
	"time"
)

const agyThirdPartyQuotaWords = "Third-party quota reached. Please switch to Gemini models or upgrade your subscription to increase your limits. Resets in 5h38m11s."

// The errors seen on broken machines (placeholders for the machines; the texts as the CLIs and gateways wrote them).
func TestClassifyLauncherError(t *testing.T) {
	for text, want := range map[string]string{
		`API Error: 400 {"error":{"message":"Bare Claude model name cannot be routed"}}`: ErrKindModelRoute,
		`API Error: 400 no account match for model speech_o50`:                           ErrKindModelRoute,
		`API Error: 503 no eligible upstream account is currently available`:             ErrKindUpstream,
		`API Error: 503 no eligible upstream account for model claude-sonnet-4-5`:        ErrKindUpstream,
		`session.start: context deadline exceeded`:                                       ErrKindTimeout,
		`90 秒内没有回答`:                                                     ErrKindTimeout,
		`API Error: 401 {"error":"invalid or missing API key"}`:         ErrKindAuth,
		`Not logged in · Please run /login`:                             ErrKindAuth,
		`Authentication required`:                                       ErrKindAuth,
		`authentication required`:                                       ErrKindAuth,
		`agy: Authentication required. Please visit the URL to log in:`: ErrKindAuth,
		`auth_required`:                                                 ErrKindAuth,
		`unauthenticated`:                                               ErrKindAuth,
		"`model_provider = \"trae\"` requires Trae auth. Please run `traecli auth login --sso`":                                                                   ErrKindAuth,
		`ERROR codex_models_manager: No Trae auth token available for Trae model fetch`:                                                                           ErrKindAuth,
		`error: unknown option '--plugin-dir'`:                                                                                                                    ErrKindCLIOutdated,
		`Claude Code version 2.0.1 is no longer supported, please update`:                                                                                         ErrKindCLIOutdated,
		`Method not found: session/set_mode`:                                                                                                                      ErrKindCLIOutdated,
		`This Antigravity CLI (agy) is too old to switch to the "accept-edits" mode: it has no session/set_mode. Please update agy.`:                              ErrKindCLIOutdated,
		`Claude Code 还没完成首次引导（hasCompletedOnboarding 未置为 true）：请在这台机器的终端里运行一次 claude`:                                                                             ErrKindOnboarding,
		`claude did not become ready within 1m0s of starting: this machine's Claude Code has not completed its first-run setup (hasCompletedOnboarding is unset)`: ErrKindOnboarding,
		`zsh: command not found: work`: ErrKindOther,

		"⚠ " + agyThirdPartyQuotaWords:          ErrKindUsageLimit,
		"API Error: " + agyThirdPartyQuotaWords: ErrKindUsageLimit,
	} {
		if got := ClassifyLauncherError(text); got != want {
			t.Errorf("%q: %s, want %s", text, got, want)
		}
	}
}

// First-run setup is a person's job: an onboarding failure never starts an automatic repair, however many probes
// failed in a row; periodic and on-demand checks clear it once the setup is finished.
func TestOnboardingFailureNeverRepairs(t *testing.T) {
	r := LauncherHealth{State: HealthFailing, CheckedAt: time.Now(), Kind: ErrKindOnboarding, Fails: 1}
	if r.RepairNow() {
		t.Fatal("an onboarding failure must not repair on its first failure")
	}
	r.Fails = 5
	if r.RepairNow() {
		t.Fatal("an onboarding failure must never enter auto repair")
	}
	r.Kind = ErrKindUpstream
	if r.RepairNow() {
		t.Fatal("an upstream pool outage must not trigger local launcher repair")
	}
}

package prompts

// RenderSupervisionDigestUrgency asks the small model whether routine supervision news can wait for the next digest.
// Unlike briefing triage, an uncertain answer must be reported as wake; the caller treats every unusable response that way.
func RenderSupervisionDigestUrgency(language string) string {
	return render("assistant/supervision_digest_urgency", struct{ Language string }{Language: language})
}

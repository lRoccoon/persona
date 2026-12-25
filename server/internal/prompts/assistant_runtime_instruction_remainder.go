package prompts

import "strings"

// RenderRuntimeInstructionRemainder wraps split assistant instruction remainder text inside an
// attribute-free <persona-context> block (escaping any literal context tags) so runtimes that
// prepend context before user messages preserve leading context block structure and message-source
// provenance detection.
func RenderRuntimeInstructionRemainder(remainder string) string {
	if strings.TrimSpace(remainder) == "" {
		return ""
	}
	return render("assistant/runtime_instruction_remainder", remainder)
}

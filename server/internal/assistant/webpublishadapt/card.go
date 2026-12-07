package webpublishadapt

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

const confirmCardTTL = 30 * time.Minute

type confirmCardSpec struct {
	interaction      proto.Interaction
	questionText     string
	publishLabel     string
	publishAutoLabel string
	declineLabel     string
}

func buildConfirmCard(
	lang i18n.Lang,
	now time.Time,
	caller resolvedCaller,
	title, summary string,
	targetID assistantwire.ArtifactID,
	submit assistantwire.ArtifactDraftSubmitResult,
) confirmCardSpec {
	var raw [8]byte
	_, _ = rand.Read(raw[:])
	ixID := "art_" + hex.EncodeToString(raw[:])

	isAgent := caller.SourceKind == assistantwire.ArtifactSourceAgentSession
	header := i18n.T(lang, "artifacts.card_header")
	publishLabel := i18n.T(lang, "artifacts.card_opt_publish")
	publishDesc := i18n.T(lang, "artifacts.card_opt_publish_desc")
	declineLabel := i18n.T(lang, "artifacts.card_opt_decline")
	declineDesc := i18n.T(lang, "artifacts.card_opt_decline_desc")

	opts := []proto.QuestionOption{
		{Label: publishLabel, Description: publishDesc},
	}
	var publishAutoLabel string
	if submit.AllowAutoUpdateOptIn {
		if isAgent {
			publishAutoLabel = i18n.T(lang, "artifacts.card_opt_publish_auto_agent")
			opts = append(opts, proto.QuestionOption{
				Label:       publishAutoLabel,
				Description: i18n.T(lang, "artifacts.card_opt_publish_auto_agent_desc"),
			})
		} else {
			publishAutoLabel = i18n.T(lang, "artifacts.card_opt_publish_auto")
			opts = append(opts, proto.QuestionOption{
				Label:       publishAutoLabel,
				Description: i18n.T(lang, "artifacts.card_opt_publish_auto_desc"),
			})
		}
	}
	opts = append(opts, proto.QuestionOption{Label: declineLabel, Description: declineDesc})

	var md strings.Builder
	fmt.Fprintf(&md, "**%s**\n\n", escapeMarkdownInline(title))
	if isAgent {
		fmt.Fprintf(&md, "%s\n\n", agentOriginLine(lang, caller.SessionTitle, caller.MachineName))
	}
	if summary != "" {
		fmt.Fprintf(&md, "%s\n\n", escapeMarkdownInline(summary))
	}
	netLabel := i18n.T(lang, "artifacts.net_"+submit.NetworkLevel)
	dlLabel := i18n.T(lang, "artifacts.downloads_off")
	if submit.AllowDownloads {
		dlLabel = i18n.T(lang, "artifacts.downloads_on")
	}
	expLabel := expiryLabel(lang, submit.SuggestedExpiryDays)
	if isAgent && caller.TodoTitle != "" {
		fmt.Fprintf(&md, "- %s\n", i18n.T(lang, "artifacts.card_meta_task", i18n.Args{"task": escapeMarkdownInline(caller.TodoTitle)}))
	}
	fmt.Fprintf(&md, "- %s\n- %s\n- %s\n- %s\n",
		i18n.T(lang, "artifacts.card_meta_files", i18n.Args{"count": submit.FileCount, "size": formatByteSize(submit.TotalBytes)}),
		i18n.T(lang, "artifacts.card_meta_network", i18n.Args{"level": netLabel}),
		i18n.T(lang, "artifacts.card_meta_downloads", i18n.Args{"state": dlLabel}),
		i18n.T(lang, "artifacts.card_meta_expiry", i18n.Args{"expiry": expLabel}),
	)
	if submit.FallbackReason != "" {
		fmt.Fprintf(&md, "\n> %s\n", fallbackReasonText(lang, submit.FallbackReason))
	}
	if len(submit.Warnings) > 0 {
		md.WriteString("\n**" + i18n.T(lang, "artifacts.card_warnings_heading") + "**\n")
		for i, w := range submit.Warnings {
			if i >= 5 {
				break
			}
			switch w.Kind {
			case assistantwire.ArtifactWarningSecretSuspected:
				fmt.Fprintf(&md, "- %s (`%s`)\n", i18n.T(lang, "artifacts.card_warning_secret", i18n.Args{"file": w.File, "line": w.Line}), w.Snippet)
			default:
				fmt.Fprintf(&md, "- %s: %s\n", w.File, w.Message)
			}
		}
	}
	if submit.PreviewURL != "" {
		fmt.Fprintf(&md, "\n[%s](%s)\n", i18n.T(lang, "artifacts.card_open_preview"), submit.PreviewURL)
	}
	md.WriteString("\n" + i18n.T(lang, "artifacts.card_prompt"))

	questionText := md.String()
	toolInput, _ := json.Marshal(assistantwire.ArtifactConfirmCardPayload{
		DraftID:              submit.DraftID,
		Revision:             submit.Revision,
		ContentSHA256:        submit.ContentSHA256,
		PreviewURL:           submit.PreviewURL,
		Title:                title,
		Summary:              summary,
		TargetArtifactID:     targetID,
		NetworkLevel:         submit.NetworkLevel,
		AllowDownloads:       submit.AllowDownloads,
		SuggestedExpiryDays:  submit.SuggestedExpiryDays,
		AllowAutoUpdateOptIn: submit.AllowAutoUpdateOptIn,
		FileCount:            submit.FileCount,
		TotalBytes:           submit.TotalBytes,
		FallbackReason:       submit.FallbackReason,
		Warnings:             submit.Warnings,
		SourceKind:           caller.SourceKind,
		SourceMachineID:      wireids.MachineID(caller.CanonMachine),
		SourceMachineName:    caller.MachineName,
		SourceSessionID:      wireids.SessionID(caller.SessionID),
		SourceSessionTitle:   caller.SessionTitle,
		SourceTodoID:         caller.TodoID,
		SourceTodoTitle:      caller.TodoTitle,
	})

	ix := proto.Interaction{
		ID:           ixID,
		Kind:         proto.IxQuestion,
		MachineID:    caller.CanonMachine,
		SessionID:    caller.SessionID,
		ToolName:     assistantwire.ArtifactToolName,
		ToolInput:    toolInput,
		Summary:      i18n.T(lang, "artifacts.card_summary", i18n.Args{"title": title}),
		Format:       "markdown",
		CanCancel:    true,
		NoHandBack:   true,
		OutwardWrite: true,
		CreatedAt:    now,
		ExpiresAt:    now.Add(confirmCardTTL),
		Questions: []proto.Question{{
			Header:   header,
			Question: questionText,
			Options:  opts,
		}},
	}
	return confirmCardSpec{
		interaction:      ix,
		questionText:     questionText,
		publishLabel:     publishLabel,
		publishAutoLabel: publishAutoLabel,
		declineLabel:     declineLabel,
	}
}

func agentOriginLine(lang i18n.Lang, sessionTitle, machineName string) string {
	s := escapeMarkdownInline(sessionTitle)
	m := escapeMarkdownInline(machineName)
	switch {
	case s != "" && m != "":
		return i18n.T(lang, "artifacts.card_agent_origin", i18n.Args{"session": s, "machine": m})
	case s != "":
		return i18n.T(lang, "artifacts.card_agent_origin_no_machine", i18n.Args{"session": s})
	case m != "":
		return i18n.T(lang, "artifacts.card_agent_origin_no_title", i18n.Args{"machine": m})
	default:
		return i18n.T(lang, "artifacts.card_agent_origin_generic")
	}
}

func expiryLabel(lang i18n.Lang, days int) string {
	switch days {
	case 0:
		return i18n.T(lang, "artifacts.expiry_long_term")
	case 1:
		return i18n.T(lang, "artifacts.expiry_1d")
	case 30:
		return i18n.T(lang, "artifacts.expiry_30d")
	default:
		return i18n.T(lang, "artifacts.expiry_7d")
	}
}

func fallbackReasonText(lang i18n.Lang, reason string) string {
	switch reason {
	case "conversation_changed":
		return i18n.T(lang, "artifacts.fallback_conversation_changed")
	case "network_escalated":
		return i18n.T(lang, "artifacts.fallback_network_escalated")
	case "downloads_escalated":
		return i18n.T(lang, "artifacts.fallback_downloads_escalated")
	case "secret_warning":
		return i18n.T(lang, "artifacts.fallback_secret_warning")
	case "globally_paused":
		return i18n.T(lang, "artifacts.fallback_globally_paused")
	default:
		return i18n.T(lang, "artifacts.fallback_generic")
	}
}

func escapeMarkdownInline(s string) string {
	return strings.NewReplacer("\r", " ", "\n", " ", "[", "\\[", "]", "\\]").Replace(strings.TrimSpace(s))
}

func formatByteSize(n int64) string {
	switch {
	case n < 1<<10:
		return fmt.Sprintf("%d B", n)
	case n < 1<<20:
		return fmt.Sprintf("%.1f KB", float64(n)/(1<<10))
	default:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	}
}

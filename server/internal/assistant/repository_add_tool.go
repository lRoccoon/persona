package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func (s *Service) toolRepositoryAdd(ctx context.Context, machine, self string, raw json.RawMessage) (string, error) {
	const tool = "repository_add"
	var in repositorySaveRequest
	if err := repositoryArguments(raw, &in); err != nil {
		return "", repositoryAddNotApplied(err)
	}
	binding, err := s.repositorySaveBinding(withProviderBudget(ctx), in, "", false)
	if err != nil {
		return "", repositoryAddNotApplied(s.repositoryToolError(ctx, err))
	}
	doc, err := s.repositoryDocument(ctx)
	if err != nil {
		return "", repositoryAddNotApplied(s.repositoryToolError(ctx, err))
	}
	for _, saved := range doc.Repositories {
		if s.sameCatalogRepository(saved.Identity, binding.Identity) {
			return "", repositoryAddNotApplied(s.repositoryToolError(ctx, repositoryProblem("duplicate")))
		}
	}
	if machine == "" || self == "" {
		return "", repositoryAddNotApplied(errors.New("a calling conversation is required"))
	}
	if binding.Name == "" {
		binding.Name = repositoryPathName(binding.Path)
	}
	lang := s.lang(ctx)
	key := "assistant-repository_tools.add"
	if in.SaveMode == repositorySaveReference {
		key = "assistant-repository_tools.add_reference"
	}
	summary := i18n.T(lang, key, i18n.Args{"name": binding.Name, "url": binding.CanonicalURL})
	if binding.AgentCheckURL != "" {
		summary += "\n" + i18n.T(lang, "assistant-repository_tools.agent_check", i18n.Args{"url": binding.AgentCheckURL})
	}
	now := time.Now().UTC()
	card := proto.Interaction{ID: "ix_" + randomHex(6), MachineID: machine, SessionID: self,
		Kind: proto.IxPermission, ToolName: tool, Summary: summary, ToolInput: repositoryAddCard(binding, in.SaveMode), SessionTitle: "Persona",
		DecisionClass: proto.DecisionDirection, CreatedAt: now, ExpiresAt: now.Add(settingCardWait)}
	replacement := machine + "\x00" + self + "\x00repository\x00" + binding.Identity.Provider + "\x00" + binding.Identity.CanonicalURL
	deniedText := "The user declined the change: nothing changed."
	unansweredText := prompts.RenderSettingUnanswered()
	outcome, err := s.waitPreparedCard(ctx, card, approvalops.Operation{
		Replacement: replacement,
		Denied:      deniedText,
		Unanswered:  unansweredText,
		Durable:     buildRepositoryAddDurable(machine, self, tool, in, binding, card, replacement, deniedText, unansweredText),
		Apply: func(ctx context.Context, _ proto.Resolution) (string, error) {
			// A duplicate added while the owner read or discussed the card makes
			// this proposal stale; saving the old binding is not an approval of it.
			saved, err := s.saveRepository(ctx, "", binding)
			if errors.Is(err, repositoryProblem("duplicate")) {
				return "", approvalops.ErrStale
			}
			if err != nil {
				return "", s.repositoryToolError(ctx, err)
			}
			out, err := json.Marshal(struct {
				repositoryBindingView
				RepoID repository.RepositoryID `json:"repo_id"`
			}{saved.view(), repository.RepositoryID(saved.ID)})
			return string(out), err
		},
	})
	return outcome.Text, err
}

// repositoryAddCard shows the normalized proposal the owner is being asked to save.
func repositoryAddCard(binding RepositoryBinding, mode string) json.RawMessage {
	cloneURL := binding.CloneURL
	if repository.IsCustomProvider(binding.Provider) {
		cloneURL = cmp.Or(cloneURL, binding.CanonicalURL)
	}
	shown, _ := json.Marshal(struct {
		URL           string   `json:"url"`
		Provider      string   `json:"provider"`
		ProviderName  string   `json:"provider_name,omitempty"`
		Name          string   `json:"name"`
		Aliases       []string `json:"aliases"`
		Purpose       string   `json:"purpose"`
		CloneURL      string   `json:"clone_url,omitempty"`
		TaskWorkflow  string   `json:"task_workflow,omitempty"`
		SaveMode      string   `json:"save_mode,omitempty"`
		AgentCheckURL string   `json:"agent_check_url,omitempty"`
	}{binding.CanonicalURL, binding.Provider, binding.ProviderName, binding.Name, binding.Aliases, binding.Purpose,
		cloneURL, binding.TaskWorkflow, mode, binding.AgentCheckURL})
	return shown
}

// repositoryAddNotApplied marks only failures proven to precede card creation and Apply.
// saveRepository and other Apply errors deliberately keep their original uncertainty.
func repositoryAddNotApplied(err error) error {
	return fmt.Errorf("%w; nothing was applied (%w)", err, approvalops.ErrNotApplied)
}

func (s *Service) repositoryToolError(ctx context.Context, err error) error {
	code := "store"
	var problem repositoryProblem
	var check *repository.CheckError
	var provider *repository.ProviderError
	if errors.As(err, &problem) {
		code = string(problem)
	} else if errors.As(err, &check) {
		code = check.Code
	} else if errors.As(err, &provider) {
		code = providerCode(provider)
		return fmt.Errorf("repository_%s: %s", code, i18n.T(s.lang(ctx), "assistant-repositories."+providerMessageCode(provider, code), providerArgs(provider)))
	}
	return fmt.Errorf("repository_%s: %s", code, i18n.T(s.lang(ctx), "assistant-repositories."+code))
}

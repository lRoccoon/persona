package webpublishadapt

import (
	"cmp"
	"context"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

const maxAncestorWalkDepth = 16

type nodeOriginCtxKey struct{}

// WithNodeOrigin attaches the node-attested conversation origin hint (such as "inbox" or "lark_agent")
// to ctx so web_publish checks can fail closed before an origin record is persisted.
func WithNodeOrigin(ctx context.Context, origin string) context.Context {
	origin = strings.TrimSpace(origin)
	if origin == "" {
		return ctx
	}
	return context.WithValue(ctx, nodeOriginCtxKey{}, origin)
}

func nodeOriginFrom(ctx context.Context) string {
	v, _ := ctx.Value(nodeOriginCtxKey{}).(string)
	return strings.TrimSpace(v)
}

// TodoOriginInfo summarizes one to-do linked to an Agent session for origin checking and provenance display.
type TodoOriginInfo struct {
	id                     string
	title                  string
	open                   bool
	activeLink             bool
	updatedAt              time.Time
	inboxItem              string
	originConversation     string
	conversationID         string
	supervisorConversation string
	planConversation       string
}

// NewTodoOriginInfo builds an immutable TodoOriginInfo snapshot for web_publish origin checks.
func NewTodoOriginInfo(id, title string, open, activeLink bool, updatedAt time.Time, inboxItem, originConversation, conversationID, supervisorConversation, planConversation string) TodoOriginInfo {
	return TodoOriginInfo{
		id:                     id,
		title:                  title,
		open:                   open,
		activeLink:             activeLink,
		updatedAt:              updatedAt,
		inboxItem:              inboxItem,
		originConversation:     originConversation,
		conversationID:         conversationID,
		supervisorConversation: supervisorConversation,
		planConversation:       planConversation,
	}
}

type resolvedCaller struct {
	SourceKind   assistantwire.ArtifactSourceKind
	CanonMachine string
	MachineName  string
	SessionID    string
	SessionTitle string
	SessionCwd   string
	TodoID       wireids.TodoID
	TodoTitle    string
	Interactive  bool
}

// isAllowedOrigin reports whether an explicit non-empty session/conversation origin is owner-initiated
// (never external content). Unknown non-empty values fail closed.
func isAllowedOrigin(origin string) bool {
	switch strings.TrimSpace(origin) {
	case "", "user", "channel", "task", "spawned", "weekly_review":
		return true
	default:
		return false
	}
}

func isExternalOrigin(origin string) bool {
	return !isAllowedOrigin(origin)
}

// CanDraft reports whether caller is allowed to discover and invoke web_publish (fail closed).
func (p *Port) CanDraft(ctx context.Context, caller modapi.WebPublishCaller) bool {
	_, err := p.checkCaller(ctx, caller)
	return err == nil
}

// AgentDiscoveryAllowed reports whether web_publish should be included in an Agent session's MCP tool list.
// When session is known, it runs the full fail-closed origin gate; when empty (shared MCP discovery before
// per-call _meta), it checks manager/machine eligibility and defers per-session verification to mcp.call.
func AgentDiscoveryAllowed(ctx context.Context, port modapi.WebPublishPort, assistantID, canonMachine string, trustErr error, session string) bool {
	if (assistantID != "" && assistantID != assistantwire.AssistantID) || canonMachine == "" || trustErr != nil {
		return false
	}
	if session != "" {
		return port != nil && port.CanDraft(ctx, modapi.WebPublishCaller{
			MachineID: wireids.MachineID(canonMachine),
			SessionID: wireids.SessionID(session),
		})
	}
	return true
}

func (p *Port) lookupSession(ctx context.Context, canonMachine, rawMachine, session string) (proto.Session, bool) {
	if sess, ok := p.host.Session(ctx, canonMachine, session); ok {
		return sess, true
	}
	if rawMachine != "" && rawMachine != canonMachine {
		if sess, ok := p.host.Session(ctx, rawMachine, session); ok {
			return sess, true
		}
	}
	return proto.Session{}, false
}

func (p *Port) machineDisplayName(ctx context.Context, canonMachine string) string {
	for _, dev := range p.host.Devices(ctx) {
		if dev.ID == canonMachine || p.host.CanonicalMachine(dev.ID) == canonMachine {
			if name := strings.TrimSpace(dev.Name); name != "" {
				return name
			}
		}
	}
	return ""
}

func (p *Port) checkCaller(ctx context.Context, caller modapi.WebPublishCaller) (resolvedCaller, error) {
	if !p.isBuiltinManager() {
		return resolvedCaller{}, errors.New("web_publish: only the built-in assistant may draft published web pages")
	}
	rawMachine := strings.TrimSpace(string(caller.MachineID))
	session := strings.TrimSpace(string(caller.SessionID))
	if rawMachine == "" || session == "" {
		return resolvedCaller{}, errors.New("web_publish: requires a verified active conversation or Agent session")
	}
	if extwire.IsWebBundleReviewSession(session) {
		return resolvedCaller{}, errors.New("web_publish: restricted review sessions cannot draft published web pages")
	}
	canonMachine := strings.TrimSpace(p.host.CanonicalMachine(rawMachine))
	if canonMachine == "" {
		canonMachine = rawMachine
	}
	if err := p.host.MachineTrust(ctx, canonMachine); err != nil {
		return resolvedCaller{}, errors.New("web_publish: computer is not trusted for web publishing")
	}

	sess, ok := p.lookupSession(ctx, canonMachine, rawMachine, session)
	if !ok {
		return resolvedCaller{}, errors.New("web_publish: caller session is not recognized; cannot verify origin")
	}
	if sess.Archived || sess.IsDeleted() || sess.HiddenByDirectory() {
		return resolvedCaller{}, errors.New("web_publish: inactive or archived sessions cannot draft published web pages")
	}

	nodeOrigin := nodeOriginFrom(ctx)
	if nodeOrigin != "" && isExternalOrigin(nodeOrigin) {
		return resolvedCaller{}, errors.New("web_publish: externally driven sessions cannot publish web pages")
	}

	// Session-level external-origin checks apply to both assistant conversations and Agent sessions.
	if _, guest, gerr := p.host.GuestOf(ctx, canonMachine, session); gerr != nil || guest {
		return resolvedCaller{}, errors.New("web_publish: meeting or group guest sessions cannot publish web pages")
	}
	if sess.OpenedBy != "" || isExternalOrigin(sess.Origin) {
		return resolvedCaller{}, errors.New("web_publish: externally initiated sessions cannot publish web pages")
	}
	if linked, ierr := p.host.InboxSessionLinked(ctx, canonMachine, session, sess.Assistant); ierr != nil || linked {
		return resolvedCaller{}, errors.New("web_publish: Inbox-driven sessions cannot publish web pages")
	}
	_, recOrigin, _, recExt, recFound, oerr := p.host.ConversationOrigin(ctx, canonMachine, session)
	if oerr != nil {
		return resolvedCaller{}, errors.New("web_publish: conversation origin unavailable; refusing fail-closed")
	}
	if recFound && (recExt != "" || isExternalOrigin(recOrigin)) {
		return resolvedCaller{}, errors.New("web_publish: outward conversations (Inbox AI twin, Lark /agent, extensions) cannot publish web pages")
	}
	if rep, rerr := p.host.IsReporter(ctx, session); rerr != nil || rep {
		return resolvedCaller{}, errors.New("web_publish: external reporting conversations cannot publish web pages")
	}
	if _, _, pageRoutine, perr := p.host.PageRoutineOf(ctx, canonMachine, session); perr != nil || pageRoutine {
		return resolvedCaller{}, errors.New("web_publish: dashboard routines cannot publish web pages")
	}

	sessionCwd := cmp.Or(strings.TrimSpace(sess.WorkspaceCwd), strings.TrimSpace(sess.Cwd))
	sessionTitle := strings.TrimSpace(sess.Title)
	if sessionTitle == "" {
		sessionTitle = strings.TrimSpace(sess.DisplayTabName(false))
	}
	machineName := p.machineDisplayName(ctx, canonMachine)

	if sess.Assistant {
		if p.host.OutwardReader(ctx, canonMachine, session) {
			return resolvedCaller{}, errors.New("web_publish: outward conversations (Inbox AI twin, Lark /agent, extensions) cannot publish web pages")
		}
		routine, rerr := p.host.RoutineConversation(ctx, canonMachine, session)
		background := p.host.IsBackground(ctx, p.host.SupervisionHoldKey(ctx, session))
		// Routines and background supervisor may only prepare drafts (never auto-update, never offer auto-update opt-in).
		interactive := rerr == nil && !routine && !background && nodeOrigin != "task" && sess.Origin != "task" && recOrigin != "task"
		return resolvedCaller{
			SourceKind:   assistantwire.ArtifactSourceAssistantTool,
			CanonMachine: canonMachine,
			MachineName:  machineName,
			SessionID:    session,
			SessionTitle: sessionTitle,
			SessionCwd:   sessionCwd,
			Interactive:  interactive,
		}, nil
	}

	// Non-assistant Agent session checks.
	if _, _, external, eerr := p.host.ExternalAgentOrigin(ctx, canonMachine, session); eerr != nil || external {
		return resolvedCaller{}, errors.New("web_publish: extension- or scoped-token-initiated Agent sessions cannot publish web pages")
	}

	todos, terr := p.host.AgentTodoLinks(ctx, canonMachine, session, sessionCwd)
	if terr != nil {
		return resolvedCaller{}, errors.New("web_publish: cannot verify task origin for Agent session; refusing fail-closed")
	}
	fromRoutine := nodeOrigin == "task" || sess.Origin == "task"
	for _, td := range todos {
		routine, err := p.checkTodoOrigin(ctx, td)
		if err != nil {
			return resolvedCaller{}, err
		}
		if routine {
			fromRoutine = true
		}
	}

	ancRoutine, err := p.walkAncestors(ctx, canonMachine, sess)
	if err != nil {
		return resolvedCaller{}, err
	}
	if ancRoutine {
		fromRoutine = true
	}

	primaryTodo := pickPrimaryTodo(todos)
	return resolvedCaller{
		SourceKind:   assistantwire.ArtifactSourceAgentSession,
		CanonMachine: canonMachine,
		MachineName:  machineName,
		SessionID:    session,
		SessionTitle: sessionTitle,
		SessionCwd:   sessionCwd,
		TodoID:       wireids.TodoID(primaryTodo.id),
		TodoTitle:    strings.TrimSpace(primaryTodo.title),
		Interactive:  !fromRoutine,
	}, nil
}

func (p *Port) checkTodoOrigin(ctx context.Context, td TodoOriginInfo) (fromRoutine bool, err error) {
	if strings.TrimSpace(td.inboxItem) != "" {
		return false, errors.New("web_publish: Agent sessions working on Inbox-origin tasks cannot publish web pages")
	}
	seen := map[string]bool{}
	for _, rawConv := range []string{td.originConversation, td.conversationID, td.supervisorConversation, td.planConversation} {
		conv := strings.TrimSpace(rawConv)
		if conv == "" || seen[conv] {
			continue
		}
		seen[conv] = true
		routine, cerr := p.checkOriginConversation(ctx, conv)
		if cerr != nil {
			return false, cerr
		}
		if routine {
			fromRoutine = true
		}
	}
	return fromRoutine, nil
}

func (p *Port) checkOriginConversation(ctx context.Context, convID string) (fromRoutine bool, err error) {
	if extwire.IsWebBundleReviewSession(convID) {
		return false, errors.New("web_publish: restricted review sessions cannot publish web pages")
	}
	recMachine, recOrigin, _, recExt, recFound, oerr := p.host.ConversationOrigin(ctx, "", convID)
	if oerr != nil {
		return false, errors.New("web_publish: cannot verify originating conversation; refusing fail-closed")
	}
	if recFound && (recExt != "" || isExternalOrigin(recOrigin)) {
		return false, errors.New("web_publish: Agent sessions from outward conversations cannot publish web pages")
	}
	convMachine := strings.TrimSpace(recMachine)
	if convMachine != "" {
		if cm := strings.TrimSpace(p.host.CanonicalMachine(convMachine)); cm != "" {
			convMachine = cm
		}
	}
	if _, guest, gerr := p.host.GuestOf(ctx, convMachine, convID); gerr != nil || guest {
		return false, errors.New("web_publish: Agent sessions from guest conversations cannot publish web pages")
	}
	if linked, ierr := p.host.InboxSessionLinked(ctx, convMachine, convID, true); ierr != nil || linked {
		return false, errors.New("web_publish: Agent sessions from Inbox conversations cannot publish web pages")
	}
	if rep, rerr := p.host.IsReporter(ctx, convID); rerr != nil || rep {
		return false, errors.New("web_publish: Agent sessions from external reporting conversations cannot publish web pages")
	}
	if _, _, pageRoutine, perr := p.host.PageRoutineOf(ctx, convMachine, convID); perr != nil || pageRoutine {
		return false, errors.New("web_publish: Agent sessions from dashboard routines cannot publish web pages")
	}
	if p.host.OutwardReader(ctx, convMachine, convID) {
		return false, errors.New("web_publish: Agent sessions from outward conversations cannot publish web pages")
	}
	if sess, ok := p.host.Session(ctx, convMachine, convID); ok {
		if sess.OpenedBy != "" || isExternalOrigin(sess.Origin) {
			return false, errors.New("web_publish: Agent sessions from externally initiated conversations cannot publish web pages")
		}
		if sess.Origin == "task" {
			fromRoutine = true
		}
	}
	if recOrigin == "task" {
		fromRoutine = true
	}
	routine, rerr := p.host.RoutineConversation(ctx, convMachine, convID)
	if rerr != nil || routine || p.host.IsBackground(ctx, p.host.SupervisionHoldKey(ctx, convID)) {
		fromRoutine = true
	}
	return fromRoutine, nil
}

type ancestorNode struct {
	machine string
	session string
	depth   int
}

func (p *Port) collectDirectParents(ctx context.Context, canonMachine string, sess proto.Session) ([]ancestorNode, bool, error) {
	var out []ancestorNode
	seen := map[[2]string]bool{}
	add := func(m, s string) {
		s = strings.TrimSpace(s)
		if s == "" || s == sess.SessionID {
			return
		}
		m = strings.TrimSpace(m)
		if m == "" {
			m = canonMachine
		} else if cm := strings.TrimSpace(p.host.CanonicalMachine(m)); cm != "" {
			m = cm
		}
		key := [2]string{m, s}
		if !seen[key] {
			seen[key] = true
			out = append(out, ancestorNode{machine: m, session: s})
		}
	}

	parentMach, parentSess, _, parentFound, perr := p.host.AgentParentSession(ctx, canonMachine, sess.SessionID)
	if perr != nil {
		return nil, false, errors.New("web_publish: cannot verify parent session origin; refusing fail-closed")
	}
	if parentFound && parentSess != "" {
		add(parentMach, parentSess)
	}
	parentMachine := cmp.Or(strings.TrimSpace(sess.ParentMachineID()), canonMachine)
	add(parentMachine, sess.ParentSessionID)
	add(parentMachine, sess.RootSessionID)
	if folded := strings.TrimSpace(sess.FoldedUnder()); folded != "" {
		add(cmp.Or(strings.TrimSpace(sess.FoldedUnderMachineID()), canonMachine), folded)
	}

	isSubagent := sess.IsSubagent || sess.IsCodexSubagent() || sess.IsChild() || strings.TrimSpace(sess.SubagentOrigin()) != ""
	return out, isSubagent, nil
}

func (p *Port) walkAncestors(ctx context.Context, canonMachine string, root proto.Session) (fromRoutine bool, err error) {
	direct, isSubagent, err := p.collectDirectParents(ctx, canonMachine, root)
	if err != nil {
		return false, err
	}
	if isSubagent && len(direct) == 0 {
		return false, errors.New("web_publish: subagent session has no verifiable parent origin; refusing fail-closed")
	}
	if len(direct) == 0 {
		return false, nil
	}

	visited := map[[2]string]bool{{canonMachine, root.SessionID}: true}
	queue := make([]ancestorNode, 0, len(direct))
	for _, n := range direct {
		n.depth = 1
		queue = append(queue, n)
	}

	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		if cur.depth > maxAncestorWalkDepth {
			return false, errors.New("web_publish: session lineage too deep to verify; refusing fail-closed")
		}
		key := [2]string{cur.machine, cur.session}
		if visited[key] {
			continue
		}
		visited[key] = true

		if extwire.IsWebBundleReviewSession(cur.session) {
			return false, errors.New("web_publish: subagents of restricted review sessions cannot publish web pages")
		}
		if _, guest, gerr := p.host.GuestOf(ctx, cur.machine, cur.session); gerr != nil || guest {
			return false, errors.New("web_publish: subagents of guest sessions cannot publish web pages")
		}
		_, recOrigin, _, recExt, recFound, oerr := p.host.ConversationOrigin(ctx, cur.machine, cur.session)
		if oerr != nil {
			return false, errors.New("web_publish: cannot verify parent conversation origin; refusing fail-closed")
		}
		if recFound && (recExt != "" || isExternalOrigin(recOrigin)) {
			return false, errors.New("web_publish: subagents of outward conversations cannot publish web pages")
		}
		if recOrigin == "task" {
			fromRoutine = true
		}
		if rep, rerr := p.host.IsReporter(ctx, cur.session); rerr != nil || rep {
			return false, errors.New("web_publish: subagents of external reporting conversations cannot publish web pages")
		}
		if _, _, pageRoutine, perr := p.host.PageRoutineOf(ctx, cur.machine, cur.session); perr != nil || pageRoutine {
			return false, errors.New("web_publish: subagents of dashboard routines cannot publish web pages")
		}
		if _, _, external, eerr := p.host.ExternalAgentOrigin(ctx, cur.machine, cur.session); eerr != nil || external {
			return false, errors.New("web_publish: subagents of externally initiated Agent sessions cannot publish web pages")
		}

		ancSess, ancOK := p.host.Session(ctx, cur.machine, cur.session)
		ancAssistant := (ancOK && ancSess.Assistant) || recFound
		if linked, ierr := p.host.InboxSessionLinked(ctx, cur.machine, cur.session, ancAssistant); ierr != nil || linked {
			return false, errors.New("web_publish: subagents of Inbox-driven sessions cannot publish web pages")
		}

		if ancAssistant {
			if p.host.OutwardReader(ctx, cur.machine, cur.session) {
				return false, errors.New("web_publish: subagents of outward conversations cannot publish web pages")
			}
			routine, rerr := p.host.RoutineConversation(ctx, cur.machine, cur.session)
			if rerr != nil || routine || p.host.IsBackground(ctx, p.host.SupervisionHoldKey(ctx, cur.session)) {
				fromRoutine = true
			}
		}

		if ancOK {
			if ancSess.OpenedBy != "" || isExternalOrigin(ancSess.Origin) {
				return false, errors.New("web_publish: subagents of externally initiated sessions cannot publish web pages")
			}
			if ancSess.Origin == "task" {
				fromRoutine = true
			}
		}

		if !ancAssistant {
			ancCwd := ""
			if ancOK {
				ancCwd = cmp.Or(strings.TrimSpace(ancSess.WorkspaceCwd), strings.TrimSpace(ancSess.Cwd))
			}
			ancTodos, terr := p.host.AgentTodoLinks(ctx, cur.machine, cur.session, ancCwd)
			if terr != nil {
				return false, errors.New("web_publish: cannot verify parent task origin; refusing fail-closed")
			}
			for _, td := range ancTodos {
				routine, cerr := p.checkTodoOrigin(ctx, td)
				if cerr != nil {
					return false, cerr
				}
				if routine {
					fromRoutine = true
				}
			}

			var nextParents []ancestorNode
			if ancOK {
				var ancSub bool
				nextParents, ancSub, err = p.collectDirectParents(ctx, cur.machine, ancSess)
				if err != nil {
					return false, err
				}
				if ancSub && len(nextParents) == 0 {
					return false, errors.New("web_publish: parent subagent has no verifiable origin; refusing fail-closed")
				}
			} else {
				// Parent Agent session is no longer live; keep walking any durable custody/subagent link.
				prefMach, prefSess, _, prefFound, perr := p.host.AgentParentSession(ctx, cur.machine, cur.session)
				if perr != nil {
					return false, errors.New("web_publish: cannot verify parent session origin; refusing fail-closed")
				}
				if prefFound && prefSess != "" && prefSess != cur.session {
					pm := cmp.Or(strings.TrimSpace(prefMach), cur.machine)
					if cm := strings.TrimSpace(p.host.CanonicalMachine(pm)); cm != "" {
						pm = cm
					}
					nextParents = append(nextParents, ancestorNode{machine: pm, session: prefSess})
				}
			}
			for _, np := range nextParents {
				np.depth = cur.depth + 1
				queue = append(queue, np)
			}
		}
	}
	return fromRoutine, nil
}

func pickPrimaryTodo(todos []TodoOriginInfo) TodoOriginInfo {
	var best TodoOriginInfo
	found := false
	for _, td := range todos {
		if td.id == "" {
			continue
		}
		if !found {
			best, found = td, true
			continue
		}
		if td.open != best.open {
			if td.open {
				best = td
			}
			continue
		}
		if td.activeLink != best.activeLink {
			if td.activeLink {
				best = td
			}
			continue
		}
		if td.updatedAt.After(best.updatedAt) {
			best = td
		}
	}
	return best
}

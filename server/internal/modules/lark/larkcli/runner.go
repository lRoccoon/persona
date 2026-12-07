// Package larkcli is the small, subprocess-only adapter for the official lark-cli.
// Credentials remain owned by lark-cli; this package only starts commands and decodes
// their JSON output (docs/plans/plan-lark-cli.md).
package larkcli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/osproc"
)

const defaultTimeout = 15 * time.Second

const loginTimeout = 10 * time.Minute

var (
	// maxCommandStdout and maxCommandStderr bound buffered output from a single lark-cli run
	// so a runaway subprocess cannot exhaust hub memory.
	maxCommandStdout  = 16 << 20
	maxCommandStderr  = 1 << 20
	loginReadyTimeout = 10 * time.Second
)

// Runner executes lark-cli with a bounded context and decodes only JSON output.
// It never logs stdout or stderr. The latter is captured solely to classify a
// structured CLI error without retaining its message body in the returned error.
type Runner struct {
	cfg Config

	mu   sync.Mutex
	path string

	clock func() time.Time
	cache statusCache
}

// New creates a runner. An empty Bin means lark-cli on PATH (or in the login
// shell's PATH, matching the L1 assistant wrapper).
func New(cfg Config) *Runner {
	if cfg.Timeout <= 0 {
		cfg.Timeout = defaultTimeout
	}
	return &Runner{cfg: cfg}
}

// NewRunner is a compact constructor for callers that already have the three
// configuration values from lark.cli.
func NewRunner(bin, profile string, timeout time.Duration) *Runner {
	return New(Config{Bin: bin, Profile: profile, Timeout: timeout})
}

// Profile returns the configured lark-cli profile name. It contains no
// credentials and is used only to make user-facing commands point at the same
// profile as the runner.
func (r *Runner) Profile() string {
	if r == nil {
		return ""
	}
	return r.cfg.Profile
}

// Run executes a read-only user command and returns its JSON stdout. It is the
// generic escape hatch for adapter additions; typed methods below own the L2
// command shapes.
func (r *Runner) Run(ctx context.Context, args ...string) ([]byte, error) {
	return r.execute(ctx, args, outputJSON)
}

// RunJSON is an explicit alias for Run for callers that want to document the
// output contract at the call site.
func (r *Runner) RunJSON(ctx context.Context, args ...string) ([]byte, error) {
	return r.Run(ctx, args...)
}

// RunAs executes a read or write command with an explicit lark-cli identity.
// Reads in this adapter use user by default; Inbox replies deliberately use bot
// because the default Lark app cannot send as the user.
func (r *Runner) RunAs(ctx context.Context, identity string, args ...string) ([]byte, error) {
	if identity == "" {
		identity = "user"
	}
	return r.executeAs(ctx, args, outputJSON, identity)
}

func (r *Runner) now() time.Time {
	if r != nil && r.cfg.Now != nil {
		return r.cfg.Now()
	}
	return time.Now()
}

// CheckVersion rejects versions older than the pinned minimum.
func (r *Runner) CheckVersion(ctx context.Context) error {
	got, err := r.Version(ctx)
	if err != nil {
		return err
	}
	if compareVersion(got, MinimumVersion) < 0 {
		return &Error{Kind: KindUnsupportedVersion, Version: got, Minimum: MinimumVersion}
	}
	return nil
}

var botOpenIDPattern = lazyre.New(`^ou_[A-Za-z0-9_-]+$`)

// BotOpenID resolves the bound bot's stable identity. Search mentions use its
// app ID, but thread-history and raw message reads can use this open ID instead.
func (r *Runner) BotOpenID(ctx context.Context) (string, error) {
	out, err := r.RunAs(ctx, "bot", "api", "GET", "/open-apis/bot/v3/info")
	if err != nil {
		return "", err
	}
	var info struct {
		OpenID string `json:"open_id"`
		Bot    *struct {
			OpenID string `json:"open_id"`
		} `json:"bot"`
	}
	err = decodeData(out, &info)
	// The CLI can flatten the bot object into data. A nested bot, when present, owns the identity.
	id := info.OpenID
	if info.Bot != nil {
		id = info.Bot.OpenID
	}
	if err != nil || !botOpenIDPattern.MatchString(id) {
		return "", cliError(KindOther, errors.New("invalid bot info JSON"))
	}
	return id, nil
}

// ThreadRoot reads the root which the thread-list shortcut omits. The raw
// message read supplies its ID; mget keeps the CLI's readable card projection.
func (r *Runner) ThreadRoot(ctx context.Context, message Message) (Message, error) {
	rootID := message.RootID
	if rootID == "" {
		out, err := r.Run(ctx, "api", "GET", "/open-apis/im/v1/messages/"+url.PathEscape(message.MessageID))
		if err != nil {
			return Message{}, err
		}
		var page struct {
			Items []struct {
				MessageID string `json:"message_id"`
				ChatID    string `json:"chat_id"`
				RootID    string `json:"root_id"`
			} `json:"items"`
		}
		if err := decodeData(out, &page); err != nil {
			return Message{}, cliError(KindOther, errors.New("invalid root message JSON"))
		}
		for _, item := range page.Items {
			if item.MessageID == message.MessageID && item.ChatID == message.ChatID {
				rootID = item.RootID
				break
			}
		}
	}
	if rootID == "" || rootID == message.MessageID {
		return Message{}, nil
	}
	out, err := r.Run(ctx, "im", "+messages-mget", "--message-ids", rootID, "--no-reactions")
	if err != nil {
		return Message{}, err
	}
	var page MessagePage
	if err := decodeData(out, &page); err != nil {
		return Message{}, cliError(KindOther, errors.New("invalid root message JSON"))
	}
	for _, root := range page.Messages {
		if root.MessageID == rootID && root.ChatID == message.ChatID &&
			(root.ThreadID == "" || root.ThreadID == message.ThreadID) && !root.Deleted {
			return root, nil
		}
	}
	return Message{}, nil
}

// ConfigShow reads the selected profile's app binding. It never returns the
// app secret or any other credential material.
func (r *Runner) ConfigShow(ctx context.Context) (ConfigInfo, error) {
	out, err := r.execute(ctx, []string{"config", "show"}, outputRaw)
	if err != nil {
		return ConfigInfo{}, err
	}
	return parseConfigInfo(out), nil
}

// InitProfile creates or updates a named profile. The secret is written only
// to stdin; it is never put in argv, an error, or a log.
func (r *Runner) InitProfile(ctx context.Context, name, appID, secret, brand string) error {
	if strings.TrimSpace(name) == "" || strings.TrimSpace(appID) == "" || secret == "" {
		return errors.New("lark-cli profile initialization needs a name, app id and secret")
	}
	args := []string{"config", "init", "--name", name, "--app-id", appID, "--app-secret-stdin", "--brand", brand}
	_, err := r.executeInput(ctx, args, outputRaw, "", []byte(secret))
	r.invalidateAuth()
	return err
}

// AuthLogout signs the selected profile out. lark-cli owns the credential
// store; this method only asks it to remove the login.
func (r *Runner) AuthLogout(ctx context.Context) error {
	_, err := r.execute(ctx, []string{"auth", "logout"}, outputRaw)
	r.invalidateAuth()
	return err
}

// LoginInfo is the device-flow link printed by lark-cli auth login.
type LoginInfo struct {
	URL      string
	UserCode string
}

// LoginProcess is a blocking lark-cli auth login process. lark-cli itself
// performs the device-flow polling; Persona only exposes its link and watches
// the process until it exits.
type LoginProcess struct {
	mu     sync.Mutex
	info   LoginInfo
	err    error
	ready  chan struct{}
	done   chan struct{}
	cancel context.CancelFunc
	once   sync.Once
}

// StartLogin starts the connector's least-privilege `auth login --scope`
// request without --no-wait. The command
// has its own ten-minute lifetime so the HTTP request that began the login may
// finish while the process continues in the background.
func (r *Runner) StartLogin(ctx context.Context) (*LoginProcess, error) {
	if err := ctx.Err(); err != nil {
		return nil, cliError(KindTimeout, err)
	}
	profile, err := r.resolveProfile(ctx)
	if err != nil {
		return nil, err
	}
	bin, err := r.binary(ctx)
	if err != nil {
		return nil, err
	}
	r.invalidateAuth()
	loginCtx, cancel := context.WithTimeout(context.Background(), loginTimeout)
	p := &LoginProcess{ready: make(chan struct{}), done: make(chan struct{}), cancel: cancel}
	argv := profileArgs(profile, []string{"auth", "login", "--scope", strings.Join(ReadAsMeScopes, " ")})
	cmd := exec.CommandContext(loginCtx, bin, argv...)
	cmd.Env = cliEnv(bin)
	// lark-cli may launch a child process of its own. Killing only the shell
	// wrapper leaves that child holding stdout open, so start it in its own
	// session/process group (avoiding SIGTTOU/SIGTTIN) and terminate the group
	// on cancellation or timeout via cmd.Cancel.
	cmd.SysProcAttr = osproc.SessionGroupAttr()
	var procID atomic.Pointer[osproc.ProcIdentity]
	cmd.Cancel = func() error {
		return stopProcessGroup(cmd.Process, &procID)
	}
	cmd.WaitDelay = time.Second
	stdoutW := &loginLineWriter{p: p}
	stderrW := &loginLineWriter{p: p}
	cmd.Stdout = stdoutW
	cmd.Stderr = stderrW
	if err := cmd.Start(); err != nil {
		cancel()
		return nil, cliError(KindOther, err)
	}
	id := osproc.Identify(cmd.Process.Pid)
	procID.Store(&id)
	go func() {
		err := cmd.Wait()
		stdoutW.Flush()
		stderrW.Flush()
		if errors.Is(err, exec.ErrWaitDelay) && loginCtx.Err() == nil {
			cleanupWaitDelayGroup(cmd.Process, &procID)
			err = nil
		}
		p.mu.Lock()
		if loginCtx.Err() == context.DeadlineExceeded {
			p.err = &Error{Kind: KindTimeout}
		} else if err != nil && loginCtx.Err() == nil {
			p.err = cliError(KindOther, err)
		}
		p.mu.Unlock()
		cancel()
		r.invalidateAuth()
		close(p.done)
	}()
	// The URL is normally printed immediately. A short independent wait keeps
	// a malformed or very old CLI from making the request hang forever.
	timer := time.NewTimer(loginReadyTimeout)
	defer timer.Stop()
	select {
	case <-p.ready:
		return p, nil
	case <-p.done:
		select {
		case <-p.ready:
			return p, nil
		default:
			return p, p.startError()
		}
	case <-ctx.Done():
		p.Cancel()
		<-p.done
		return nil, cliError(KindTimeout, ctx.Err())
	case <-timer.C:
		p.Cancel()
		<-p.done
		return nil, &Error{Kind: KindTimeout}
	}
}

// Profiles reads the named lark-cli profiles without returning secrets. The
// profile list command emits JSON by default, so no output-format flag is
// needed (and older CLI releases reject one).
func (r *Runner) Profiles(ctx context.Context) ([]Profile, error) {
	out, err := r.executeNoProfile(ctx, []string{"profile", "list"}, outputRaw)
	if err != nil {
		return nil, err
	}
	var raw []profileWire
	if err := json.Unmarshal(out, &raw); err != nil {
		var envelope struct {
			Profiles []profileWire `json:"profiles"`
		}
		if err := json.Unmarshal(out, &envelope); err != nil {
			return nil, cliError(KindOther, errors.New("invalid profile list JSON"))
		}
		raw = envelope.Profiles
	}
	profiles := make([]Profile, 0, len(raw))
	for _, p := range raw {
		name := strings.TrimSpace(firstNonEmpty(p.Name, p.NameSnake))
		if name == "" {
			continue
		}
		profiles = append(profiles, Profile{
			Name:        name,
			AppID:       strings.TrimSpace(firstNonEmpty(p.AppID, p.AppIDSnake)),
			Brand:       strings.TrimSpace(p.Brand),
			User:        strings.TrimSpace(firstNonEmpty(p.User, p.UserSnake)),
			TokenStatus: strings.TrimSpace(firstNonEmpty(p.TokenStatus, p.TokenStatusSnake)),
		})
	}
	return profiles, nil
}

type profileWire struct {
	Name             string `json:"name"`
	NameSnake        string `json:"profile_name"`
	AppID            string `json:"appId"`
	AppIDSnake       string `json:"app_id"`
	Brand            string `json:"brand"`
	User             string `json:"user"`
	UserSnake        string `json:"user_name"`
	TokenStatus      string `json:"tokenStatus"`
	TokenStatusSnake string `json:"token_status"`
}

func (r *Runner) resolveProfile(ctx context.Context) (string, error) {
	if r.cfg.ResolveProfile != nil {
		return r.cfg.ResolveProfile(ctx)
	}
	return r.cfg.Profile, nil
}

func profileArgs(profile string, args []string) []string {
	argv := make([]string, 0, len(args)+2)
	if profile != "" {
		argv = append(argv, "--profile", profile)
	}
	return append(argv, args...)
}

func (p *LoginProcess) line(line string) {
	if info, ok := parseLoginInfo(line); ok {
		p.mu.Lock()
		if p.info.URL == "" {
			p.info = info
			p.once.Do(func() { close(p.ready) })
		}
		p.mu.Unlock()
	}
}

func (p *LoginProcess) startError() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.err != nil {
		return p.err
	}
	return errors.New("lark-cli did not provide a device verification link")
}

// Info returns the URL and user code after StartLogin has observed them.
func (p *LoginProcess) Info() LoginInfo {
	if p == nil {
		return LoginInfo{}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.info
}

// Poll reports whether the process exited. It never returns command output.
func (p *LoginProcess) Poll() (bool, error) {
	if p == nil {
		return true, errors.New("no lark-cli login process")
	}
	select {
	case <-p.done:
		p.mu.Lock()
		err := p.err
		p.mu.Unlock()
		return true, err
	default:
		return false, nil
	}
}

// Cancel stops the process and is safe to call more than once.
func (p *LoginProcess) Cancel() {
	if p != nil && p.cancel != nil {
		p.cancel()
	}
}

// ListChats calls the recent chat shortcut. It includes both group and direct
// chats and asks the CLI for newest activity first.
func (r *Runner) ListChats(ctx context.Context, limit int) (ChatList, error) {
	if limit <= 0 {
		limit = 30
	}
	if limit > 100 {
		limit = 100
	}
	out, err := r.execute(ctx, []string{"im", "+chat-list", "--types", "p2p,group", "--sort", "active_time", "--page-size", fmt.Sprint(limit)}, outputJSON)
	if err != nil {
		return ChatList{}, err
	}
	var page ChatList
	if err := decodeData(out, &page); err != nil {
		return ChatList{}, cliError(KindOther, errors.New("invalid chat list JSON"))
	}
	return page, nil
}

// ListChatsAtMe finds chats with a message mentioning the user and normalizes
// the message results to the same chat list shape as ListChats.
func (r *Runner) ListChatsAtMe(ctx context.Context, limit int) (ChatList, error) {
	if limit <= 0 {
		limit = 30
	}
	if limit > 100 {
		limit = 100
	}
	page, err := r.SearchMessages(ctx, "", SearchOptions{AtMe: true, Limit: limit})
	if err != nil {
		return ChatList{}, err
	}
	return ChatListFromMessages(page.Messages, limit), nil
}

// ChatListFromMessages keeps one row per conversation while preserving the
// first result's activity order.
func ChatListFromMessages(messages []Message, limit int) ChatList {
	seen := map[string]bool{}
	out := ChatList{}
	for _, message := range messages {
		if message.ChatID == "" || seen[message.ChatID] {
			continue
		}
		seen[message.ChatID] = true
		out.Chats = append(out.Chats, Chat{ChatID: message.ChatID, Name: message.ChatName, ChatType: message.ChatType, ChatMode: message.ChatMode, IsGroup: message.IsGroup})
		if len(out.Chats) == limit {
			break
		}
	}
	out.Total = len(out.Chats)
	return out
}

// ListMessages reads one chat or thread. The CLI's newest-first response is
// reversed so the connector's historical tool contract remains oldest first.
func (r *Runner) ListMessages(ctx context.Context, chatID, thread, before string, limit int) (MessagePage, error) {
	if limit <= 0 {
		limit = 40
	}
	if limit > 50 {
		limit = 50
	}
	args := []string{"im"}
	if thread != "" {
		args = append(args, "+threads-messages-list", "--thread", thread)
	} else {
		if chatID == "" {
			return MessagePage{}, errors.New("chat_id is required")
		}
		args = append(args, "+chat-messages-list", "--chat-id", chatID)
	}
	args = append(args, "--order", "desc", "--page-size", fmt.Sprint(limit), "--no-reactions")
	if before != "" {
		args = append(args, "--page-token", before)
	}
	out, err := r.execute(ctx, args, outputJSON)
	if err != nil {
		return MessagePage{}, err
	}
	var page MessagePage
	if err := decodeData(out, &page); err != nil {
		return MessagePage{}, cliError(KindOther, errors.New("invalid message list JSON"))
	}
	for i, j := 0, len(page.Messages)-1; i < j; i, j = i+1, j-1 {
		page.Messages[i], page.Messages[j] = page.Messages[j], page.Messages[i]
	}
	return page, nil
}

// GetChat reads one chat's own record (`im chats get`): its mode (group,
// topic, p2p) and name. The message lists carry neither (lark-cli 1.0.98 to
// 1.0.100); only a search result does, for the chats it found.
func (r *Runner) GetChat(ctx context.Context, chatID string) (Chat, error) {
	if chatID == "" {
		return Chat{}, errors.New("chat_id is required")
	}
	out, err := r.execute(ctx, []string{"im", "chats", "get", "--chat-id", chatID}, outputJSON)
	if err != nil {
		return Chat{}, err
	}
	var chat Chat
	if err := decodeData(out, &chat); err != nil {
		return Chat{}, cliError(KindOther, errors.New("invalid chat JSON"))
	}
	chat.ChatID = chatID
	return chat, nil
}

// GetChatAs reads one chat's metadata (`im chats get`) under an explicit
// identity ("bot" or "user") with a short bounded cache for definitive outcomes
// (success and KindBotNotInChat) so repeated outbound prepares do not hammer
// lark-cli.
func (r *Runner) GetChatAs(ctx context.Context, identity, chatID string) (Chat, error) {
	if r == nil {
		return Chat{}, &Error{Kind: KindNotInstalled}
	}
	if identity != "bot" && identity != "user" {
		return Chat{}, ErrInvalidIdentity
	}
	if !ValidChatID(chatID) {
		return Chat{}, ErrInvalidChatID
	}
	profile, err := r.resolveProfile(ctx)
	if err != nil {
		return Chat{}, err
	}
	cacheKey := profile + "\x00" + identity + "\x00" + chatID
	now := r.cacheNow()
	if chat, cachedErr, ok := r.cachedChatAs(cacheKey, now); ok {
		return chat, cachedErr
	}
	r.cache.mu.Lock()
	gen := r.cache.authGen
	r.cache.mu.Unlock()
	out, err := r.executeAs(ctx, []string{"im", "chats", "get", "--chat-id=" + chatID}, outputJSON, identity)
	if err != nil {
		if identity == "bot" && KindOf(err) == KindBotNotInChat && ctx.Err() == nil {
			r.storeChatAs(cacheKey, gen, Chat{}, err, r.cacheNow())
		}
		return Chat{}, err
	}
	var env struct {
		OK    *bool           `json:"ok"`
		Code  json.RawMessage `json:"code"`
		Error json.RawMessage `json:"error"`
	}
	if err := json.Unmarshal(out, &env); err != nil {
		return Chat{}, cliError(KindOther, errors.New("invalid chat JSON"))
	}
	code := parseErrorCode(env.Code)
	if (env.OK != nil && !*env.OK) || (code != "" && code != "0") || hasJSONError(env.Error) {
		classified := classifyFailure(commandResult{stdout: out})
		if classified == nil {
			classified = cliError(KindOther, errors.New("chat query failed"))
		}
		if identity == "bot" && KindOf(classified) == KindBotNotInChat && ctx.Err() == nil {
			r.storeChatAs(cacheKey, gen, Chat{}, classified, r.cacheNow())
		}
		return Chat{}, classified
	}
	var chat Chat
	if err := decodeData(out, &chat); err != nil {
		return Chat{}, cliError(KindOther, errors.New("invalid chat JSON"))
	}
	chat.ChatID = chatID
	if ctx.Err() == nil {
		r.storeChatAs(cacheKey, gen, chat, nil, r.cacheNow())
	}
	return chat, nil
}

const (
	chatMembersPageLimit = 10
	chatMembersTimeout   = 8 * time.Second
)

// ValidOpenID reports whether id is a strict Lark Open Platform open_id
// ("ou_" followed by 1..125 ASCII letters, digits, underscores, or hyphens,
// with no leading or trailing whitespace).
func ValidOpenID(id string) bool {
	if !strings.HasPrefix(id, "ou_") || len(id) < 4 || len(id) > 128 || strings.TrimSpace(id) != id {
		return false
	}
	for i := 3; i < len(id); i++ {
		ch := id[i]
		if !(ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || ch == '_' || ch == '-') {
			return false
		}
	}
	return true
}

// ListChatMembersAs reads the member roster (`users[]` and `bots[]`) of an
// exact `oc_...` chat under the explicit identity ("bot" or "user") using
// read-only `im +chat-members-list --member-id-type open_id --page-all`.
// Results are cached briefly per (profile, identity, chatID); identities never
// share cache entries and errors are never cached.
func (r *Runner) ListChatMembersAs(ctx context.Context, identity, chatID string) (ChatMembers, error) {
	if r == nil {
		return ChatMembers{}, &Error{Kind: KindNotInstalled}
	}
	if identity != "bot" && identity != "user" {
		return ChatMembers{}, ErrInvalidIdentity
	}
	if !strings.HasPrefix(chatID, "oc_") || len(chatID) < 4 || !ValidChatID(chatID) {
		return ChatMembers{}, ErrInvalidChatID
	}
	if err := ctx.Err(); err != nil {
		return ChatMembers{}, cliError(KindTimeout, err)
	}
	profile, err := r.resolveProfile(ctx)
	if err != nil {
		return ChatMembers{}, err
	}
	cacheKey := profile + "\x00" + identity + "\x00" + chatID
	if cached, ok := r.cachedChatMembers(cacheKey, r.cacheNow()); ok {
		return cached, nil
	}
	r.cache.mu.Lock()
	gen := r.cache.authGen
	r.cache.mu.Unlock()
	flightKey := "chat_members\x00" + cacheKey + "\x00" + strconv.FormatUint(gen, 10)
	v, err := r.shared(ctx, flightKey, func(loadCtx context.Context) (any, error) {
		if cached, ok := r.cachedChatMembers(cacheKey, r.cacheNow()); ok {
			return cached, nil
		}
		lookupCtx, cancel := context.WithTimeout(loadCtx, chatMembersTimeout)
		defer cancel()
		args := []string{
			"im", "+chat-members-list",
			"--chat-id", chatID,
			"--member-id-type", "open_id",
			"--page-all",
			"--page-limit", strconv.Itoa(chatMembersPageLimit),
			"--page-delay", "0",
		}
		out, execErr := r.executeAs(lookupCtx, args, outputJSON, identity)
		if execErr != nil {
			return ChatMembers{}, execErr
		}
		members, parseErr := parseChatMembersOutput(out, chatID)
		if parseErr != nil {
			if identity == "user" && signedOut(KindOf(parseErr)) {
				r.invalidateAuth()
			}
			return ChatMembers{}, parseErr
		}
		r.storeChatMembers(cacheKey, gen, members, r.cacheNow())
		return members, nil
	})
	if err != nil {
		return ChatMembers{}, err
	}
	return cloneChatMembers(v.(ChatMembers)), nil
}

func parseChatMembersOutput(out []byte, chatID string) (ChatMembers, error) {
	trimmed := bytes.TrimSpace(out)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return ChatMembers{}, cliError(KindOther, errors.New("invalid chat members JSON"))
	}
	var env struct {
		OK    *bool           `json:"ok"`
		Code  json.RawMessage `json:"code"`
		Error json.RawMessage `json:"error"`
	}
	if err := json.Unmarshal(trimmed, &env); err != nil {
		return ChatMembers{}, cliError(KindOther, errors.New("invalid chat members JSON"))
	}
	code := parseErrorCode(env.Code)
	if (env.OK != nil && !*env.OK) || (code != "" && code != "0") || hasJSONError(env.Error) {
		classified := classifyFailure(commandResult{stdout: trimmed})
		if classified == nil {
			classified = cliError(KindOther, errors.New("chat members query failed"))
		}
		return ChatMembers{}, classified
	}
	type rawChatMember struct {
		MemberID  string `json:"member_id"`
		OpenID    string `json:"open_id"`
		Name      string `json:"name"`
		AppID     string `json:"app_id"`
		TenantKey string `json:"tenant_key"`
	}
	var raw struct {
		ChatID      string                 `json:"chat_id"`
		Users       *[]rawChatMember       `json:"users"`
		Bots        *[]rawChatMember       `json:"bots"`
		UserTotal   int                    `json:"user_total"`
		BotTotal    int                    `json:"bot_total"`
		Truncations []ChatMemberTruncation `json:"truncations"`
		HasMore     bool                   `json:"has_more"`
	}
	if err := decodeData(trimmed, &raw); err != nil {
		return ChatMembers{}, cliError(KindOther, errors.New("invalid chat members JSON"))
	}
	if raw.Users == nil && raw.Bots == nil {
		return ChatMembers{}, cliError(KindOther, errors.New("invalid chat members JSON"))
	}
	if raw.ChatID != "" && raw.ChatID != chatID {
		return ChatMembers{}, cliError(KindOther, errors.New("chat members chat_id mismatch"))
	}
	extractOpenID := func(m rawChatMember) string {
		if ValidOpenID(m.MemberID) {
			return m.MemberID
		}
		if ValidOpenID(m.OpenID) {
			return m.OpenID
		}
		return ""
	}
	var users []ChatMember
	if raw.Users != nil {
		users = make([]ChatMember, 0, len(*raw.Users))
		for _, m := range *raw.Users {
			users = append(users, ChatMember{
				OpenID:    MemberOpenID(extractOpenID(m)),
				Name:      strings.TrimSpace(m.Name),
				TenantKey: strings.TrimSpace(m.TenantKey),
				IsBot:     false,
			})
		}
	}
	var bots []ChatMember
	if raw.Bots != nil {
		bots = make([]ChatMember, 0, len(*raw.Bots))
		for _, m := range *raw.Bots {
			bots = append(bots, ChatMember{
				OpenID: MemberOpenID(extractOpenID(m)),
				Name:   strings.TrimSpace(m.Name),
				AppID:  BotAppID(strings.TrimSpace(m.AppID)),
				IsBot:  true,
			})
		}
	}
	incomplete := raw.HasMore || len(raw.Truncations) > 0 ||
		raw.UserTotal < 0 || raw.BotTotal < 0 ||
		(raw.UserTotal > 0 && len(users) < raw.UserTotal) ||
		(raw.BotTotal > 0 && len(bots) < raw.BotTotal)
	return ChatMembers{
		ChatID:      MemberChatID(chatID),
		Users:       users,
		Bots:        bots,
		UserTotal:   raw.UserTotal,
		BotTotal:    raw.BotTotal,
		Truncations: slices.Clone(raw.Truncations),
		HasMore:     raw.HasMore,
		Incomplete:  incomplete,
	}, nil
}

// MessageChatIDAs looks up the chat_id that owns messageID via read-only
// `im +messages-mget` under the explicit identity ("bot" or "user").
// Returns ("", false, nil) when the command returned a valid response without
// messageID or explicitly reported the message as not found.
// Returns an error wrapping ErrMessageReadScopeMissing ONLY when Feishu/lark-cli
// explicitly reports a missing OAuth scope (never on generic forbidden or
// not_found errors).
func (r *Runner) MessageChatIDAs(ctx context.Context, identity, messageID string) (string, bool, error) {
	msg, found, err := r.MessageAs(ctx, identity, messageID)
	if err != nil || !found {
		return "", false, err
	}
	return msg.ChatID, true, nil
}

// MessageAs looks up one message by ID via read-only `im +messages-mget` under
// the explicit identity ("bot" or "user"). Returns (Message{}, false, nil) when
// the command returned a valid response without messageID or explicitly reported
// the message as not found.
// Returns an error wrapping ErrMessageReadScopeMissing ONLY when Feishu/lark-cli
// explicitly reports a missing OAuth scope (never on generic forbidden or
// not_found errors).
func (r *Runner) MessageAs(ctx context.Context, identity, messageID string) (Message, bool, error) {
	if r == nil {
		return Message{}, false, &Error{Kind: KindNotInstalled}
	}
	if identity != "bot" && identity != "user" {
		return Message{}, false, ErrInvalidIdentity
	}
	if !ValidMessageID(messageID) {
		return Message{}, false, ErrInvalidMessageID
	}
	res, started, stdoutTruncated, err := r.runCommand(ctx, []string{"im", "+messages-mget", "--message-ids", messageID, "--no-reactions"}, outputJSON, identity, nil, true)
	if err != nil {
		if !started {
			var cliErr *Error
			if errors.As(err, &cliErr) && cliErr.Kind != KindOther {
				return Message{}, false, err
			}
			return Message{}, false, cliError(KindOther, errors.New("could not start lark-cli"))
		}
		if KindOf(err) == KindTimeout {
			return Message{}, false, err
		}
		notFound, cerr := classifyMessageLookupFailure(res)
		if notFound {
			return Message{}, false, nil
		}
		if cerr != nil {
			if identity == "user" && signedOut(KindOf(cerr)) {
				r.invalidateAuth()
			}
			return Message{}, false, cerr
		}
		return Message{}, false, cliError(KindOther, errors.New("message query failed"))
	}
	if stdoutTruncated {
		return Message{}, false, cliError(KindOther, errors.New("message query output truncated"))
	}
	out := bytes.TrimSpace(res.stdout)
	var env struct {
		OK    *bool           `json:"ok"`
		Code  json.RawMessage `json:"code"`
		Error json.RawMessage `json:"error"`
	}
	if err := json.Unmarshal(out, &env); err != nil {
		return Message{}, false, cliError(KindOther, errors.New("invalid message JSON"))
	}
	code := parseErrorCode(env.Code)
	if (env.OK != nil && !*env.OK) || (code != "" && code != "0") || hasJSONError(env.Error) {
		notFound, cerr := classifyMessageLookupFailure(commandResult{stdout: out})
		if notFound {
			return Message{}, false, nil
		}
		if cerr != nil {
			if identity == "user" && signedOut(KindOf(cerr)) {
				r.invalidateAuth()
			}
			return Message{}, false, cerr
		}
		return Message{}, false, cliError(KindOther, errors.New("message query failed"))
	}
	var page MessagePage
	if err := decodeData(out, &page); err == nil {
		for _, m := range page.Messages {
			if m.MessageID == messageID {
				cid := strings.TrimSpace(m.ChatID)
				if ValidChatID(cid) {
					m.ChatID = cid
					return m, true, nil
				}
			}
		}
	}
	var raw struct {
		Items []Message `json:"items"`
	}
	if err := decodeData(out, &raw); err == nil {
		for _, item := range raw.Items {
			if item.MessageID == messageID {
				cid := strings.TrimSpace(item.ChatID)
				if ValidChatID(cid) {
					item.ChatID = cid
					return item, true, nil
				}
			}
		}
	}
	return Message{}, false, nil
}

// ListDirectChats lists the user's direct (p2p) chats, most recently active
// first. It needs the user identity, like every Inbox read.
func (r *Runner) ListDirectChats(ctx context.Context, limit int) (ChatList, error) {
	if limit <= 0 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}
	out, err := r.execute(ctx, []string{"im", "+chat-list", "--types", "p2p", "--sort", "active_time", "--page-size", fmt.Sprint(limit)}, outputJSON)
	if err != nil {
		return ChatList{}, err
	}
	var page ChatList
	if err := decodeData(out, &page); err != nil {
		return ChatList{}, cliError(KindOther, errors.New("invalid chat list JSON"))
	}
	return page, nil
}

// ListMessagesSince reads one chat's messages created at or after start
// (RFC 3339), newest page only, returned oldest first. Unlike message search it
// reads the chat history itself, which has no indexing delay.
func (r *Runner) ListMessagesSince(ctx context.Context, chatID, start string, limit int) (MessagePage, error) {
	if chatID == "" {
		return MessagePage{}, errors.New("chat_id is required")
	}
	if limit <= 0 {
		limit = 50
	}
	if limit > 50 {
		limit = 50
	}
	args := []string{"im", "+chat-messages-list", "--chat-id", chatID}
	if start != "" {
		args = append(args, "--start", start)
	}
	args = append(args, "--order", "desc", "--page-size", fmt.Sprint(limit), "--no-reactions")
	out, err := r.execute(ctx, args, outputJSON)
	if err != nil {
		return MessagePage{}, err
	}
	var page MessagePage
	if err := decodeData(out, &page); err != nil {
		return MessagePage{}, cliError(KindOther, errors.New("invalid message list JSON"))
	}
	for i, j := 0, len(page.Messages)-1; i < j; i, j = i+1, j-1 {
		page.Messages[i], page.Messages[j] = page.Messages[j], page.Messages[i]
	}
	return page, nil
}

// SearchMessages searches the user's messages. It deliberately disables
// reaction enrichment: reactions are an optional second permission and are not
// needed by the read-tool contract.
func (r *Runner) SearchMessages(ctx context.Context, query string, opts SearchOptions) (MessagePage, error) {
	args := []string{"im", "+messages-search"}
	if query != "" {
		args = append(args, "--query", query)
	}
	for _, pair := range [][2]string{{"--chat-id", opts.ChatID}, {"--sender", opts.Sender}, {"--chat-type", opts.ChatType}, {"--start", opts.Start}, {"--end", opts.End}} {
		if pair[1] != "" {
			args = append(args, pair[0], pair[1])
		}
	}
	if opts.AtMe {
		args = append(args, "--is-at-me")
	}
	args = append(args, "--page-size", fmt.Sprint(opts.NormalizedLimit()), "--no-reactions")
	if opts.PageToken != "" {
		args = append(args, "--page-token", opts.PageToken)
	}
	out, err := r.execute(ctx, args, outputJSON)
	if err != nil {
		return MessagePage{}, err
	}
	var page MessagePage
	if err := decodeData(out, &page); err != nil {
		return MessagePage{}, cliError(KindOther, errors.New("invalid message search JSON"))
	}
	return page, nil
}

// InspectDocument resolves a document or wiki link to the title and the
// underlying Drive metadata. It is deliberately read-only and always runs as
// the lark-cli user identity.
// OwnedDocument is one document the signed-in user owns, from `drive +search --mine`.
type OwnedDocument struct {
	URL     string
	Token   string
	Type    string
	Title   string
	Owner   string
	Updated time.Time
	Opened  time.Time
}

// OwnedDocuments lists documents the user owns, most recently edited first, one page of at most 20 (`drive +search
// --mine --sort edit_time`). next is the token for the following page, empty at the end.
func (r *Runner) OwnedDocuments(ctx context.Context, pageToken string) (docs []OwnedDocument, next string, err error) {
	// Only types whose comments lark-cli can list: folders and mind notes would only fail every read.
	args := []string{"drive", "+search", "--mine", "--sort", "edit_time", "--page-size", "20", "--doc-types", commentableDocTypes}
	if pageToken != "" {
		args = append(args, "--page-token", pageToken)
	}
	out, err := r.execute(ctx, args, outputJSON)
	if err != nil {
		return nil, "", err
	}
	var raw struct {
		HasMore   bool   `json:"has_more"`
		PageToken string `json:"page_token"`
		Results   []struct {
			Title string `json:"title_highlighted"`
			Meta  struct {
				URL      string `json:"url"`
				Token    string `json:"token"`
				DocTypes string `json:"doc_types"`
				Owner    string `json:"owner_id"`
				Updated  int64  `json:"update_time"`
				Opened   int64  `json:"last_open_time"`
			} `json:"result_meta"`
		} `json:"results"`
	}
	if err := decodeData(out, &raw); err != nil {
		return nil, "", cliError(KindOther, errors.New("invalid document search JSON"))
	}
	for _, res := range raw.Results {
		if res.Meta.URL == "" {
			continue
		}
		d := OwnedDocument{URL: res.Meta.URL, Token: res.Meta.Token, Type: strings.ToLower(res.Meta.DocTypes), Title: stripHighlight(res.Title), Owner: res.Meta.Owner}
		if res.Meta.Updated > 0 {
			d.Updated = time.Unix(res.Meta.Updated, 0).UTC()
		}
		if res.Meta.Opened > 0 {
			d.Opened = time.Unix(res.Meta.Opened, 0).UTC()
		}
		docs = append(docs, d)
	}
	if raw.HasMore {
		next = raw.PageToken
	}
	return docs, next, nil
}

// commentableDocTypes are the drive search types `drive +list-comments` accepts (lark-cli 1.0.99).
const commentableDocTypes = "doc,docx,sheet,bitable,file,slides,wiki"

// stripHighlight drops the search's <em> marks from a title.
func stripHighlight(s string) string {
	return strings.TrimSpace(strings.NewReplacer("<em>", "", "</em>", "", "<b>", "", "</b>", "").Replace(s))
}

// DocumentOwner returns the open_id of a document's owner (`drive metas batch_query`). token and docType are the
// underlying document's, as InspectDocument returns them (a wiki link is unwrapped there).
func (r *Runner) DocumentOwner(ctx context.Context, token, docType string) (string, error) {
	if strings.TrimSpace(token) == "" || strings.TrimSpace(docType) == "" {
		return "", errors.New("document token and type are required")
	}
	body, err := json.Marshal(map[string]any{"request_docs": []map[string]string{{"doc_token": token, "doc_type": docType}}})
	if err != nil {
		return "", err
	}
	out, err := r.execute(ctx, []string{"drive", "metas", "batch_query", "--user-id-type", "open_id", "--data", string(body)}, outputJSON)
	if err != nil {
		return "", err
	}
	var raw struct {
		Metas []struct {
			Token string `json:"doc_token"`
			Owner string `json:"owner_id"`
		} `json:"metas"`
		Failed []struct {
			Code int `json:"code"`
		} `json:"failed_list"`
	}
	if err := decodeData(out, &raw); err != nil {
		return "", cliError(KindOther, errors.New("invalid document metadata JSON"))
	}
	for _, meta := range raw.Metas {
		if meta.Owner != "" {
			return meta.Owner, nil
		}
	}
	if len(raw.Failed) > 0 {
		return "", &Error{Kind: KindMissingPermission}
	}
	return "", nil
}

func (r *Runner) InspectDocument(ctx context.Context, link string) (Document, error) {
	if strings.TrimSpace(link) == "" {
		return Document{}, errors.New("document URL is required")
	}
	out, err := r.execute(ctx, []string{"drive", "+inspect", "--url", link}, outputJSON)
	if err != nil {
		return Document{}, err
	}
	var raw struct {
		Document
		Canonical string `json:"canonical_url"`
		FileToken string `json:"file_token"`
		FileType  string `json:"file_type"`
		ObjToken  string `json:"obj_token"`
		ObjType   string `json:"obj_type"`
		Metas     []struct {
			URL   string `json:"url"`
			Token string `json:"doc_token"`
			Type  string `json:"doc_type"`
			Title string `json:"title"`
		} `json:"metas"`
		Failed []struct {
			Code int `json:"code"`
		} `json:"failed_list"`
	}
	if err := decodeData(out, &raw); err != nil {
		return Document{}, cliError(KindOther, errors.New("invalid document metadata JSON"))
	}
	if len(raw.Failed) > 0 && len(raw.Metas) == 0 {
		return Document{}, &Error{Kind: KindMissingPermission}
	}
	d := raw.Document
	if d.URL == "" {
		d.URL = link
	}
	if d.CanonicalURL == "" {
		d.CanonicalURL = raw.Canonical
	}
	if d.Token == "" {
		d.Token = raw.FileToken
	}
	if d.Token == "" {
		d.Token = raw.ObjToken
	}
	if d.Type == "" {
		d.Type = raw.FileType
	}
	if d.Type == "" {
		d.Type = raw.ObjType
	}
	if len(raw.Metas) > 0 {
		meta := raw.Metas[0]
		if d.URL == "" {
			d.URL = meta.URL
		}
		if d.CanonicalURL == "" {
			d.CanonicalURL = meta.URL
		}
		if d.Token == "" {
			d.Token = meta.Token
		}
		if d.Type == "" {
			d.Type = meta.Type
		}
		if d.Title == "" {
			d.Title = meta.Title
		}
	}
	return d, nil
}

// ListComments lists unresolved comments on a document. The returned page
// token is an opaque value for the next page in the same poll.
func (r *Runner) ListComments(ctx context.Context, link, pageToken string, limit int) (CommentPage, error) {
	if strings.TrimSpace(link) == "" {
		return CommentPage{}, errors.New("document URL is required")
	}
	args := []string{"drive", "+list-comments", "--url", link, "--solved-status", "false", "--page-size", fmt.Sprint(pageLimit(limit))}
	if pageToken != "" {
		args = append(args, "--page-token", pageToken)
	}
	out, err := r.execute(ctx, args, outputJSON)
	if err != nil {
		return CommentPage{}, err
	}
	var raw struct {
		Items     []Comment `json:"items"`
		Comments  []Comment `json:"comments"`
		HasMore   bool      `json:"has_more,omitempty"`
		PageToken string    `json:"page_token,omitempty"`
	}
	if err := decodeData(out, &raw); err != nil {
		return CommentPage{}, cliError(KindOther, errors.New("invalid document comments JSON"))
	}
	if len(raw.Items) == 0 {
		raw.Items = raw.Comments
	}
	return CommentPage{Comments: raw.Items, HasMore: raw.HasMore, PageToken: raw.PageToken}, nil
}

// ListReplies lists one comment's root body and replies. The first page's
// first item is the root body according to lark-cli's documented contract.
func (r *Runner) ListReplies(ctx context.Context, link, commentID, pageToken string, limit int) (ReplyPage, error) {
	if strings.TrimSpace(link) == "" || strings.TrimSpace(commentID) == "" {
		return ReplyPage{}, errors.New("document URL and comment id are required")
	}
	args := []string{"drive", "+list-replies", "--url", link, "--comment-id", commentID, "--page-size", fmt.Sprint(pageLimit(limit))}
	if pageToken != "" {
		args = append(args, "--page-token", pageToken)
	}
	out, err := r.execute(ctx, args, outputJSON)
	if err != nil {
		return ReplyPage{}, err
	}
	var raw struct {
		Items     []Reply `json:"items"`
		Replies   []Reply `json:"replies"`
		HasMore   bool    `json:"has_more,omitempty"`
		PageToken string  `json:"page_token,omitempty"`
	}
	if err := decodeData(out, &raw); err != nil {
		return ReplyPage{}, cliError(KindOther, errors.New("invalid document replies JSON"))
	}
	if len(raw.Items) == 0 {
		raw.Items = raw.Replies
	}
	return ReplyPage{Replies: raw.Items, HasMore: raw.HasMore, PageToken: raw.PageToken}, nil
}

// ListDocumentComments is a descriptive alias used by the connector.
func (r *Runner) ListDocumentComments(ctx context.Context, link, pageToken string, limit int) (CommentPage, error) {
	return r.ListComments(ctx, link, pageToken, limit)
}

func (r *Runner) ListWikiSpaces(ctx context.Context, pageToken string, limit int) (WikiSpaceList, error) {
	args := []string{"wiki", "spaces", "list", "--page-size", fmt.Sprint(wikiPageLimit(limit))}
	if pageToken != "" {
		args = append(args, "--page-token", pageToken)
	}
	out, err := r.execute(ctx, args, outputJSON)
	if err != nil {
		return WikiSpaceList{}, err
	}
	var raw struct {
		Items     []WikiSpace `json:"items"`
		Spaces    []WikiSpace `json:"spaces"`
		HasMore   bool        `json:"has_more,omitempty"`
		PageToken string      `json:"page_token,omitempty"`
	}
	if err := decodeData(out, &raw); err != nil {
		return WikiSpaceList{}, cliError(KindOther, errors.New("invalid wiki spaces JSON"))
	}
	if len(raw.Items) == 0 {
		raw.Items = raw.Spaces
	}
	return WikiSpaceList{Spaces: raw.Items, HasMore: raw.HasMore, PageToken: raw.PageToken}, nil
}

func (r *Runner) ListWikiNodes(ctx context.Context, spaceID, parentToken, pageToken string, limit int) (WikiNodeList, error) {
	if strings.TrimSpace(spaceID) == "" {
		return WikiNodeList{}, errors.New("wiki space id is required")
	}
	args := []string{"wiki", "nodes", "list", "--space-id", spaceID, "--page-size", fmt.Sprint(wikiPageLimit(limit))}
	if parentToken != "" {
		args = append(args, "--parent-node-token", parentToken)
	}
	if pageToken != "" {
		args = append(args, "--page-token", pageToken)
	}
	out, err := r.execute(ctx, args, outputJSON)
	if err != nil {
		return WikiNodeList{}, err
	}
	var raw struct {
		Items     []WikiNode `json:"items"`
		Nodes     []WikiNode `json:"nodes"`
		HasMore   bool       `json:"has_more,omitempty"`
		PageToken string     `json:"page_token,omitempty"`
	}
	if err := decodeData(out, &raw); err != nil {
		return WikiNodeList{}, cliError(KindOther, errors.New("invalid wiki nodes JSON"))
	}
	if len(raw.Items) == 0 {
		raw.Items = raw.Nodes
	}
	return WikiNodeList{Nodes: raw.Items, HasMore: raw.HasMore, PageToken: raw.PageToken}, nil
}

func pageLimit(limit int) int {
	if limit <= 0 {
		return 50
	}
	if limit > 100 {
		return 100
	}
	return limit
}

func wikiPageLimit(limit int) int {
	if limit <= 0 {
		return 50
	}
	if limit > 50 {
		return 50
	}
	return limit
}

// Search runs the lark_search kind mappings that are safe and read-only in L2.
// Message search is typed; the other supported kinds are returned as the CLI's
// normalized JSON data because their schemas belong to later connector steps.
func (r *Runner) Search(ctx context.Context, kind, query string) (json.RawMessage, error) {
	return r.SearchLimit(ctx, kind, query, 0)
}

// SearchLimit bounds the requested search page. A nonpositive limit preserves
// the CLI's default page size; message search retains its existing default.
func (r *Runner) SearchLimit(ctx context.Context, kind, query string, limit int) (json.RawMessage, error) {
	var args []string
	maximum := 0
	switch kind {
	case "", "messages":
		page, err := r.SearchMessages(ctx, query, SearchOptions{Limit: limit})
		if err != nil {
			return nil, err
		}
		return json.Marshal(page)
	case "chats":
		args = []string{"im", "+chat-search", "--query", query}
		maximum = 50
	case "docs":
		args = []string{"drive", "+search", "--query", query}
		maximum = 20
	case "people":
		args = []string{"contact", "+search-user", "--query", query}
		maximum = 30
	default:
		return nil, fmt.Errorf("unknown search kind %q", kind)
	}
	if limit > 0 {
		if limit > maximum {
			limit = maximum
		}
		args = append(args, "--page-size", fmt.Sprint(limit))
	}
	return r.rawSearch(ctx, args)
}

// marshalTextMessageContent encodes a Lark text message body as JSON so
// SendTextAs and ReplyTextAs pass --msg-type text --content '{"text":...}'
// instead of --text <value>. Real lark-cli treats a --text value starting with
// "@" as a local file path (@file) and "-" as stdin, which both crashes on
// leading plain-text @mentions and risks local file disclosure.
func marshalTextMessageContent(text string) (string, error) {
	b, err := json.Marshal(struct {
		Text string `json:"text"`
	}{Text: text})
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// SendText sends a message as the bot identity. Structured Markdown renders as
// a borderless Feishu Card JSON 2.0 payload when it fits within the card byte
// budget; ordinary chat messages and oversized payloads send as plain text. The
// idempotency key is optional and is passed through to lark-cli when supplied.
func (r *Runner) SendText(ctx context.Context, chatID, text, idempotencyKey string) (json.RawMessage, error) {
	return r.SendTextAs(ctx, "bot", chatID, text, idempotencyKey)
}

func (r *Runner) SendTextAs(ctx context.Context, identity, chatID, text, idempotencyKey string) (json.RawMessage, error) {
	if identity != "bot" && identity != "user" {
		return nil, errors.New("unsupported message sender identity")
	}
	if strings.TrimSpace(chatID) == "" {
		return nil, errors.New("chat_id is required")
	}
	if text == "" {
		return nil, errors.New("text is required")
	}
	msgType, content, err := marshalOutboundMessage(identity, text)
	if err != nil {
		return nil, err
	}
	args := []string{"im", "+messages-send", "--chat-id", chatID, "--msg-type", msgType, "--content", content}
	if idempotencyKey != "" {
		args = append(args, "--idempotency-key", idempotencyKey)
	}
	return r.RunAs(ctx, identity, args...)
}

// ReplyText replies to a known message as the bot identity. Structured Markdown
// renders as a borderless Feishu Card JSON 2.0 payload when it fits within the
// card byte budget; ordinary replies and oversized payloads send as plain text.
// The caller may ask for a topic reply; normal Inbox replies keep the source
// message's topic.
func (r *Runner) ReplyText(ctx context.Context, messageID, text, idempotencyKey string, inThread bool) (json.RawMessage, error) {
	return r.ReplyTextAs(ctx, "bot", messageID, text, idempotencyKey, inThread)
}

func (r *Runner) ReplyTextAs(ctx context.Context, identity, messageID, text, idempotencyKey string, inThread bool) (json.RawMessage, error) {
	if identity != "bot" && identity != "user" {
		return nil, errors.New("unsupported message sender identity")
	}
	if strings.TrimSpace(messageID) == "" {
		return nil, errors.New("message_id is required")
	}
	if text == "" {
		return nil, errors.New("text is required")
	}
	msgType, content, err := marshalOutboundMessage(identity, text)
	if err != nil {
		return nil, err
	}
	args := []string{"im", "+messages-reply", "--message-id", messageID, "--msg-type", msgType, "--content", content}
	if idempotencyKey != "" {
		args = append(args, "--idempotency-key", idempotencyKey)
	}
	if inThread {
		args = append(args, "--reply-in-thread")
	}
	return r.RunAs(ctx, identity, args...)
}

const (
	maxMessageIDLen = 200
	maxChatIDLen    = 200
)

// Safe, secret-free errors returned by DeleteMessageAs, GetChatAs, and MessageChatIDAs.
var (
	ErrInvalidMessageID        = errors.New("invalid lark message id")
	ErrInvalidChatID           = errors.New("invalid lark chat id")
	ErrInvalidIdentity         = errors.New("unsupported message sender identity")
	ErrMessageReadScopeMissing = errors.New("missing lark message read scope")
	ErrDeleteNotRecallable     = errors.New("message cannot be recalled")
	ErrDeleteRefused           = errors.New("lark-cli refused to recall message")
	ErrDeleteStartFailed       = errors.New("could not start lark-cli")
	ErrDeleteOutcomeUnknown    = errors.New("could not confirm whether the message was recalled")
)

// ValidChatID reports whether id is a safe, non-empty Lark chat id matching
// [A-Za-z0-9][A-Za-z0-9_-]* within maxChatIDLen bytes, rejecting flag,
// whitespace, path, or control-character injection.
func ValidChatID(id string) bool {
	if id == "" || len(id) > maxChatIDLen {
		return false
	}
	first := id[0]
	if !(first >= 'a' && first <= 'z' || first >= 'A' && first <= 'Z' || first >= '0' && first <= '9') {
		return false
	}
	for i := 1; i < len(id); i++ {
		ch := id[i]
		if !(ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || ch == '_' || ch == '-') {
			return false
		}
	}
	return true
}

// ValidMessageID reports whether id is a safe, non-empty Lark message id
// suitable for passing to lark-cli without flag, path, or control-character
// injection.
func ValidMessageID(id string) bool {
	if id == "" || len(id) > maxMessageIDLen || id[0] == '-' {
		return false
	}
	for i := 0; i < len(id); i++ {
		ch := id[i]
		if !(ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || ch == '_' || ch == '-') {
			return false
		}
	}
	return true
}

// SentMessageID extracts a validated message_id from lark-cli's JSON response
// for +messages-send or +messages-reply (either top-level or nested under data
// or data.message). Returns "" when absent, invalid, or an error envelope.
func SentMessageID(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var env struct {
		OK    *bool           `json:"ok"`
		Code  json.RawMessage `json:"code"`
		Error json.RawMessage `json:"error"`
	}
	if json.Unmarshal(raw, &env) != nil {
		return ""
	}
	if env.OK != nil && !*env.OK {
		return ""
	}
	if c := parseErrorCode(env.Code); c != "" && c != "0" {
		return ""
	}
	if hasJSONError(env.Error) {
		return ""
	}
	var res struct {
		MessageID string          `json:"message_id"`
		Message   json.RawMessage `json:"message"`
	}
	if err := decodeData(raw, &res); err != nil {
		return ""
	}
	id := strings.TrimSpace(res.MessageID)
	if id == "" {
		trimmedMsg := bytes.TrimSpace(res.Message)
		if len(trimmedMsg) > 0 && trimmedMsg[0] == '{' {
			var nested struct {
				MessageID string `json:"message_id"`
			}
			if json.Unmarshal(trimmedMsg, &nested) == nil {
				id = strings.TrimSpace(nested.MessageID)
			}
		}
	}
	if !ValidMessageID(id) {
		return ""
	}
	return id
}

// DeleteMessageAs recalls a sent message through `lark-cli im messages delete`
// using the explicit identity ("bot" or "user").
// Callers must only invoke this after explicit user confirmation.
func (r *Runner) DeleteMessageAs(ctx context.Context, identity, messageID string) error {
	if r == nil {
		return &Error{Kind: KindNotInstalled}
	}
	if identity != "bot" && identity != "user" {
		return ErrInvalidIdentity
	}
	if !ValidMessageID(messageID) {
		return ErrInvalidMessageID
	}
	args := []string{"im", "messages", "delete", "--message-id=" + messageID, "--yes"}
	res, started, stdoutTruncated, err := r.runCommand(ctx, args, outputJSON, identity, nil, true)
	if err != nil {
		if !started {
			var cliErr *Error
			if errors.As(err, &cliErr) && cliErr.Kind != KindOther {
				return err
			}
			return ErrDeleteStartFailed
		}
		if KindOf(err) == KindTimeout {
			return err
		}
		alreadyGone, cerr := classifyDeleteFailure(res)
		if alreadyGone {
			return nil
		}
		if cerr != nil {
			if signedOut(KindOf(cerr)) {
				r.invalidateAuth()
			}
			return cerr
		}
		return ErrDeleteOutcomeUnknown
	}
	if stdoutTruncated {
		return ErrDeleteOutcomeUnknown
	}
	trimmed := bytes.TrimSpace(res.stdout)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return ErrDeleteOutcomeUnknown
	}
	var env struct {
		OK     *bool           `json:"ok"`
		Code   json.RawMessage `json:"code"`
		Error  json.RawMessage `json:"error"`
		DryRun bool            `json:"dry_run"`
	}
	if json.Unmarshal(trimmed, &env) != nil {
		return ErrDeleteOutcomeUnknown
	}
	code := parseErrorCode(env.Code)
	failed := (env.OK != nil && !*env.OK) || hasJSONError(env.Error) || (code != "" && code != "0")
	if !failed {
		emptyObj := false
		if env.OK == nil && code == "" {
			var obj map[string]json.RawMessage
			emptyObj = json.Unmarshal(trimmed, &obj) == nil && len(obj) == 0
		}
		if !env.DryRun && ((env.OK != nil && *env.OK) || code == "0" || emptyObj) {
			return nil
		}
		return ErrDeleteOutcomeUnknown
	}
	alreadyGone, cerr := classifyDeleteFailure(commandResult{stdout: trimmed, stderr: res.stderr})
	if alreadyGone {
		return nil
	}
	if cerr != nil {
		if signedOut(KindOf(cerr)) {
			r.invalidateAuth()
		}
		return cerr
	}
	return ErrDeleteOutcomeUnknown
}

func (r *Runner) rawSearch(ctx context.Context, args []string) (json.RawMessage, error) {
	out, err := r.execute(ctx, args, outputJSON)
	if err != nil {
		return nil, err
	}
	data, err := unwrapData(out)
	if err != nil {
		return nil, cliError(KindOther, errors.New("invalid search JSON"))
	}
	return data, nil
}

type outputMode uint8

const (
	outputVersion outputMode = iota
	outputAuth
	outputJSON
	outputRaw
)

type commandResult struct {
	stdout []byte
	stderr []byte
}

func (r *Runner) execute(ctx context.Context, args []string, mode outputMode) ([]byte, error) {
	identity := ""
	if mode == outputJSON {
		identity = "user"
	}
	return r.executeAs(ctx, args, mode, identity)
}

func (r *Runner) executeAs(ctx context.Context, args []string, mode outputMode, identity string) ([]byte, error) {
	return r.executeInputProfile(ctx, args, mode, identity, nil, true)
}

func (r *Runner) executeNoProfile(ctx context.Context, args []string, mode outputMode) ([]byte, error) {
	return r.executeInputProfile(ctx, args, mode, "", nil, false)
}

func (r *Runner) executeInput(ctx context.Context, args []string, mode outputMode, identity string, input []byte) ([]byte, error) {
	return r.executeInputProfile(ctx, args, mode, identity, input, true)
}

const (
	loginLineLimit = 64 << 10
	loginScanLimit = 1 << 20
)

// loginLineWriter scans stdout/stderr lines for the device-flow login URL with bounded memory
// while always draining excess bytes so the child process never blocks on a full pipe.
type loginLineWriter struct {
	mu      sync.Mutex
	p       *LoginProcess
	buf     []byte
	scanned int
	skip    bool
}

func (w *loginLineWriter) Write(b []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := len(b)
	if w.scanned >= loginScanLimit {
		return n, nil
	}
	rem := loginScanLimit - w.scanned
	truncated := len(b) > rem
	if truncated {
		b = b[:rem]
	}
	w.scanned += len(b)
	for len(b) > 0 {
		nl := bytes.IndexByte(b, '\n')
		var chunk []byte
		if nl >= 0 {
			chunk = b[:nl]
			b = b[nl+1:]
		} else {
			chunk = b
			b = nil
		}
		if !w.skip {
			if len(w.buf)+len(chunk) > loginLineLimit {
				w.buf = nil
				w.skip = true
			} else {
				w.buf = append(w.buf, chunk...)
			}
		}
		if nl >= 0 {
			if !w.skip && len(w.buf) > 0 {
				w.p.line(strings.TrimRight(string(w.buf), "\r"))
			}
			w.buf = w.buf[:0]
			w.skip = false
		}
	}
	if truncated || w.scanned >= loginScanLimit {
		// Discard any unterminated partial line at the scan cap so Flush cannot parse
		// a half-written URL or user_code, and release the line buffer.
		w.buf = nil
		w.skip = true
	}
	return n, nil
}

func (w *loginLineWriter) Flush() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.skip && len(w.buf) > 0 {
		w.p.line(strings.TrimRight(string(w.buf), "\r"))
	}
	w.buf = nil
	w.skip = false
}

type cappedBuffer struct {
	mu        sync.Mutex
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.limit <= 0 {
		if len(p) > 0 {
			b.truncated = true
		}
		return len(p), nil
	}
	room := b.limit - b.buf.Len()
	if room > 0 {
		if len(p) <= room {
			_, _ = b.buf.Write(p)
			return len(p), nil
		}
		_, _ = b.buf.Write(p[:room])
	}
	if len(p) > room {
		b.truncated = true
	}
	return len(p), nil
}

func (b *cappedBuffer) bytes() ([]byte, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]byte(nil), b.buf.Bytes()...), b.truncated
}

func (r *Runner) executeInputProfile(ctx context.Context, args []string, mode outputMode, identity string, input []byte, includeProfile bool) ([]byte, error) {
	result, started, stdoutTruncated, err := r.runCommand(ctx, args, mode, identity, input, includeProfile)
	if err != nil {
		if !started || KindOf(err) == KindTimeout {
			return nil, err
		}
		if classified := classifyFailure(result); classified != nil {
			if mode != outputAuth && signedOut(classified.Kind) {
				r.invalidateAuth()
			}
			return nil, classified
		}
		return nil, cliError(KindOther, err)
	}
	if stdoutTruncated {
		return nil, cliError(KindOther, errors.New("lark-cli output exceeded limit"))
	}
	return result.stdout, nil
}

func (r *Runner) runCommand(ctx context.Context, args []string, mode outputMode, identity string, input []byte, includeProfile bool) (commandResult, bool, bool, error) {
	if err := ctx.Err(); err != nil {
		return commandResult{}, false, false, cliError(KindTimeout, err)
	}
	profile, err := r.resolveProfile(ctx)
	if err != nil {
		return commandResult{}, false, false, err
	}
	bin, err := r.binary(ctx)
	if err != nil {
		return commandResult{}, false, false, err
	}
	argv := args
	if includeProfile {
		argv = profileArgs(profile, args)
	}
	switch mode {
	case outputAuth:
		argv = append(argv, "--json")
	case outputJSON:
		if identity == "" {
			identity = "user"
		}
		argv = append(argv, "--as", identity, "--format", "json")
	}

	timeout := r.cfg.Timeout
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(cctx, bin, argv...)
	cmd.Env = cliEnv(bin)
	cmd.SysProcAttr = osproc.SessionGroupAttr()
	var procID atomic.Pointer[osproc.ProcIdentity]
	cmd.Cancel = func() error {
		return stopProcessGroup(cmd.Process, &procID)
	}
	cmd.WaitDelay = time.Second
	stdout := &cappedBuffer{limit: maxCommandStdout}
	stderr := &cappedBuffer{limit: maxCommandStderr}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	if input != nil {
		cmd.Stdin = bytes.NewReader(input)
	}
	if err = cmd.Start(); err != nil {
		if cctx.Err() != nil {
			return commandResult{}, false, false, cliError(KindTimeout, cctx.Err())
		}
		return commandResult{}, false, false, cliError(KindOther, err)
	}
	id := osproc.Identify(cmd.Process.Pid)
	procID.Store(&id)
	err = cmd.Wait()
	if errors.Is(err, exec.ErrWaitDelay) && cctx.Err() == nil {
		cleanupWaitDelayGroup(cmd.Process, &procID)
		err = nil
	}
	stdoutBytes, stdoutTruncated := stdout.bytes()
	stderrBytes, _ := stderr.bytes()
	result := commandResult{stdout: stdoutBytes, stderr: stderrBytes}
	if cctx.Err() != nil {
		return result, true, stdoutTruncated, cliError(KindTimeout, cctx.Err())
	}
	return result, true, stdoutTruncated, err
}

func parseConfigInfo(raw []byte) ConfigInfo {
	var value any
	if json.Unmarshal(raw, &value) == nil {
		var out ConfigInfo
		findConfigFields(value, &out)
		if out.AppID != "" {
			return out
		}
	}
	return ConfigInfo{AppID: firstRegex(raw, configAppIDPattern), Brand: firstRegex(raw, configBrandPattern)}
}

func findConfigFields(value any, out *ConfigInfo) {
	switch v := value.(type) {
	case map[string]any:
		for key, value := range v {
			switch strings.ToLower(strings.ReplaceAll(key, "_", "")) {
			case "appid":
				if s, ok := value.(string); ok && out.AppID == "" {
					out.AppID = strings.TrimSpace(s)
				}
			case "brand":
				if s, ok := value.(string); ok && out.Brand == "" {
					out.Brand = strings.TrimSpace(s)
				}
			}
			findConfigFields(value, out)
		}
	case []any:
		for _, item := range v {
			findConfigFields(item, out)
		}
	}
}

var (
	configAppIDPattern = lazyre.New(`(?i)["']?app[_-]?id["']?\s*[:=]\s*["']?([A-Za-z0-9_.-]+)`)
	configBrandPattern = lazyre.New(`(?i)["']?brand["']?\s*[:=]\s*["']?([A-Za-z0-9_-]+)`)
	loginURLPattern    = lazyre.New(`https://[^\s"'<>]+`)
)

func firstRegex(raw []byte, re *lazyre.Regexp) string {
	match := re.FindSubmatch(raw)
	if len(match) == 2 {
		return strings.TrimRight(string(match[1]), ".,;)")
	}
	return ""
}

func hasControlChar(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

func parseLoginInfo(line string) (LoginInfo, bool) {
	for _, candidate := range loginURLPattern.FindAllString(line, -1) {
		candidate = strings.TrimRight(candidate, ".,;)")
		if hasControlChar(candidate) {
			continue
		}
		u, err := url.Parse(candidate)
		if err != nil || u.Scheme != "https" || u.Hostname() == "" || strings.Contains(u.Host, "\\") || u.User != nil {
			continue
		}
		code := u.Query().Get("user_code")
		if code == "" {
			continue
		}
		return LoginInfo{URL: candidate, UserCode: code}, true
	}
	return LoginInfo{}, false
}

func (r *Runner) binary(ctx context.Context) (string, error) {
	r.mu.Lock()
	if r.path != "" {
		path := r.path
		r.mu.Unlock()
		return path, nil
	}
	r.mu.Unlock()
	bin := r.cfg.Bin
	if bin == "" {
		bin = "lark-cli"
	}
	if hasControlChar(bin) {
		return "", cliError(KindNotInstalled, errors.New("invalid lark-cli binary path"))
	}
	if filepath.IsAbs(bin) {
		fi, err := os.Stat(bin)
		switch {
		case err == nil && !fi.IsDir():
			r.mu.Lock()
			r.path = bin
			r.mu.Unlock()
			return bin, nil
		case err == nil || !errors.Is(err, fs.ErrNotExist):
			return "", cliError(KindNotInstalled, err)
		}
		// The configured path is not on this machine (a manager.json restored from another computer, #21482):
		// find the command by its name, as when bin is unset.
		bin = filepath.Base(bin)
	}
	path, err := exec.LookPath(bin)
	if err != nil {
		// npm global installs are often visible only in an interactive login shell.
		lookupCtx, cancel := context.WithTimeout(ctx, minDuration(r.cfg.Timeout, 5*time.Second))
		defer cancel()
		cmd := exec.CommandContext(lookupCtx, loginShell(), "-lc", "command -v -- "+shellQuote(bin))
		cmd.SysProcAttr = osproc.SessionGroupAttr()
		var procID atomic.Pointer[osproc.ProcIdentity]
		cmd.Cancel = func() error {
			return stopProcessGroup(cmd.Process, &procID)
		}
		cmd.WaitDelay = time.Second
		outBuf := &cappedBuffer{limit: 64 << 10}
		cmd.Stdout = outBuf
		if startErr := cmd.Start(); startErr == nil {
			id := osproc.Identify(cmd.Process.Pid)
			procID.Store(&id)
			waitErr := cmd.Wait()
			if errors.Is(waitErr, exec.ErrWaitDelay) && lookupCtx.Err() == nil {
				cleanupWaitDelayGroup(cmd.Process, &procID)
				waitErr = nil
			}
			if waitErr == nil {
				outBytes, truncated := outBuf.bytes()
				if !truncated {
					lines := strings.Split(strings.TrimSpace(string(outBytes)), "\n")
					if len(lines) > 0 {
						cand := strings.TrimSpace(lines[len(lines)-1])
						if cand != "" && !hasControlChar(cand) && filepath.IsAbs(cand) {
							if fi, statErr := os.Stat(cand); statErr == nil && !fi.IsDir() {
								path = cand
							}
						}
					}
				}
			}
		}
	}
	if path == "" {
		return "", cliError(KindNotInstalled, err)
	}
	r.mu.Lock()
	r.path = path
	r.mu.Unlock()
	return path, nil
}

func cliEnv(bin string) []string {
	env := make([]string, 0, len(os.Environ())+1)
	for _, kv := range os.Environ() {
		if len(kv) >= 5 && strings.EqualFold(kv[:5], "PATH=") {
			continue
		}
		env = append(env, kv)
	}
	pathVal := filepath.Dir(bin)
	if cur := os.Getenv("PATH"); cur != "" {
		pathVal += string(os.PathListSeparator) + cur
	}
	return append(env, "PATH="+pathVal)
}

func loginShell() string {
	if shell := os.Getenv("SHELL"); shell != "" {
		return shell
	}
	return "/bin/sh"
}

// shellQuote quotes s safely across POSIX shells (sh/bash/zsh), fish, and csh/tcsh.
func shellQuote(s string) string {
	return "'" + strings.NewReplacer(`'`, `'\''`, `\`, `'\\'`, `!`, `'\!'`).Replace(s) + "'"
}

func minDuration(a, b time.Duration) time.Duration {
	if a <= 0 || a > b {
		return b
	}
	return a
}

var versionPattern = lazyre.New(`(?i)(?:lark-cli\s+version\s+|version\s+)([0-9]+\.[0-9]+\.[0-9]+(?:-[0-9A-Za-z.-]+)?)`)

func parseVersion(s string) string {
	match := versionPattern.FindStringSubmatch(s)
	if len(match) == 2 {
		return match[1]
	}
	return ""
}

func compareVersion(a, b string) int {
	parse := func(s string) [3]int {
		var v [3]int
		base := strings.SplitN(s, "-", 2)[0]
		parts := strings.Split(base, ".")
		for i := 0; i < len(parts) && i < len(v); i++ {
			_, _ = fmt.Sscan(parts[i], &v[i])
		}
		return v
	}
	va, vb := parse(a), parse(b)
	for i := range va {
		if va[i] < vb[i] {
			return -1
		}
		if va[i] > vb[i] {
			return 1
		}
	}
	return 0
}

func decodeData(raw []byte, out any) error {
	data, err := unwrapData(raw)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, out)
}

func unwrapData(raw []byte) (json.RawMessage, error) {
	var env map[string]json.RawMessage
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, err
	}
	if data, ok := env["data"]; ok && len(data) > 0 && string(data) != "null" {
		return data, nil
	}
	return raw, nil
}

func classifyFailure(result commandResult) *Error {
	const stalePageTokenCode = "1020"
	var stalePageTokenText bool
	for _, raw := range [][]byte{result.stdout, result.stderr} {
		if len(raw) == 0 {
			continue
		}
		var env struct {
			Code  json.RawMessage `json:"code"`
			Msg   string          `json:"msg"`
			Error struct {
				Code           json.RawMessage `json:"code"`
				Type           string          `json:"type"`
				Subtype        string          `json:"subtype"`
				Message        string          `json:"message"`
				MissingScopes  []string        `json:"missing_scopes"`
				MissingScopes2 []string        `json:"missingScopes"`
			} `json:"error"`
		}
		if json.Unmarshal(raw, &env) != nil {
			stalePageTokenText = stalePageTokenText || stalePageTokenMessage(strings.ToLower(string(raw)))
			continue
		}
		words := strings.ToLower(env.Msg + " " + env.Error.Message + " " + env.Error.Subtype)
		if parseErrorCode(env.Code) == stalePageTokenCode || parseErrorCode(env.Error.Code) == stalePageTokenCode {
			return &Error{Kind: KindStalePageToken}
		}
		if strings.Trim(string(env.Code), `"`) == "230002" || strings.Trim(string(env.Error.Code), `"`) == "230002" ||
			strings.Contains(words, "bot not in the chat") || strings.Contains(words, "bot is not in the group") ||
			strings.Contains(words, "bot_not_in_chat") {
			return &Error{Kind: KindBotNotInChat}
		}
		sub := strings.ToLower(env.Error.Subtype)
		typ := strings.ToLower(env.Error.Type)
		switch {
		case sub == "missing_scope" || sub == "permission_denied" || sub == "forbidden" || sub == "not_found" || sub == "resource_not_found" || sub == "document_not_found" || typ == "permission":
			scopes := append(env.Error.MissingScopes, env.Error.MissingScopes2...)
			if len(scopes) == 0 {
				scopes = scopesFromMessage(env.Error.Message)
			}
			return &Error{Kind: KindMissingPermission, MissingScopes: scopes}
		case sub == "rate_limited" || sub == "too_many_requests" || typ == "rate_limit":
			return &Error{Kind: KindRateLimited}
		case sub == "token_expired" || sub == "not_logged_in" || sub == "unauthorized" || typ == "authentication":
			if sub == "token_expired" || sub == "expired" {
				return cliError(KindExpired, nil)
			}
			return cliError(KindNotLoggedIn, nil)
		case stalePageTokenMessage(words):
			return &Error{Kind: KindStalePageToken}
		case sub == "expired":
			return cliError(KindExpired, nil)
		}
	}
	text := strings.ToLower(string(result.stdout) + "\n" + string(result.stderr))
	switch {
	case stalePageTokenText:
		return &Error{Kind: KindStalePageToken}
	case strings.Contains(text, "missing scope") || strings.Contains(text, "missing_scope"):
		return &Error{Kind: KindMissingPermission, MissingScopes: scopesFromMessage(text)}
	case strings.Contains(text, "rate limit") || strings.Contains(text, "too many requests"):
		return &Error{Kind: KindRateLimited}
	case containsAny(text, "token_expired", "token expired", "token has expired", "token is expired",
		"login expired", "login has expired", "login is expired"):
		return &Error{Kind: KindExpired}
	case strings.Contains(text, "not found") || strings.Contains(text, "does not exist"):
		return &Error{Kind: KindMissingPermission}
	case strings.Contains(text, "not logged in") || strings.Contains(text, "not signed in"):
		return &Error{Kind: KindNotLoggedIn}
	}
	return nil
}

func stalePageTokenMessage(text string) bool {
	return containsAny(text, "page_token", "page token", "page-token", "pagetoken") &&
		containsAny(text, "invalid", "expired")
}

func scopesFromMessage(message string) []string {
	lower := strings.ToLower(message)
	const marker = "missing required scope(s):"
	index := strings.Index(lower, marker)
	if index < 0 {
		return nil
	}
	value := message[index+len(marker):]
	if end := strings.IndexAny(value, "\r\n"); end >= 0 {
		value = value[:end]
	}
	if end := strings.IndexAny(value, "\"}"); end >= 0 {
		value = value[:end]
	}
	value = strings.TrimSpace(value)
	if value == "" {
		return nil
	}
	parts := strings.FieldsFunc(value, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' })
	return uniqueStrings(parts)
}

func parseErrorCode(raw json.RawMessage) string {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" {
		return ""
	}
	var str string
	if json.Unmarshal(raw, &str) == nil {
		return strings.TrimSpace(str)
	}
	var num int64
	if json.Unmarshal(raw, &num) == nil {
		return fmt.Sprint(num)
	}
	return strings.Trim(s, `"`)
}

func hasJSONError(raw json.RawMessage) bool {
	s := strings.TrimSpace(string(raw))
	return s != "" && s != "null" && s != `""` && s != "false" && s != "{}"
}

func containsAny(s string, needles ...string) bool {
	for _, n := range needles {
		if strings.Contains(s, n) {
			return true
		}
	}
	return false
}

// classifyDeleteFailure interprets a failed `im messages delete` response without
// retaining any raw command output. alreadyGone is true only when Feishu
// explicitly confirms the message is already recalled or deleted (idempotent).
func classifyDeleteFailure(result commandResult) (alreadyGone bool, err error) {
	for _, raw := range [][]byte{result.stdout, result.stderr} {
		if len(raw) == 0 {
			continue
		}
		var env struct {
			Code  json.RawMessage `json:"code"`
			Msg   string          `json:"msg"`
			Error struct {
				Code           json.RawMessage `json:"code"`
				Type           string          `json:"type"`
				Subtype        string          `json:"subtype"`
				Message        string          `json:"message"`
				MissingScopes  []string        `json:"missing_scopes"`
				MissingScopes2 []string        `json:"missingScopes"`
			} `json:"error"`
		}
		if json.Unmarshal(raw, &env) != nil {
			continue
		}
		errCode := parseErrorCode(env.Error.Code)
		if errCode == "0" {
			errCode = ""
		}
		topCode := parseErrorCode(env.Code)
		if topCode == "0" {
			topCode = ""
		}
		code := firstNonEmpty(errCode, topCode)
		sub := strings.ToLower(strings.TrimSpace(env.Error.Subtype))
		typ := strings.ToLower(strings.TrimSpace(env.Error.Type))
		words := strings.ToLower(env.Msg + " " + env.Error.Message + " " + env.Error.Subtype)

		// Explicit Feishu confirmation that the message is already recalled/deleted.
		// Never allow a phrase match to override a conflicting structured error code.
		if code == "230011" || code == "231003" ||
			(code == "" && containsAny(words, "message is recalled", "message was withdrawn", "message has been withdrawn",
				"message has been recalled", "already recalled", "already withdrawn")) {
			return true, nil
		}
		// Invalid message_id parameter or past Feishu's recall time window.
		// Checked before generic token-expiry matching so "recall time expired"
		// never invalidates user auth.
		if code == "230001" || code == "230014" || code == "230040" ||
			containsAny(words, "recall time", "withdrawal time", "withdraw time",
				"exceed recall", "exceeded recall", "exceed the recall", "exceeded the recall",
				"cannot recall", "cannot be recalled", "can not recall", "not recallable") {
			return false, ErrDeleteNotRecallable
		}
		if code == "230002" || containsAny(words, "bot not in the chat", "bot is not in the group", "bot_not_in_chat") {
			return false, &Error{Kind: KindBotNotInChat}
		}
		scopes := append(env.Error.MissingScopes, env.Error.MissingScopes2...)
		if len(scopes) == 0 {
			scopes = scopesFromMessage(env.Error.Message)
		}
		switch {
		case sub == "rate_limited" || sub == "too_many_requests" || typ == "rate_limit":
			return false, &Error{Kind: KindRateLimited}
		case sub == "token_expired" || sub == "expired":
			return false, cliError(KindExpired, nil)
		case sub == "not_logged_in" || sub == "unauthorized" || typ == "authentication":
			return false, cliError(KindNotLoggedIn, nil)
		case sub == "missing_scope" || sub == "permission_denied" || sub == "forbidden" || typ == "permission":
			return false, &Error{Kind: KindMissingPermission, MissingScopes: scopes}
		}
		switch code {
		case "230012":
			return false, fmt.Errorf("%w: the sender cannot recall a message it did not send", ErrDeleteRefused)
		case "230027":
			return false, fmt.Errorf("%w: missing permission to recall this message", ErrDeleteRefused)
		case "230013":
			return false, fmt.Errorf("%w: the bot is not available to this user", ErrDeleteRefused)
		case "230006":
			return false, fmt.Errorf("%w: bot capability is not enabled", ErrDeleteRefused)
		case "99991672", "99991679", "99991676":
			return false, &Error{Kind: KindMissingPermission, MissingScopes: scopes}
		}
		switch {
		case typ == "validation" || typ == "invalid_request" || typ == "confirmation_required" || typ == "bad_request" || typ == "client":
			return false, fmt.Errorf("%w: request rejected", ErrDeleteRefused)
		case sub == "validation" || sub == "invalid_params" || sub == "invalid_parameter" || sub == "confirmation_required":
			return false, fmt.Errorf("%w: request rejected", ErrDeleteRefused)
		}
	}
	rawText := string(result.stdout) + "\n" + string(result.stderr)
	text := strings.ToLower(rawText)
	switch {
	case containsAny(text, "recall time", "withdrawal time", "withdraw time",
		"exceed recall", "exceeded recall", "cannot be recalled", "not recallable"):
		return false, ErrDeleteNotRecallable
	case strings.Contains(text, "missing scope") || strings.Contains(text, "missing_scope"):
		return false, &Error{Kind: KindMissingPermission, MissingScopes: scopesFromMessage(rawText)}
	case strings.Contains(text, "rate limit") || strings.Contains(text, "too many requests"):
		return false, &Error{Kind: KindRateLimited}
	case strings.Contains(text, "token expired") || strings.Contains(text, "token has expired"):
		return false, &Error{Kind: KindExpired}
	case strings.Contains(text, "not logged in") || strings.Contains(text, "not signed in"):
		return false, &Error{Kind: KindNotLoggedIn}
	}
	return false, ErrDeleteOutcomeUnknown
}

// classifyMessageLookupFailure interprets a failed `im +messages-mget` response
// without retaining raw command output. It strictly distinguishes missing
// messages (notFound=true), explicit OAuth missing-scope errors (wrapping
// ErrMessageReadScopeMissing), and pure forbidden/permission_denied errors
// (KindMissingPermission without ErrMessageReadScopeMissing) so callers never
// fail open on not_found or forbidden responses.
func classifyMessageLookupFailure(result commandResult) (notFound bool, err error) {
	for _, raw := range [][]byte{result.stdout, result.stderr} {
		if len(raw) == 0 {
			continue
		}
		var env struct {
			Code  json.RawMessage `json:"code"`
			Msg   string          `json:"msg"`
			Error struct {
				Code           json.RawMessage `json:"code"`
				Type           string          `json:"type"`
				Subtype        string          `json:"subtype"`
				Message        string          `json:"message"`
				MissingScopes  []string        `json:"missing_scopes"`
				MissingScopes2 []string        `json:"missingScopes"`
			} `json:"error"`
		}
		if json.Unmarshal(raw, &env) != nil {
			continue
		}
		errCode := parseErrorCode(env.Error.Code)
		if errCode == "0" {
			errCode = ""
		}
		topCode := parseErrorCode(env.Code)
		if topCode == "0" {
			topCode = ""
		}
		code := firstNonEmpty(errCode, topCode)
		sub := strings.ToLower(strings.TrimSpace(env.Error.Subtype))
		typ := strings.ToLower(strings.TrimSpace(env.Error.Type))
		words := strings.ToLower(env.Msg + " " + env.Error.Message + " " + env.Error.Subtype)

		if code == "230002" || containsAny(words, "bot not in the chat", "bot is not in the group", "bot_not_in_chat") {
			return false, &Error{Kind: KindBotNotInChat}
		}
		if code == "230001" || code == "230011" ||
			sub == "not_found" || sub == "resource_not_found" || sub == "message_not_found" ||
			(code == "" && containsAny(words, "not found", "does not exist")) {
			return true, nil
		}
		scopes := append(env.Error.MissingScopes, env.Error.MissingScopes2...)
		if len(scopes) == 0 {
			scopes = scopesFromMessage(env.Error.Message)
		}
		if sub == "missing_scope" || code == "99991672" || code == "99991679" || code == "99991676" ||
			len(scopes) > 0 || containsAny(words, "missing scope", "missing_scope", "missing required scope") {
			e := cliError(KindMissingPermission, ErrMessageReadScopeMissing)
			e.MissingScopes = scopes
			return false, e
		}
		switch {
		case sub == "rate_limited" || sub == "too_many_requests" || typ == "rate_limit":
			return false, &Error{Kind: KindRateLimited}
		case sub == "token_expired" || sub == "expired":
			return false, cliError(KindExpired, nil)
		case sub == "not_logged_in" || sub == "unauthorized" || typ == "authentication":
			return false, cliError(KindNotLoggedIn, nil)
		case sub == "forbidden" || sub == "permission_denied" || typ == "permission":
			return false, &Error{Kind: KindMissingPermission}
		}
	}
	rawText := string(result.stdout) + "\n" + string(result.stderr)
	text := strings.ToLower(rawText)
	switch {
	case containsAny(text, "not found", "does not exist"):
		return true, nil
	case containsAny(text, "missing scope", "missing_scope", "missing required scope"):
		e := cliError(KindMissingPermission, ErrMessageReadScopeMissing)
		e.MissingScopes = scopesFromMessage(rawText)
		return false, e
	case containsAny(text, "rate limit", "too many requests"):
		return false, &Error{Kind: KindRateLimited}
	case containsAny(text, "token expired", "token has expired"):
		return false, &Error{Kind: KindExpired}
	case containsAny(text, "not logged in", "not signed in"):
		return false, &Error{Kind: KindNotLoggedIn}
	case containsAny(text, "forbidden", "permission denied"):
		return false, &Error{Kind: KindMissingPermission}
	}
	return false, cliError(KindOther, errors.New("message query failed"))
}

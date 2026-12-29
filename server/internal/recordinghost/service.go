package recordinghost

import (
	"context"
	"net/http"
	"path/filepath"
	"sync"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/extwire"
)

// HostPorts is the narrow set of Assistant-owned host capabilities the seams
// need. The composition root supplies the Assistant's ports; extmgr does not.
type HostPorts interface {
	HostAudioStore() (any, error)
	HostSessionPort() any
	HostTranscriptionTarget(ctx context.Context) (ref, pinnedInstall string, err error)
}

type capturePrivateRouteProvider interface {
	HostSessionHandler() (prefix string, handler http.Handler)
}

// config holds the typed capabilities the service needs. None is the whole
// manager: each is one host fact or one provider the composition root owns.
type config struct {
	// ID is the single extension this service serves. The host calls every id;
	// the service compares against ID itself.
	ID string
	// Dir is the host's private state directory for sockets.
	Dir string
	// Logf writes host log lines.
	Logf func(format string, args ...any)
	// Relay dials the generic transcription extension point.
	Relay TranscriptionRelay
	// Instances is the extension host: what runs, what is installed.
	Instances host.Instances
	// Writer is the one answer to who may write recordings. Nil: nobody.
	Writer *meetingbook.RecordingRuntime
	// ManagerID names this manager: a switch is for the manager the owner named.
	ManagerID string
	// Settings keep the chosen writer.
	Settings meetingbook.WriterSettingStore
	// Restart restarts this manager under its supervisor; nil without one.
	Restart func()
	// OwnerActions is the durable one-time grant store; nil fails closed.
	OwnerActions OwnerActions
	// Provider returns the Assistant host ports. The composition root applies
	// the original "RecordingBridge first, RecordingCapture only when Bridge
	// is absent" selection rule before constructing the service.
	Provider func() HostPorts
	// AssistantHTTP replays Assistant-owned uploads over the bus.
	AssistantHTTP AssistantHTTP
}

// TranscriptionRelay is the generic transcription extension point
// implemented by extmgr and shared with voice/meeting transcription.
type TranscriptionRelay interface {
	TranscriptionInstall(ref string) string
	TranscriptionInfo(ctx context.Context, ref string) (extwire.TranscriptionInfo, error)
	TranscriptionDial(ctx context.Context, ref string) (conn *websocket.Conn, done func(), err error)
}

// runCredential is one run's capture token and run id. generation binds it to
// the process generation that issued it; 0 means not yet bound and is bound
// on the first validated read.
type runCredential struct {
	runID      string
	token      string
	generation uint64
}

// Service owns the recording module's private bridges and run credentials.
type Service struct {
	deps config

	transcription *transcriptionBridge
	audio         *audioBridge
	session       *sessionBridge

	mu    sync.Mutex
	creds map[string]*runCredential
}

// Option configures optional host capabilities.
type Option func(*config)

func WithLogf(f func(string, ...any)) Option { return func(c *config) { c.Logf = f } }
func WithRelay(r TranscriptionRelay) Option  { return func(c *config) { c.Relay = r } }
func WithInstances(i host.Instances) Option  { return func(c *config) { c.Instances = i } }
func WithWriter(w *meetingbook.RecordingRuntime) Option {
	return func(c *config) { c.Writer = w }
}

// WithSwitch lets the owner choose the writer the next manager starts with.
func WithSwitch(managerID string, settings meetingbook.WriterSettingStore, restart func()) Option {
	return func(c *config) { c.ManagerID, c.Settings, c.Restart = managerID, settings, restart }
}
func WithOwnerActions(o OwnerActions) Option { return func(c *config) { c.OwnerActions = o } }
func WithProvider(p func() HostPorts) Option { return func(c *config) { c.Provider = p } }

// WithAssistantHTTP supplies the authenticated Assistant bus call.
func WithAssistantHTTP(a AssistantHTTP) Option {
	return func(c *config) { c.AssistantHTTP = a }
}

// New builds the service. Start launches the sockets before extension
// processes are started.
func New(id, dir string, opts ...Option) *Service {
	cfg := config{ID: id, Dir: dir}
	for _, o := range opts {
		o(&cfg)
	}
	return &Service{deps: cfg, creds: map[string]*runCredential{}}
}

func (s *Service) serves(id string) bool { return id != "" && id == s.deps.ID }

// ---- Host adapter (passed to the bridge constructors) ----

func (s *Service) DataDir() string { return s.deps.Dir }

func (s *Service) Logf(format string, args ...any) {
	if s.deps.Logf != nil {
		s.deps.Logf(format, args...)
	}
}

func (s *Service) TranscriptionInstall(ref string) string {
	if s.deps.Relay != nil {
		return s.deps.Relay.TranscriptionInstall(ref)
	}
	return ""
}

func (s *Service) TranscriptionInfo(ctx context.Context, ref string) (extwire.TranscriptionInfo, error) {
	if s.deps.Relay != nil {
		return s.deps.Relay.TranscriptionInfo(ctx, ref)
	}
	return extwire.TranscriptionInfo{}, ErrBridgeTargetUnavailable
}

func (s *Service) TranscriptionDial(ctx context.Context, ref string) (*websocket.Conn, func(), error) {
	if s.deps.Relay != nil {
		return s.deps.Relay.TranscriptionDial(ctx, ref)
	}
	return nil, nil, ErrBridgeTargetUnavailable
}

func (s *Service) InstanceStorageKey(id string) string {
	if instance := s.instance(id); instance != nil {
		return instance.StorageKey()
	}
	return id
}

func (s *Service) InstanceScopeGranted(id, scope string) bool {
	instance := s.instance(id)
	return instance != nil && instance.ScopeGranted(scope)
}

func (s *Service) InstanceGeneration(id string) uint64 {
	if program := s.program(id); program != nil {
		return program.Generation()
	}
	return 0
}

func (s *Service) instance(id string) host.Instance {
	if s.deps.Instances == nil {
		return nil
	}
	return s.deps.Instances.Instance(id)
}

func (s *Service) program(id string) host.Program {
	if instance := s.instance(id); instance != nil {
		return instance.Program()
	}
	return nil
}

func (s *Service) ownerActions() OwnerActions { return s.deps.OwnerActions }

// runBinding returns the installed storage key and the session grant generation.
func (s *Service) runBinding(id string) (storageKey, generation string) {
	storageKey = s.InstanceStorageKey(id)
	if s.session != nil {
		generation = s.session.generationOf(id)
	}
	return storageKey, generation
}

// ---- lifecycle ----

// Start launches the three private seams once a provider exists. It returns the
// writer-lease admission gate the manager wires into its audio socket path.
func (s *Service) Start() (admission func() (func(), bool)) {
	if s == nil {
		return nil
	}
	var provider HostPorts
	if s.deps.Provider != nil {
		provider = s.deps.Provider()
	}
	if provider == nil {
		return nil
	}
	if enter, ok := provider.(interface{ EnterAudioStream() (func(), bool) }); ok {
		admission = enter.EnterAudioStream
	}
	target := provider.HostTranscriptionTarget
	if b, err := startTranscriptionBridge("", s, target, s.deps.ID); err != nil {
		s.Logf("recording transcription bridge: %v", err)
	} else {
		s.transcription = b
	}
	audioPath := filepath.Join(s.DataDir(), "audio-bridge.sock")
	if b, err := startAudioBridge(audioPath, &audioDispatcher{provider: provider}, s.Logf, s.deps.ID); err != nil {
		s.Logf("recording audio bridge: %v", err)
	} else {
		s.audio = b
	}
	rawSession := provider.HostSessionPort()
	port, ok := rawSession.(sessionBridgeBackend)
	if !ok {
		s.Logf("recording session bridge: Assistant returned no compatible session port")
		return admission
	}
	sessionPath := filepath.Join(s.DataDir(), "session-bridge.sock")
	session, err := startSessionBridge(sessionPath, port, s.Logf, s.deps.ID)
	if err != nil {
		s.Logf("recording session bridge: %v", err)
		return admission
	}
	s.session = session
	session.servedID = s.deps.ID
	s.installSessionC5c2(session, provider)
	if routes, ok := provider.(capturePrivateRouteProvider); ok {
		prefix, handler := routes.HostSessionHandler()
		session.mountAuthenticated(prefix, handler)
	}
	return admission
}

// Close stops every seam and revokes all grants.
func (s *Service) Close() {
	if s == nil {
		return
	}
	if s.audio != nil {
		s.audio.Close()
	}
	if s.session != nil {
		s.session.Close()
	}
	if s.transcription != nil {
		s.transcription.Close()
	}
	s.deps.Writer.CloseCandidateCapture()
}

// BindRun injects per-run credentials for the served id. The manager calls it
// for every extension; other ids are ignored.
func (s *Service) BindRun(id string, spec *host.Spec) {
	if s == nil || spec == nil || !s.serves(id) {
		return
	}
	if s.transcription != nil {
		s.transcription.bindRun(id, spec)
	}
	if s.audio != nil {
		s.audio.bindRun(id, spec)
	}
	if s.session != nil {
		s.session.bindRun(id, spec)
	}
	s.bindCaptureToken(id, spec)
}

// SandboxSockets returns the exact socket files for bridges that are started
// and whose consumer set authorizes id. Other ids and absent bridges yield no
// paths; socket access still requires a per-run token.
func (s *Service) SandboxSockets(id string) []string {
	if s == nil || !s.serves(id) {
		return nil
	}
	var paths []string
	if s.session != nil && s.session.consumers.allows(id) {
		paths = append(paths, s.session.path)
	}
	if s.audio != nil && s.audio.consumers.allows(id) {
		paths = append(paths, s.audio.path)
	}
	if s.transcription != nil && s.transcription.consumers.allows(id) {
		paths = append(paths, s.transcription.path)
	}
	return paths
}

// RevokeRun drops grants and the credential for one id. When generation is
// nonzero it only clears a credential bound to that generation: a late stop
// of an old process must not erase a newer run's token. Generation 0 revokes
// every generation (uninstall/disable/shutdown).
func (s *Service) RevokeRun(id string, generation uint64) {
	if s == nil || !s.serves(id) {
		return
	}
	if generation == 0 {
		if s.transcription != nil {
			s.transcription.revokeExtension(id)
		}
		if s.audio != nil {
			s.audio.revokeExtension(id)
		}
		if s.session != nil {
			s.session.revokeExtension(id)
		}
		s.clearCredential(id)
		return
	}
	if s.transcription != nil {
		s.transcription.revokeExtensionRun(id, generation)
	}
	if s.audio != nil {
		s.audio.revokeExtensionRun(id, generation)
	}
	if s.session != nil {
		s.session.revokeExtensionRun(id, generation)
	}
	s.mu.Lock()
	c := s.creds[id]
	if c != nil && (c.generation == 0 || c.generation == generation) {
		delete(s.creds, id)
	}
	s.mu.Unlock()
}

// ChoiceChanged ends transcription jobs whose contribution is no longer chosen.
func (s *Service) ChoiceChanged() {
	if s.transcription != nil {
		s.transcription.choiceChanged()
	}
}

// runCredential returns the current run token only for a live, matching
// generation.
func (s *Service) runCredential(id string, generation uint64) (runID, token string, ok bool) {
	if !s.serves(id) || generation == 0 {
		return "", "", false
	}
	current := s.InstanceGeneration(id)
	if current == 0 || current != generation {
		return "", "", false
	}
	s.mu.Lock()
	c := s.creds[id]
	if c == nil || c.runID == "" || c.token == "" {
		s.mu.Unlock()
		return "", "", false
	}
	if c.generation != 0 && c.generation != generation {
		s.mu.Unlock()
		return "", "", false
	}
	if c.generation == 0 {
		c.generation = generation
	}
	runID, token = c.runID, c.token
	s.mu.Unlock()
	return runID, token, true
}

func (s *Service) storeCredential(id, runID, token string) {
	generation := s.InstanceGeneration(id)
	s.mu.Lock()
	s.creds[id] = &runCredential{runID: runID, token: token, generation: generation}
	s.mu.Unlock()
}

func (s *Service) clearCredential(id string) {
	s.mu.Lock()
	delete(s.creds, id)
	s.mu.Unlock()
}

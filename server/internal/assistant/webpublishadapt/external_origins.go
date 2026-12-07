package webpublishadapt

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

const externalAgentOriginsSettingKey = "assistant.external_agent_origins"

type externalAgentOriginEntry struct {
	MachineID string                                `json:"machine_id"`
	Role      assistantwire.AgentExternalOriginRole `json:"role"`
	Ext       string                                `json:"ext,omitempty"`
	At        time.Time                             `json:"at"`
}

// ExternalOriginSettingStore is the minimal settings persistence seam for external Agent origins.
type ExternalOriginSettingStore interface {
	Setting(ctx context.Context, key string, dst any) (bool, error)
	PutSetting(ctx context.Context, key string, value any) error
}

// ExternalAgentOriginStore tracks non-assistant Agent sessions started by non-owner credentials
// (extensions or scoped tokens) under assistant.external_agent_origins. Zero value is ready to use.
type ExternalAgentOriginStore struct {
	mu      sync.Mutex
	loaded  bool
	entries map[string]*externalAgentOriginEntry
}

func externalAgentOriginKey(machine, session string) string {
	return machine + "\x00" + session
}

func (s *ExternalAgentOriginStore) loadLocked(ctx context.Context, st ExternalOriginSettingStore, logf func(string, ...any)) error {
	if s.loaded {
		return nil
	}
	m := map[string]*externalAgentOriginEntry{}
	if st != nil {
		if _, err := st.Setting(ctx, externalAgentOriginsSettingKey, &m); err != nil {
			if logf != nil {
				logf("load external agent origins: %v", err)
			}
			return err
		}
	}
	if m == nil {
		m = map[string]*externalAgentOriginEntry{}
	}
	s.entries = m
	s.loaded = true
	return nil
}

// Record persists an externally initiated Agent session under (canonMachine, session).
func (s *ExternalAgentOriginStore) Record(
	ctx context.Context,
	st ExternalOriginSettingStore,
	logf func(string, ...any),
	canonMachine string,
	p assistantwire.AgentExternalOriginParams,
) error {
	machine := strings.TrimSpace(canonMachine)
	session := strings.TrimSpace(string(p.SessionID))
	if machine == "" || session == "" || !p.Role.Valid() {
		return errors.New("invalid external agent origin")
	}
	now := time.Now().UTC()
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.loadLocked(ctx, st, logf); err != nil {
		return err
	}
	key := externalAgentOriginKey(machine, session)
	s.entries[key] = &externalAgentOriginEntry{
		MachineID: machine,
		Role:      p.Role,
		Ext:       strings.TrimSpace(string(p.Extension)),
		At:        now,
	}
	if len(s.entries) > 2048 {
		cutoff := now.Add(-90 * 24 * time.Hour)
		for k, v := range s.entries {
			if k != key && v != nil && !v.At.IsZero() && v.At.Before(cutoff) {
				delete(s.entries, k)
			}
		}
	}
	if st != nil {
		wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if err := st.PutSetting(wctx, externalAgentOriginsSettingKey, s.entries); err != nil {
			if logf != nil {
				logf("save external agent origins: %v", err)
			}
			return err
		}
	}
	return nil
}

// Lookup reports whether (canonMachine, session) was started by a non-owner credential.
// Returns an error when the backing store cannot be read so callers fail closed.
func (s *ExternalAgentOriginStore) Lookup(
	ctx context.Context,
	st ExternalOriginSettingStore,
	logf func(string, ...any),
	canonMachine, session string,
	sameMachine func(a, b string) bool,
) (role, ext string, external bool, err error) {
	if session == "" {
		return "", "", false, nil
	}
	canon := strings.TrimSpace(canonMachine)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.loadLocked(ctx, st, logf); err != nil {
		return "", "", false, err
	}
	if canon != "" {
		if o := s.entries[externalAgentOriginKey(canon, session)]; o != nil {
			return string(o.Role), o.Ext, true, nil
		}
	}
	suffix := "\x00" + session
	for k, o := range s.entries {
		if o == nil || !strings.HasSuffix(k, suffix) {
			continue
		}
		if canon == "" || o.MachineID == "" || (sameMachine != nil && sameMachine(canon, o.MachineID)) || canon == o.MachineID {
			return string(o.Role), o.Ext, true, nil
		}
	}
	return "", "", false, nil
}

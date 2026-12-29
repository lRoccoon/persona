package meetingbook

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// CandidateEnhancementTransport is the selected candidate's private speaker/regeneration boundary. extmgr installs
// the generation-bound implementation after the process is verified.
type CandidateEnhancementTransport interface {
	ImportSpeakerTurns(rawID string, req any, now time.Time) (bool, error)
	ArmRegeneration(rawID string, silent bool) error
}

type candidateNoProvider struct{ recordingwire.NoProvider }

// CandidateEnhancement keeps Core audio and summary work local and forwards only candidate-owned business operations.
// Every method enters the runtime for its complete call, so freeze/drain cannot race a provider request.
type CandidateEnhancement struct {
	candidateNoProvider
	engine    *kb.Engine
	runtime   *RecordingRuntime
	transport CandidateEnhancementTransport
}

var _ recordingwire.Provider = (*CandidateEnhancement)(nil)
var _ recordingwire.EnhancementProvider = (*CandidateEnhancement)(nil)

func NewCandidateEnhancement(engine *kb.Engine, runtime *RecordingRuntime) *CandidateEnhancement {
	return &CandidateEnhancement{engine: engine, runtime: runtime}
}

// SetEnhancementTransport installs the current verified candidate transport.
func (r *RecordingRuntime) SetEnhancementTransport(transport CandidateEnhancementTransport) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.enhancement = transport
	r.mu.Unlock()
}

// Supplied reports whether something supplies recording now (kb's recordingSupplied): the knowledge base may open before
// the extension manager has loaded the package.
func (p *CandidateEnhancement) Supplied() bool { return p.runtime == nil || p.runtime.Enabled() }

func (p *CandidateEnhancement) enter() (func(), error) {
	if p == nil || p.runtime == nil {
		return func() {}, nil
	}
	_, _, release, err := p.runtime.Enter(context.Background())
	return release, err
}

func (p *CandidateEnhancement) transportNow() (CandidateEnhancementTransport, error) {
	if p == nil || p.runtime == nil {
		return nil, errors.New("candidate enhancement transport is unavailable")
	}
	p.runtime.mu.Lock()
	transport := p.runtime.enhancement
	p.runtime.mu.Unlock()
	if transport == nil {
		return nil, errors.New("candidate enhancement transport is not ready")
	}
	return transport, nil
}

func (p *CandidateEnhancement) SummarizeRecordings(ctx context.Context, max int) int {
	release, err := p.enter()
	if err != nil || p.engine == nil {
		return 0
	}
	defer release()
	return p.engine.SummarizeRecordings(ctx, max)
}

func (p *CandidateEnhancement) ImportSpeakerTurns(rawID string, req recordingwire.SpeakerTurnsImportRequest, now time.Time) (bool, error) {
	release, err := p.enter()
	if err != nil {
		return false, err
	}
	defer release()
	transport, err := p.transportNow()
	if err != nil {
		return false, err
	}
	return transport.ImportSpeakerTurns(rawID, req, now)
}

func (p *CandidateEnhancement) AudioHeld(rawID string) ([][2]float64, error) {
	release, err := p.enter()
	if err != nil {
		return nil, err
	}
	defer release()
	state, err := p.engine.Store.AudioState(rawID)
	if err != nil {
		return nil, err
	}
	spans := state.Spans()
	out := make([][2]float64, 0, len(spans))
	for _, span := range spans {
		out = append(out, [2]float64{float64(span[0]) / recordingwire.AudioRate, float64(span[1]) / recordingwire.AudioRate})
	}
	return out, nil
}

func (p *CandidateEnhancement) dayAudio() (kb.DayAudioStateCore, error) {
	core, ok := p.engine.RecordingCore().(kb.DayAudioStateCore)
	if !ok {
		return nil, errors.New("day audio state is unavailable")
	}
	return core, nil
}

func (p *CandidateEnhancement) AudioStaging(rawID string) (recordingwire.AudioStagingMeta, error) {
	release, err := p.enter()
	if err != nil {
		return recordingwire.AudioStagingMeta{}, err
	}
	defer release()
	core, err := p.dayAudio()
	if err != nil {
		return recordingwire.AudioStagingMeta{}, err
	}
	return core.ReadDayAudioState(recordingwire.ID(rawID), time.Now().UTC())
}

func (p *CandidateEnhancement) AudioRead(rawID string, fromSeconds float64, dst []byte) (int, error) {
	release, err := p.enter()
	if err != nil {
		return 0, err
	}
	defer release()
	if p.engine == nil || p.engine.Store == nil || len(dst) == 0 {
		return 0, errors.New("audio range reader is unavailable")
	}
	from := int64(fromSeconds * recordingwire.AudioRate)
	read, err := p.engine.Store.AudioReadRange(rawID, from, int64(len(dst)))
	if err != nil {
		return 0, err
	}
	return copy(dst, read.PCM()), nil
}

func (p *CandidateEnhancement) AckRecordingAudio(rawID string, held [][2]float64) error {
	release, err := p.enter()
	if err != nil {
		return err
	}
	defer release()
	core, err := p.dayAudio()
	if err != nil {
		return err
	}
	return core.AckDayAudioState(recordingwire.ID(rawID), held, time.Now().UTC())
}

func (p *CandidateEnhancement) AskMinutes(rawID string) error {
	return p.arm(rawID, false)
}

func (p *CandidateEnhancement) AskMinutesSilent(rawID string, silent bool) error {
	return p.arm(rawID, silent)
}

func (p *CandidateEnhancement) arm(rawID string, silent bool) error {
	release, err := p.enter()
	if err != nil {
		return err
	}
	defer release()
	transport, err := p.transportNow()
	if err != nil {
		return err
	}
	return transport.ArmRegeneration(rawID, silent)
}

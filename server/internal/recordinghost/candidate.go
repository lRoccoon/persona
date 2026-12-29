package recordinghost

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/extmgr/moduleslot"
	"github.com/nwverse/persona/server/internal/extwire"
)

const (
	activationMost = 45 * time.Second
	privateCall    = 30 * time.Second
	privateAnswer  = 4 << 20
)

var errRunEnded = errors.New("the recording program's run has ended")

// PackageContract is what a package must declare to supply recording as extension id.
func PackageContract(id string) moduleslot.Contract {
	return moduleslot.Contract{ID: id, Prefix: "recordings", Routes: assistantwire.MigratableRecordingRoutes,
		Hub: []string{extension.ScopeKBRead, extension.ScopeModels}}
}

// trustedSource is the one rule for whose package may write recordings: a local one in its own slot, built in or signed
// by the official market. Whether it took a built-in over does not matter: installed on a build without one, it did not.
func trustedSource(id string, rec extension.Record, signedOfficial func() bool) bool {
	if rec.Remote != nil || rec.StorageKey() != id {
		return false
	}
	return rec.Source == extension.SourceBuiltin || rec.Source == extension.SourceInstalled && signedOfficial()
}

// mayWrite reports whether the installed package may be given the recordings to write.
func (s *Service) mayWrite(id string) bool {
	instance := s.instance(id)
	if instance == nil {
		return false
	}
	p := instance.Package()
	return p != nil && p.Problem == "" && p.PendingBuiltin == nil && p.Manifest != nil && p.Record.Enabled &&
		trustedSource(id, p.Record, instance.SignedOfficial) && p.Record.Granted.Covers(p.Manifest.Permissions) &&
		PackageContract(id).Complete(p.Manifest)
}

// candidateRun is one run of the recording program. All the host asks of the writer goes through the run it was made
// for and fails once that is not the current one: nothing meant for an old run reaches the next.
type candidateRun struct {
	s          *Service
	id         string
	program    host.Program
	runID      string
	generation uint64
	token      string
}

func (c *candidateRun) live() error {
	if c.s.program(c.id) != c.program || c.program.Generation() != c.generation {
		return errRunEnded
	}
	return nil
}

// activate opens recording for one run that came up paused: what is checked here is what the host can know before the
// program first resumes. Any failure leaves recording closed.
func (s *Service) activate(id, runID string) {
	program := s.program(id)
	if program == nil {
		return
	}
	generation := program.Generation()
	current, token, ok := s.runCredential(id, generation)
	if !ok || current != runID {
		return // it ended, or another run took its place
	}
	run := &candidateRun{s: s, id: id, program: program, runID: runID, generation: generation, token: token}
	if err := run.open(); err != nil {
		s.Logf("recording: run %s generation %d was not activated: %v", runID, generation, err)
	}
}

func (c *candidateRun) open() error {
	ctx, cancel := context.WithTimeout(context.Background(), activationMost)
	defer cancel()
	writer := c.s.deps.Writer
	if !writer.CandidateMayRun() { // it came up again while the writer was being stopped
		return errors.New("it is no longer the writer of this manager")
	}
	if !c.s.mayWrite(c.id) {
		return errors.New("the package's source, grants or routes did not verify")
	}
	writer.SetControl(c)
	writer.SetEnhancementTransport(c)
	writer.SetRoomToolTransport(c)
	writer.BindCandidateRun(c.runID, c.generation)
	capture, err := meetingbook.NewCaptureBridge(c.program.Spec().Socket, c.token,
		meetingbook.WithCaptureAskFromCaptions(), meetingbook.WithCaptureMarkOwnerAsked())
	if err != nil {
		return err
	}
	if err := writer.BindCandidateCapture(c.runID, c.generation, capture); err != nil {
		return err
	}
	if err := c.resume(ctx); err != nil {
		writer.ClearCandidateCapture(c.runID, c.generation)
		return err
	}
	writer.SetCandidateReady(c.runID, c.generation, true)
	c.s.deps.Instances.InstanceChanged()
	c.closeWithRun()
	return nil
}

func (c *candidateRun) resume(ctx context.Context) error {
	if err := c.s.deps.Writer.RecoverCaptureProjection(ctx); err != nil {
		return fmt.Errorf("recover the active recordings: %w", err)
	}
	result, supported, err := c.program.Drain(ctx, extension.DrainParams{Action: extension.DrainActionResume, Reason: "c5d-activate:" + c.runID})
	if err != nil {
		return err
	}
	if !supported || !result.Resumed {
		return errors.New("the program did not resume")
	}
	return c.live()
}

// closeWithRun closes recording again when the run ends, and at once when it ended since it was checked.
func (c *candidateRun) closeWithRun() {
	closed := func() {
		c.s.deps.Writer.SetCandidateReady(c.runID, c.generation, false)
		c.s.deps.Writer.ClearCandidateCapture(c.runID, c.generation)
		c.s.deps.Instances.InstanceChanged()
	}
	ended, cancel, ok := c.program.BindRun(context.Background())
	if !ok { // cancel is nil
		closed()
		return
	}
	go func() {
		defer cancel()
		<-ended.Done()
		closed()
	}()
}

// ---- meetingbook.WriterControl ----

type drainDetail struct {
	ActiveCaptures int      `json:"active_captures"`
	PhoneStreams   int      `json:"phone_streams"`
	OpenFeeds      int      `json:"open_feeds"`
	InFlight       int      `json:"in_flight"`
	Deliveries     int      `json:"deliveries"`
	PhoneIDs       []string `json:"phone_ids,omitempty"`
	CaptureIDs     []string `json:"capture_ids,omitempty"`
}

func (c *candidateRun) ask(ctx context.Context, action wire.DrainAction) (result wire.DrainResult, detail drainDetail, err error) {
	if err := c.live(); err != nil {
		return result, detail, err
	}
	result, supported, err := c.program.Drain(ctx, extension.DrainParams{Action: action})
	if err != nil {
		return result, detail, err
	}
	if !supported || result.Detail == "" {
		return result, detail, errors.New("the recording program gave no drain receipt")
	}
	if json.Unmarshal([]byte(result.Detail), &detail) != nil {
		return result, detail, errors.New("the recording program's drain receipt is malformed")
	}
	return result, detail, c.live()
}

func (c *candidateRun) ActiveCount(ctx context.Context) (int, error) {
	_, detail, err := c.ask(ctx, extension.DrainActionStatus)
	return detail.ActiveCaptures + detail.PhoneStreams, err
}

// ConnectionIDs are the program's open phone and Capture connections, for the resident ?now=1 view.
func (c *candidateRun) ConnectionIDs(ctx context.Context) (map[string]bool, error) {
	_, detail, err := c.ask(ctx, extension.DrainActionStatus)
	if err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(detail.PhoneIDs)+len(detail.CaptureIDs))
	for _, ids := range [][]string{detail.PhoneIDs, detail.CaptureIDs} {
		for _, id := range ids {
			out[id] = true
		}
	}
	return out, nil
}

func (c *candidateRun) DrainWriter(ctx context.Context) (meetingbook.DrainReceipt, error) {
	result, detail, err := c.ask(ctx, extension.DrainActionDrain)
	if err != nil {
		return meetingbook.DrainReceipt{}, err
	}
	return meetingbook.DrainReceipt{
		Mode: meetingbook.WriterCandidate, RunID: extwire.RecordingRunID(c.runID), Generation: c.generation,
		Supported: true, Drained: result.Drained, SafeToCutover: result.SafeToCutover, Committing: result.Committing,
		ActiveCaptures: detail.ActiveCaptures + detail.PhoneStreams, OpenFeeds: detail.OpenFeeds,
		InFlight: detail.InFlight, Deliveries: detail.Deliveries,
	}, nil
}

func (c *candidateRun) StopWriter(_ context.Context, receipt meetingbook.DrainReceipt) error {
	if string(receipt.RunID) != c.runID || receipt.Generation != c.generation {
		return errors.New("the drain receipt is another run's")
	}
	if err := c.live(); err != nil {
		return err
	}
	if !c.s.deps.Instances.StopInstance(c.id, c.generation) {
		return errRunEnded
	}
	return nil
}

func (c *candidateRun) RevokeWriter(context.Context) error {
	c.s.RevokeRun(c.id, 0)
	return nil
}

// ---- the program's private calls ----

func (c *candidateRun) post(ctx context.Context, path string, query url.Values, input []byte, output any) error {
	if err := c.live(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, privateCall)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://plugin"+path+"?"+query.Encode(), bytes.NewReader(input))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", "application/json")
	res, err := c.program.Client().Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("the recording program answered %s with HTTP %d", path, res.StatusCode)
	}
	if output != nil {
		if err := json.NewDecoder(io.LimitReader(res.Body, privateAnswer)).Decode(output); err != nil {
			return err
		}
	}
	return c.live()
}

func (c *candidateRun) RoomToolCall(ctx context.Context, recording, name string, args json.RawMessage) (string, bool, json.RawMessage, error) {
	var out struct {
		Text    string          `json:"text"`
		Failed  bool            `json:"failed"`
		Sources json.RawMessage `json:"sources"`
	}
	if len(args) == 0 {
		args = json.RawMessage(`{}`)
	}
	if err := c.post(ctx, "/c5d/room-tool", url.Values{"id": {recording}, "name": {name}}, args, &out); err != nil {
		return "", false, nil, err
	}
	return out.Text, out.Failed, out.Sources, nil
}

func (c *candidateRun) enhance(op, id string, input, output any) error {
	raw, err := json.Marshal(input)
	if err != nil {
		return err
	}
	return c.post(context.Background(), "/c5d/enhancement", url.Values{"op": {op}, "id": {id}}, raw, output)
}

func (c *candidateRun) ImportSpeakerTurns(rawID string, req any, _ time.Time) (bool, error) {
	var out struct {
		Changed bool `json:"changed"`
	}
	if err := c.enhance("speakers", rawID, req, &out); err != nil {
		return false, err
	}
	return out.Changed, nil
}

func (c *candidateRun) ArmRegeneration(rawID string, silent bool) error {
	return c.enhance("regenerate", rawID, map[string]any{"silent": silent}, nil)
}

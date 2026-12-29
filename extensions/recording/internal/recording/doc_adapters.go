package recordingext

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/docwriter"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/materialalgo"
)

// docStore optional capabilities. Isolated tests build runtimeApp with only a
// minimal recordingDocs fake; each helper degrades to a classified error when
// the real docwriter.Service is absent.

func (a *runtimeApp) readLiveDoc(ctx context.Context, id string) (docwriter.Live, error) {
	st, ok := a.docs.(interface {
		ReadLiveDoc(context.Context, string) (docwriter.Live, error)
	})
	if !ok || st == nil {
		return docwriter.Live{}, docwriter.ErrNotFound
	}
	return st.ReadLiveDoc(ctx, id)
}

func (a *runtimeApp) setAsks(ctx context.Context, id string, asks []docwriter.LiveAsk) (docwriter.Live, error) {
	st, ok := a.docs.(interface {
		SetAsks(context.Context, string, []docwriter.LiveAsk) (docwriter.Live, error)
	})
	if !ok || st == nil {
		return docwriter.Live{}, docwriter.ErrNotFound
	}
	return st.SetAsks(ctx, id, asks)
}

func (a *runtimeApp) replaceAsk(ctx context.Context, id string, ask docwriter.LiveAsk) (docwriter.Live, error) {
	st, ok := a.docs.(interface {
		ReplaceAsk(context.Context, string, docwriter.LiveAsk) (docwriter.Live, error)
	})
	if !ok || st == nil {
		return docwriter.Live{}, docwriter.ErrNotFound
	}
	return st.ReplaceAsk(ctx, id, ask)
}

func (a *runtimeApp) updateAsk(ctx context.Context, id, askID string, fn func(*docwriter.LiveAsk) error) (docwriter.Live, error) {
	st, ok := a.docs.(interface {
		UpdateAsk(context.Context, string, string, func(*docwriter.LiveAsk) error) (docwriter.Live, error)
	})
	if !ok || st == nil {
		return docwriter.Live{}, docwriter.ErrNotFound
	}
	return st.UpdateAsk(ctx, id, askID, fn)
}

func (a *runtimeApp) readMeta(ctx context.Context, id string) (*docwriter.Meta, error) {
	st, ok := a.docs.(interface {
		ReadMeta(context.Context, string) (*docwriter.Meta, error)
	})
	if !ok || st == nil {
		return nil, docwriter.ErrNotFound
	}
	return st.ReadMeta(ctx, id)
}

func (a *runtimeApp) readSegments(ctx context.Context, id string) ([]docwriter.Segment, error) {
	st, ok := a.docs.(interface {
		ReadSegments(context.Context, string) ([]docwriter.Segment, error)
	})
	if !ok || st == nil {
		return nil, docwriter.ErrNotFound
	}
	return st.ReadSegments(ctx, id)
}

func (a *runtimeApp) appendHandoff(ctx context.Context, id string, h docwriter.HandoffRecord) ([]docwriter.HandoffRecord, error) {
	st, ok := a.docs.(interface {
		AppendMeetingHandoff(context.Context, string, docwriter.HandoffRecord) ([]docwriter.HandoffRecord, error)
	})
	if !ok || st == nil {
		return nil, docwriter.ErrNotFound
	}
	return st.AppendMeetingHandoff(ctx, id, h)
}

func (a *runtimeApp) photosForRoom(ctx context.Context, id string) ([]materialalgo.Photo, []materialalgo.PhotoRef, error) {
	st, ok := a.docs.(interface {
		PhotosForRoom(context.Context, string) ([]materialalgo.Photo, []materialalgo.PhotoRef, error)
	})
	if !ok || st == nil {
		return nil, nil, docwriter.ErrNotFound
	}
	return st.PhotosForRoom(ctx, id)
}

func (a *runtimeApp) photoSending(ctx context.Context, id string, n int) error {
	st, ok := a.docs.(interface {
		PhotoSending(context.Context, string, int) error
	})
	if !ok || st == nil {
		return docwriter.ErrNotFound
	}
	return st.PhotoSending(ctx, id, n)
}

func (a *runtimeApp) photoForwarded(ctx context.Context, id string, n int) error {
	st, ok := a.docs.(interface {
		PhotoForwarded(context.Context, string, int) error
	})
	if !ok || st == nil {
		return docwriter.ErrNotFound
	}
	return st.PhotoForwarded(ctx, id, n)
}

func (a *runtimeApp) photoWithdrawn(ctx context.Context, id string, n int) error {
	st, ok := a.docs.(interface {
		PhotoWithdrawn(context.Context, string, int) error
	})
	if !ok || st == nil {
		return docwriter.ErrNotFound
	}
	return st.PhotoWithdrawn(ctx, id, n)
}

func (a *runtimeApp) photoImage(ctx context.Context, id string, n int) (string, []byte, error) {
	st, ok := a.docs.(interface {
		PhotoImage(context.Context, string, int) (string, []byte, error)
	})
	if !ok || st == nil {
		return "", nil, docwriter.ErrPhotoNotFound
	}
	return st.PhotoImage(ctx, id, n)
}

// roomArtifactDocs is the shared documents as the meeting's room is given them.
type roomArtifactDocs interface {
	ArtifactsForRoom(context.Context, string) ([]materialalgo.RoomArtifact, error)
	ArtifactForwarded(ctx context.Context, id string, n, version int) error
	ArtifactImage(context.Context, string, materialalgo.Artifact) (string, []byte, error)
}

func (a *runtimeApp) artifactsForRoom(ctx context.Context, id string) ([]materialalgo.RoomArtifact, error) {
	if st, ok := a.docs.(roomArtifactDocs); ok {
		return st.ArtifactsForRoom(ctx, id)
	}
	return nil, nil
}

func (a *runtimeApp) artifactForwarded(ctx context.Context, id string, n, version int) error {
	if st, ok := a.docs.(roomArtifactDocs); ok {
		return st.ArtifactForwarded(ctx, id, n, version)
	}
	return docwriter.ErrNotFound
}

func (a *runtimeApp) artifactImage(ctx context.Context, id string, art materialalgo.Artifact) (string, []byte, error) {
	if st, ok := a.docs.(roomArtifactDocs); ok {
		return st.ArtifactImage(ctx, id, art)
	}
	return "", nil, nil
}

// materialChanged has the minutes of recording id made again after a photo came or went or a document was shared.
func (a *runtimeApp) materialChanged(ctx context.Context, id string) {
	if a.summaries != nil {
		_ = a.summaries.MaterialChanged(context.WithoutCancel(ctx), id) // what was sent is stored either way
	}
	if a.background != nil {
		a.background.wakeUp()
	}
}

// openCaptures is the recordings a meeting bot had open when this process started, by what is stored. They are looked
// for once: one opened later comes through an upload, which the capture itself knows.
func (a *runtimeApp) openCaptures(ctx context.Context) ([]string, error) {
	a.capturesMu.Lock()
	defer a.capturesMu.Unlock()
	if a.captureFound {
		return a.captureIDs, nil
	}
	all, err := a.listRecordingIDs(ctx)
	if err != nil {
		return nil, err
	}
	var open []string
	for _, id := range all {
		switch state, err := a.recordingState(ctx, id); {
		case errors.Is(err, docwriter.ErrNotFound), docwriter.IsRecordingDeleted(err), errors.Is(err, docwriter.ErrInvalidRequest):
			// Gone, or its documents are damaged: the other meetings are found all the same.
		case err != nil:
			return nil, err
		case state.OpenCapture():
			open = append(open, id)
		}
	}
	a.captureIDs, a.captureFound = open, true
	return open, nil
}

// captureDocs is the document writer of a live capture: an upload that leaves it recording has the reminders look at
// it, and a document shared after the minutes has them made again.
type captureDocs struct {
	*docwriter.Service
	app *runtimeApp
}

func (d captureDocs) PutRecording(ctx context.Context, req docwriter.PutRecordingRequest) (*docwriter.WriteOutcome, error) {
	out, err := d.Service.PutRecording(ctx, req)
	if err == nil && out.Status == docwriter.StatusExpired {
		return nil, docwriter.ErrTranscriptExpired // the bot is refused: an expired meeting is not captured on
	}
	if err == nil {
		d.app.trackGuard(out)
		if out.Room {
			d.app.kickRoom(string(out.DomainID))
		}
	}
	return out, err
}

// The explainer reads the live log: it wakes on every line that joins it.
func (d captureDocs) UpdateLive(ctx context.Context, id string, fn func(*docwriter.Live) (bool, error)) (docwriter.Live, error) {
	l, err := d.Service.UpdateLive(ctx, id, fn)
	if err == nil {
		d.app.onLiveLines(id)
	}
	return l, err
}

func (d captureDocs) AppendHubLive(ctx context.Context, id string, sg docwriter.LiveSegment, exact bool, isBack func() bool, assumed ...docwriter.SpokenSpan) (docwriter.Live, int, bool, error) {
	l, at, back, err := d.Service.AppendHubLive(ctx, id, sg, exact, isBack, assumed...)
	switch {
	case at >= 0:
		d.app.onLiveLines(id)
	case err == nil:
		// Said with the role off, as in every meeting the web records: the live log and the room get nothing, and
		// without a live log the explainer reads the hub's transcript.
		d.app.kickExplainer(id, false)
	}
	return l, at, back, err
}

func (d captureDocs) FillLiveFromDevice(ctx context.Context, id string) (docwriter.Live, int, error) {
	l, added, err := d.Service.FillLiveFromDevice(ctx, id)
	if added > 0 {
		d.app.onLiveLines(id)
	}
	return l, added, err
}

func (d captureDocs) AddArtifact(ctx context.Context, id string, in docwriter.ArtifactInput) (*docwriter.ArtifactOutcome, error) {
	out, err := d.Service.AddArtifact(ctx, id, in)
	if err == nil && out != nil && out.Material {
		d.app.materialChanged(ctx, id)
		d.app.kickRoom(id)
	}
	return out, err
}

func (a *runtimeApp) mediaRevs(ctx context.Context, id string) (photos, artifacts int64) {
	reader, ok := a.docs.(mediaRevisionReader)
	if !ok || reader == nil {
		return 0, 0
	}
	return reader.MediaRevs(ctx, id)
}

func (a *runtimeApp) transcriptOfRecord(ctx context.Context, id string) ([]docwriter.Segment, error) {
	st, ok := a.docs.(interface {
		TranscriptOfRecord(context.Context, string) ([]docwriter.Segment, error)
	})
	if !ok || st == nil {
		segs, err := a.readSegments(ctx, id)
		return segs, err
	}
	return st.TranscriptOfRecord(ctx, id)
}

func (a *runtimeApp) meetingPhotos(ctx context.Context, id string) ([]materialalgo.Photo, error) {
	st, ok := a.docs.(interface {
		MeetingPhotos(context.Context, string) ([]materialalgo.Photo, error)
	})
	if !ok || st == nil {
		return nil, nil
	}
	return st.MeetingPhotos(ctx, id)
}

func (a *runtimeApp) setExplainerConfig(ctx context.Context, id string, enabled *bool, contextVal *string, now time.Time) (docwriter.Live, bool, error) {
	st, ok := a.docs.(interface {
		SetExplainerConfig(context.Context, string, *bool, *string, time.Time) (docwriter.Live, bool, error)
	})
	if !ok || st == nil {
		return docwriter.Live{}, false, docwriter.ErrNotFound
	}
	return st.SetExplainerConfig(ctx, id, enabled, contextVal, now)
}

func (a *runtimeApp) appendExplanations(ctx context.Context, id string, cursor int, items []docwriter.LiveExplanation, now time.Time, maxItems int) (docwriter.Live, int, error) {
	st, ok := a.docs.(interface {
		AppendExplanations(context.Context, string, int, []docwriter.LiveExplanation, time.Time, int) (docwriter.Live, int, error)
	})
	if !ok || st == nil {
		return docwriter.Live{}, 0, docwriter.ErrNotFound
	}
	return st.AppendExplanations(ctx, id, cursor, items, now, maxItems)
}

func (a *runtimeApp) replacePrivateAsk(ctx context.Context, id string, ask docwriter.PrivateAsk, maxItems int) (docwriter.Live, error) {
	st, ok := a.docs.(interface {
		ReplacePrivateAsk(context.Context, string, docwriter.PrivateAsk, int) (docwriter.Live, error)
	})
	if !ok || st == nil {
		return docwriter.Live{}, docwriter.ErrNotFound
	}
	return st.ReplacePrivateAsk(ctx, id, ask, maxItems)
}

func (a *runtimeApp) updatePrivateAsk(ctx context.Context, id, askID string, fn func(*docwriter.PrivateAsk) error) (docwriter.Live, error) {
	st, ok := a.docs.(interface {
		UpdatePrivateAsk(context.Context, string, string, func(*docwriter.PrivateAsk) error) (docwriter.Live, error)
	})
	if !ok || st == nil {
		return docwriter.Live{}, docwriter.ErrNotFound
	}
	return st.UpdatePrivateAsk(ctx, id, askID, fn)
}

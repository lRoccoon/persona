package kb

// Core read path for shared online-meeting artifacts: stays available with or without the recording module.

import (
	"os"
)

// ArtifactsMarkdown returns recording rawID's artifacts.md (searchable lines "[M1] HH:MM:SS ..."),
// or "" when absent or unknown.
func (e *Engine) ArtifactsMarkdown(rawID string) string {
	id, ok := RecordingID(rawID)
	if !ok {
		return ""
	}
	e.Store.recFilesMu.RLock()
	defer e.Store.recFilesMu.RUnlock()
	raw, err := os.ReadFile(e.Store.path(KindRecording, id, artifactsText))
	if err != nil {
		return ""
	}
	return string(raw)
}

// ArtifactsRead returns recording rawID's listed shared artifacts, oldest first, with Cited set from its current
// minutes, and PartArtifacts' revision; works on a read-only knowledge base too.
func (e *Engine) ArtifactsRead(rawID string) ([]Artifact, int64, error) {
	e.Store.recMu.Lock()
	defer e.Store.recMu.Unlock()
	r, err := e.Store.photosRecording(rawID)
	if err != nil {
		return nil, 0, err
	}
	b, err := e.Store.readArtifacts(string(r.ID))
	if err != nil {
		return nil, 0, err
	}
	cited := e.Store.citedArtifacts(string(r.ID))
	out := make([]Artifact, 0, len(b.Artifacts))
	for _, a := range b.Artifacts {
		out = append(out, a.Artifact(cited))
	}
	return out, b.Rev, nil
}

// ArtifactImage returns the stored image mime type and bytes for artifact n of recording rawID.
// Returns ErrRecordingDeleted, ErrNotFound, or ErrArtifactNotFound when missing or not an image.
func (e *Engine) ArtifactImage(rawID string, n int) (string, []byte, error) {
	r, err := e.Store.photosRecording(rawID)
	if err != nil {
		return "", nil, err
	}
	st := e.Store
	st.recFilesMu.RLock()
	defer st.recFilesMu.RUnlock()
	b, _, err := st.readArtifactsLocked(string(r.ID))
	if err != nil {
		return "", nil, err
	}
	i := b.Index(n)
	if i < 0 {
		return "", nil, ErrArtifactNotFound
	}
	a := b.Artifacts[i]
	name := a.FileName()
	if name == "" {
		return "", nil, ErrArtifactNotFound
	}
	data, err := os.ReadFile(st.path(KindRecording, string(r.ID), photosDir, name))
	if os.IsNotExist(err) {
		return "", nil, ErrArtifactNotFound
	}
	if err != nil {
		return "", nil, err
	}
	return a.Mime, data, nil
}

// ArtifactTexts returns the words and metadata of recording rawID's shared artifacts, oldest first.
func (e *Engine) ArtifactTexts(rawID string) []ArtifactText {
	id, ok := RecordingID(rawID)
	if !ok {
		return nil
	}
	b, err := e.Store.readArtifacts(id)
	if err != nil {
		return nil
	}
	out := make([]ArtifactText, 0, len(b.Artifacts))
	for _, a := range b.Artifacts {
		out = append(out, a.Words())
	}
	return out
}

func (s *Store) readArtifacts(id string) (artifactBook, error) {
	s.recFilesMu.RLock()
	defer s.recFilesMu.RUnlock()
	b, _, err := s.readArtifactsLocked(id)
	return b, err
}

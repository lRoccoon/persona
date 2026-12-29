package main

// The host revision is the stream position, not an ordering of random
// epoch IDs. Keep the last completed fence during the next partial snapshot.
type epochProgress struct {
	Epoch    string   `json:"epoch"`
	Revision uint64   `json:"revision"`
	Pending  []string `json:"pending,omitempty"`
	Active   string   `json:"active,omitempty"`
	Fence    uint64   `json:"fence,omitempty"`
}

func (s *bankState) noteSnapshot(d documentRecord, segments []string) {
	if len(segments) == 0 {
		return
	}
	if s.Epochs == nil {
		s.Epochs = map[string]epochProgress{}
	}
	progress := s.Epochs[d.Source.ID]
	if d.Source.Revision <= progress.Revision {
		return
	}
	progress.Epoch, progress.Revision, progress.Pending = d.Epoch, d.Source.Revision, segments
	s.Epochs[d.Source.ID] = progress
}

// Called under the ledger lock, including after asynchronous readback.
// A later verified revision of the same segment also covers a skipped
// stale day. A submission, failure, or a document from another epoch cannot.
func (s bankState) retireEpochs() {
	for source, p := range s.Epochs {
		if len(p.Pending) == 0 {
			continue
		}
		complete := true
		for _, segment := range p.Pending {
			id := sourceRef{ID: source, Segment: segment}.documentID()
			d, ok := s.Documents[id]
			if !ok || !d.committed() || d.Epoch != p.Epoch || d.Source.Revision < p.Revision {
				complete = false
				break
			}
		}
		if complete {
			p.Active, p.Fence, p.Pending = p.Epoch, p.Revision, nil
			s.Epochs[source] = p
		}
	}
	for id, d := range s.Documents {
		p := s.Epochs[d.Source.ID]
		// Legacy records lack proof of epoch membership. They require a
		// separate migration, never a guess based on a segment hash.
		if d.committed() && d.Epoch != "" && d.Epoch != p.Active && d.Source.Revision < p.Fence {
			d.Superseded = true
			s.Documents[id] = d
		}
	}
}

// A delayed snapshot can name a different day from every retired segment.
// Check generation membership before it can advance the active fence.
func (s bankState) retiredEpoch(d documentRecord) bool {
	active := s.Epochs[d.Source.ID].Active
	if d.Epoch == "" || active == "" || active == d.Epoch {
		return false
	}
	for _, old := range s.Documents {
		if old.Superseded && old.Source.ID == d.Source.ID && old.Epoch == d.Epoch {
			return true
		}
	}
	return false
}

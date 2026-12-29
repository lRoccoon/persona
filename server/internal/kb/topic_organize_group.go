package kb

// New groups (docs/assistant/knowledge.md "Organizing topics"): an organizing pass makes a topic that holds no points
// of its own, only a name and one line, for other topics to sit under (topic_tree.go: "a group is a topic with no
// points of its own"). The call names the new topic's slug as the topic and carries TopicEdits.NewGroup, and a parent
// if the group is to sit under a topic itself. There is no topic to fingerprint, so a call has no expected_fingerprint;
// what stands in for it is that the slug and the name must be free, now and again when a pending batch is confirmed.
//
// A group is made like any other edit: checked on its own and dropped with its reason (a plain slug, a name, a free
// slug, a free name, room under the pipeline's topic limit), dry-run, applied with its undo recorded first, or kept in
// a pending batch for the user. In a pending batch a parent edit may name a group the batch makes, and a confirmation
// makes every group of the batch first, then sets the parents. An undo takes a group away again when it is still
// empty: no points, no candidates, no topic under it.
//
// A group is held, as a parent is: locked_fields names "group" and provenance says by whom (the user for a confirmed
// batch). The hold is what keeps forgetting sources from removing it: a topic is removed when it has lost its last
// point or candidate (forgetTopicSources), and a group the pipeline once filed a candidate under would go with it,
// leaving the topics under it with a parent that is gone. It is no field of meta.json, and "group" is not a lockable
// field, so an extension cannot unlock it.

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/kbwire"
)

// The group's edit, its outcomes' reasons (kbwire.TopicOpKind, kbwire.TopicOpReason) and its content.
type TopicGroup = kbwire.TopicGroup

const (
	TopicOpNewGroup      = kbwire.TopicOpNewGroup
	TopicOpNameTaken     = kbwire.TopicOpNameTaken
	TopicOpSlugTaken     = kbwire.TopicOpSlugTaken
	TopicOpTooManyTopics = kbwire.TopicOpTooManyTopics
	TopicOpNotEmpty      = kbwire.TopicOpNotEmpty
)

const (
	// groupField is what a group is held under (see above).
	groupField = "group"
	// maxGroupNameRunes: a group's name is as short as the names the pipeline gives topics.
	maxGroupNameRunes = topicPathRunes
)

// holdGroup holds tg as a group by call.writer, as holdParent holds a parent: locked, with a provenance entry unless the
// user holds it. Every writer holds the groups it makes, the pipeline too, since this hold only keeps a group from being
// forgotten away; who may change what is the fields' own.
func holdGroup(tg *Tagging, call organizeCall) {
	tg.LockedFields = addUnique(tg.LockedFields, groupField)
	slices.Sort(tg.LockedFields)
	if call.writer == UserWriter {
		delete(tg.Provenance, groupField)
		return
	}
	if tg.Provenance == nil {
		tg.Provenance = map[string]Provenance{}
	}
	tg.Provenance[groupField] = Provenance{By: call.writer, At: call.now}
}

// cleanGroup is a group as it is made: the name on one line, the note on one line and clipped, as a hand edit's.
func cleanGroup(g TopicGroup) TopicGroup {
	return TopicGroup{Name: strings.Join(strings.Fields(g.Name), " "), Note: oneLine(g.Note)}
}

// groupTopic is the topic a group would be, made at created and held by call.writer: what the checks, the plan and the
// write read of it before it exists.
func groupTopic(slug string, g TopicGroup, created time.Time, call organizeCall) *Topic {
	t := &Topic{Slug: slug, Name: g.Name, Note: g.Note, Created: created, Updated: created}
	holdGroup(&t.Tagging, call)
	return t
}

// batchGroups are the groups a pending batch makes, as topics that do not exist yet (made at no time): a call that joins
// the batch may name one as its parent, by slug or name, and the dry run of a confirmation knows them.
func batchGroups(b *organizeBatch, call organizeCall) []*Topic {
	var out []*Topic
	for _, ed := range b.Edits {
		if ed.NewGroup != nil {
			out = append(out, groupTopic(ed.Topic, cleanGroup(*ed.NewGroup), time.Time{}, call))
		}
	}
	return out
}

// overlayParents puts the parents a pending batch's edits set in parents (the tree as the batch would leave it).
func overlayParents(parents map[string]string, edits []TopicBatchEdit) {
	for _, ed := range edits {
		if ed.Parent == nil {
			continue
		}
		if *ed.Parent == "" {
			delete(parents, ed.Topic)
		} else {
			parents[ed.Topic] = *ed.Parent
		}
	}
}

// nameTaken is the topic that has name or slug as its name, slug or alias, read as normName reads them: findTopic would
// find that topic by it, and a second one could not be told from it. nil when none does.
func nameTaken(all []*Topic, name, slug string) *Topic {
	keys := slices.DeleteFunc([]string{normName(name), normName(slug)}, func(k string) bool { return k == "" })
	for _, t := range all {
		own := []string{normName(t.Name), normName(t.Slug)}
		for _, a := range t.Aliases {
			own = append(own, normName(a))
		}
		if slices.ContainsFunc(keys, func(k string) bool { return slices.Contains(own, k) }) {
			return t
		}
	}
	return nil
}

func pathExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// checkNewGroup checks the making of group g under slug against the topics there are (all, the groups of the batch
// before it included): a plain slug, a name, a slug and a name nobody has, and room under the topic limit the
// pipeline stops at (maxTopics, which counts every topic on disk, one without points too). It answers the edit, and
// the group as it would be (made at call.now) when it may be made, nil when it is dropped.
func (e *Engine) checkNewGroup(slug string, g TopicGroup, all []*Topic, call organizeCall) (TopicOpResult, *Topic) {
	r := TopicOpResult{Topic: slug, Op: kbwire.TopicOpNewGroup, Outcome: kbwire.TopicOpApplied}
	drop := func(reason kbwire.TopicOpReason, detail string) (TopicOpResult, *Topic) {
		r.Outcome, r.Reason, r.Detail = kbwire.TopicOpDropped, reason, detail
		return r, nil
	}
	g = cleanGroup(g)
	switch n := utf8.RuneCountInString(g.Name); {
	case slug == "" || slug != Slug(slug) || slug != SafeID(slug):
		return drop(kbwire.TopicOpBadName, "the slug is not a plain one: lower-case letters, digits and hyphens")
	case n == 0:
		return drop(kbwire.TopicOpBadName, "a group needs a name")
	case n > maxGroupNameRunes:
		return drop(kbwire.TopicOpBadName, fmt.Sprintf("a name over %d characters", maxGroupNameRunes))
	}
	if slices.ContainsFunc(all, func(t *Topic) bool { return t.Slug == slug }) || pathExists(e.Store.path(KindTopic, slug)) {
		return drop(kbwire.TopicOpSlugTaken, slug)
	}
	if t := nameTaken(all, g.Name, slug); t != nil {
		return drop(kbwire.TopicOpNameTaken, t.Slug)
	}
	if len(all) >= maxTopics {
		return drop(kbwire.TopicOpTooManyTopics, fmt.Sprintf("%d topics already, at most %d", len(all), maxTopics))
	}
	return r, groupTopic(slug, g, call.now, call)
}

// organizeNewGroup is OrganizeTopic for a call that makes topic slug as a group (o.NewGroup): dry-run, kept in a pending
// batch, or made now with its undo recorded first, and joined to a batch of the writer's that is open. It takes a parent
// besides, which is checked like any parent edit, and nothing that arranges points: a new group has none.
func (e *Engine) organizeNewGroup(slug string, o TopicOrganize, writer string, lock bool, now time.Time) (TopicOrganizeResult, error) {
	switch {
	case e.Store.ReadOnly():
		return TopicOrganizeResult{}, ErrReadOnly
	case writer == "" || writer == UserWriter:
		return TopicOrganizeResult{}, fmt.Errorf("%w: the user's edits come through confirm_batch", ErrInvalidOrganize)
	case o.ConfirmBatch != "" || o.RejectBatch != "" || o.UndoBatch != "":
		return TopicOrganizeResult{}, fmt.Errorf("%w: a batch action goes alone", ErrInvalidOrganize)
	case len(o.MovePoints)+len(o.RenamePath)+len(o.FoldPath) > 0:
		return TopicOrganizeResult{}, fmt.Errorf("%w: a new group has no points to arrange: it takes a parent and nothing else", ErrInvalidOrganize)
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	call := organizeCall{writer: writer, lock: lock && writer != PipelineWriter, dryRun: o.DryRun, pending: o.Pending, now: now.UTC()}
	s := e.Store
	s.applyMu.Lock()
	defer s.applyMu.Unlock()
	s.topicMu.Lock()
	defer s.topicMu.Unlock()
	l, dirty, err := e.organizeLogRecovered(call.now)
	if err != nil {
		return TopicOrganizeResult{}, err
	}
	done := func(res TopicOrganizeResult, err error) (TopicOrganizeResult, error) {
		if dirty { // a stopped write was settled, or a batch kept: on disk even when this call writes nothing else
			err = errors.Join(err, s.writeOrganize(l, call.now))
		}
		return res, err
	}
	if err := l.waits(slug); err != nil {
		return done(TopicOrganizeResult{}, err)
	}
	var join *organizeBatch
	if o.Batch != "" {
		join = l.find(o.Batch)
		want := kbwire.TopicBatchApplied
		if o.Pending {
			want = kbwire.TopicBatchPending
		}
		switch {
		case join == nil || join.By != writer || join.State != want ||
			want == kbwire.TopicBatchApplied && join.Applier != writer: // a batch the user confirmed is the user's now
			return done(TopicOrganizeResult{}, fmt.Errorf("%w: batch %s is not an open %s batch of this writer", ErrInvalidOrganize, o.Batch, want))
		case len(join.Edits) >= maxBatchEdits:
			return done(TopicOrganizeResult{}, fmt.Errorf("%w: batch %s holds %d calls already, the most a batch takes: open a new one", ErrInvalidOrganize, o.Batch, maxBatchEdits))
		}
	}
	all := s.Topics()
	if join != nil && o.Pending { // the groups an open pending batch makes are there for the calls after them
		all = append(all, batchGroups(join, call)...)
	}
	parents := TopicParents(all)
	if join != nil && o.Pending {
		overlayParents(parents, join.Edits)
	}

	r, g := e.checkNewGroup(slug, *o.NewGroup, all, call)
	res := TopicOrganizeResult{DryRun: o.DryRun, Ops: []TopicOpResult{r}}
	var kept TopicEdits
	var parentTo *string
	beforeHints := organizeHints(slug, nil, parents, all)
	if o.Parent != nil {
		if g == nil { // nothing is made, so nothing sits anywhere
			res.Ops = append(res.Ops, TopicOpResult{Topic: slug, Op: kbwire.TopicOpParent, Outcome: kbwire.TopicOpDropped,
				Reason: kbwire.TopicOpNoChange, Detail: "the group was not made"})
		} else {
			pr, to := e.checkParent(g, *o.Parent, parents, append(slices.Clone(all), g), call)
			res.Ops = append(res.Ops, pr)
			if to != nil {
				parentTo, kept.Parent = to, to
				if *to != "" {
					parents[slug] = *to
				}
			}
		}
	}
	if g != nil {
		for _, h := range organizeHints(slug, nil, parents, append(slices.Clone(all), g)) {
			if !slices.ContainsFunc(beforeHints, func(b TopicHint) bool { return sameHint(b, h) }) {
				res.Hints = append(res.Hints, h)
			}
		}
	}
	if call.pending {
		for i := range res.Ops {
			if res.Ops[i].Outcome == kbwire.TopicOpApplied {
				res.Ops[i].Outcome = kbwire.TopicOpPending
			}
		}
	}
	if call.dryRun || g == nil {
		return done(res, nil)
	}
	kept.NewGroup = &TopicGroup{Name: g.Name, Note: g.Note}
	edit := TopicBatchEdit{Topic: slug, TopicEdits: kept}
	if parentTo != nil && *parentTo != "" {
		if i := slices.IndexFunc(all, func(x *Topic) bool { return x.Slug == *parentTo }); i >= 0 {
			edit.ParentCreated = all[i].Created.UTC()
		}
	}
	if call.pending {
		if join == nil {
			if n := l.pendingBy(writer); n >= maxPendingPerWriter {
				return done(TopicOrganizeResult{}, fmt.Errorf("%w: %d batches of this writer wait for the user already (at most %d)", ErrInvalidOrganize, n, maxPendingPerWriter))
			}
			l.Batches = append(l.Batches, organizeBatch{TopicBatch: TopicBatch{ID: newBatchID(now), By: writer, At: call.now,
				Why: oneLine(o.Why), State: kbwire.TopicBatchPending}})
			join = &l.Batches[len(l.Batches)-1]
		}
		join.Edits = append(join.Edits, edit)
		res.Batch = join.ID
		dirty = true
		return done(res, nil)
	}

	// Made now: recorded first (applying, with what puts it back), then written, then marked applied (OrganizeTopic's way).
	plan := e.organizePlan(g, topicFile{}, nil, parentTo, call)
	plan.Group = true
	if join == nil {
		l.Batches = append(l.Batches, organizeBatch{TopicBatch: TopicBatch{ID: newBatchID(now), By: writer, At: call.now,
			Why: oneLine(o.Why), State: kbwire.TopicBatchApplied}, Applier: writer})
		join = &l.Batches[len(l.Batches)-1]
		join.Inflight = &organizeInflight{} // Resume "": the batch goes when the write is put back
	} else {
		join.Inflight = &organizeInflight{Resume: join.State, Edits: len(join.Edits), Undo: len(join.Undo), Applier: join.Applier, Decided: join.Decided}
	}
	id := join.ID
	join.Edits, join.Undo = append(join.Edits, edit), append(join.Undo, plan)
	join.State, join.Decided = kbwire.TopicBatchApplying, call.now
	if err := s.writeOrganize(l, call.now); err != nil {
		return res, err
	}
	dirty = false
	if err := e.createGroup(g, call); err != nil {
		return res, e.settleInflight(&l, id, call.now, err)
	}
	if parentTo != nil {
		if err := e.writeOrganized(g, topicFile{}, nil, parentTo, call); err != nil {
			return res, e.settleInflight(&l, id, call.now, err)
		}
	}
	b := l.find(id)
	b.State, b.Inflight = kbwire.TopicBatchApplied, nil
	res.Batch = id
	if t, ok := s.Topic(slug); ok {
		if f, err := s.topicFile(slug); err == nil {
			res.Fingerprint = organizeFingerprint(t, f.Points)
		}
	}
	return res, s.writeOrganize(l, call.now)
}

// createGroup writes group g (as groupTopic made it) as a topic with no points: points.json, summary.md, then meta.json,
// the one that makes it a topic. The caller holds applyMu and topicMu.
func (e *Engine) createGroup(g *Topic, call organizeCall) error {
	t := *g // writeTopic changes the topic it is given
	t.Persisted = false
	if err := e.Store.writeTopic(&t, topicFile{}, call.now); err != nil {
		return err
	}
	if made, ok := e.Store.Topic(g.Slug); ok {
		e.index(KindTopic, made.Slug, made.Name, made.Tagging, made.Note, made.Updated)
	}
	return nil
}

// groupHolds says what keeps group slug from going: the points and candidates it holds, and the topics under it.
func (e *Engine) groupHolds(slug string) (string, error) {
	f, err := e.Store.topicFile(slug)
	if err != nil {
		return "", err
	}
	under := 0
	for _, t := range e.Store.Topics() {
		if strings.TrimSpace(t.Parent) == slug {
			under++
		}
	}
	var held []string
	if n := len(f.Points); n > 0 {
		held = append(held, pointCount(n))
	}
	if n := len(f.Pending); n > 0 {
		held = append(held, fmt.Sprintf("%d candidate(s)", n))
	}
	if under > 0 {
		held = append(held, fmt.Sprintf("%d topic(s) under it", under))
	}
	return strings.Join(held, ", "), nil
}

// putBackGroup puts back the making of group t (u, the batch's index-th call): takes it away when it is empty still, and
// names it (skipped, not_empty) when it is not, leaving it as it is, its parent too. Callers hold applyMu and topicMu.
func (e *Engine) putBackGroup(t *Topic, u topicUndo, index int) ([]TopicOpResult, error) {
	held, err := e.groupHolds(t.Slug)
	if err != nil {
		return nil, err
	}
	if held != "" {
		return []TopicOpResult{{Topic: u.Topic, Op: kbwire.TopicOpNewGroup, Index: index, Outcome: kbwire.TopicOpSkipped,
			Reason: kbwire.TopicOpNotEmpty, Detail: held}}, nil
	}
	if err := os.RemoveAll(e.Store.path(KindTopic, t.Slug)); err != nil {
		return nil, err
	}
	if err := e.Store.publishPrivateSummary(KindTopic, t.Slug); err != nil {
		return nil, err
	}
	e.unindex(KindTopic, []string{t.Slug})
	e.Store.SearchIndexPurge() // what is taken away leaves the search index at its next update (as forgetting does)
	e.Store.bumpCountsVersion()
	e.Store.notify(KindTopic, t.Slug, "metadata")
	return []TopicOpResult{{Topic: u.Topic, Op: kbwire.TopicOpNewGroup, Index: index, Outcome: kbwire.TopicOpUndone}}, nil
}

// dropHalfMadeGroup removes what a stop left of group slug's making before it became a topic (points.json and summary.md
// are written before meta.json): a directory with no meta.json. A directory that is a topic is not touched.
func (e *Engine) dropHalfMadeGroup(slug string) error {
	dir := e.Store.path(KindTopic, slug)
	if !pathExists(dir) || pathExists(e.Store.entityPath(KindTopic, slug)) {
		return nil
	}
	return os.RemoveAll(dir)
}

// finishGroup makes group u of a confirmation a stop left, when it is not made yet, from the group the batch records
// for it (finishInflight): the user said yes, so it is made unless the topic that took its slug or name since stands
// in the way. It returns what it left, and why. Callers hold applyMu and topicMu.
func (e *Engine) finishGroup(u topicUndo, g TopicGroup, call organizeCall) ([]string, error) {
	s := e.Store
	switch t, ok := s.Topic(u.Topic); {
	case ok && t.Created.UTC().Equal(u.Created): // made already
		return nil, nil
	case ok:
		return []string{"left group " + u.Topic + ": another topic has its slug since"}, nil
	}
	g = cleanGroup(g)
	if t := nameTaken(s.Topics(), g.Name, u.Topic); t != nil {
		return []string{"left group " + u.Topic + ": " + t.Slug + " has its name since"}, nil
	}
	return nil, e.createGroup(groupTopic(u.Topic, g, u.Created, call), call)
}

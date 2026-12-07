package extension

import (
	"cmp"
	"slices"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

// webBundleLineage keeps the identity of each sealed page across manager
// restarts and changes to the rest of the package.
type webBundleLineage struct {
	InstallID extwire.WebBundleInstallID      `json:"install_id,omitempty"`
	Pages     map[string]webBundlePageLineage `json:"pages,omitempty"`
}

type webBundlePageLineage struct {
	Revision    string                   `json:"revision"`
	PriorDigest extwire.PageDigest       `json:"prior_digest,omitempty"`
	Diff        []extwire.PageFileChange `json:"diff"`
	Actions     extwire.PageActionDiff   `json:"actions,omitzero"`
}

func nextWebBundleLineage(prior *Extension, signedBy string, sealed webBundleSnapshots) webBundleLineage {
	var next webBundleLineage
	if prior != nil && (len(prior.webBundles) != 0 || prior.Record.WebBundleLineage.InstallID != "") {
		next.InstallID = prior.webBundleInstallID()
	}
	if len(sealed) == 0 {
		return next
	}
	if next.InstallID == "" {
		next.InstallID = extwire.WebBundleInstallID(newID())
	}
	next.Pages = make(map[string]webBundlePageLineage, len(sealed))
	for id, after := range sealed {
		var before *WebBundleSnapshot
		if prior != nil {
			before = prior.WebBundleSnapshot(id)
		}
		if before != nil && before.Digest() == after.Digest() && prior.Record.MarketKey == signedBy {
			next.Pages[id] = prior.webBundlePageLineage(id, before)
			continue
		}
		next.Pages[id] = describeWebBundleChange(newID(), before, after)
	}
	return next
}

func (p *Extension) webBundleInstallID() extwire.WebBundleInstallID {
	// Packages installed before review used the registry's installed_at lineage.
	return cmp.Or(p.Record.WebBundleLineage.InstallID, extwire.WebBundleInstallID(p.Record.InstalledAt.UTC().Truncate(time.Microsecond).Format(time.RFC3339Nano)))
}

func (p *Extension) webBundlePageLineage(id string, snapshot *WebBundleSnapshot) webBundlePageLineage {
	if since, ok := p.Record.WebBundleLineage.Pages[id]; ok {
		return since
	}
	return describeWebBundleChange("", nil, snapshot)
}

func describeWebBundleChange(revision string, before, after *WebBundleSnapshot) webBundlePageLineage {
	diff := diffWebBundles(before, after)
	out := make([]extwire.PageFileChange, 0, len(diff.Added)+len(diff.Modified)+len(diff.Removed))
	for _, f := range diff.Added {
		out = append(out, extwire.PageFileChange{Path: f.Path, After: extwire.PageDigest(f.Sha256)})
	}
	for _, f := range diff.Modified {
		out = append(out, extwire.PageFileChange{Path: f.After.Path, Before: extwire.PageDigest(f.Before.Sha256), After: extwire.PageDigest(f.After.Sha256)})
	}
	for _, f := range diff.Removed {
		out = append(out, extwire.PageFileChange{Path: f.Path, Before: extwire.PageDigest(f.Sha256)})
	}
	lineage := webBundlePageLineage{Revision: revision, Diff: out, Actions: extwire.PageActionDiff{
		Added: diff.AddedActions, Removed: diff.RemovedActions,
	}}
	if before != nil {
		lineage.PriorDigest = extwire.PageDigest(before.Digest())
	}
	return lineage
}

// WithWebBundleExtension keeps package replacement and owner decisions in
// order. The callback receives the verified state for the exact public ID.
func (r *Registry) WithWebBundleExtension(id string, use func(*Extension) error) error {
	unlock, err := r.beginOperation()
	if err != nil {
		return err
	}
	defer unlock()
	p := r.Snapshot(id)
	if p != nil && p.Record.ID != id {
		p = nil
	}
	return use(p)
}

// WebBundleReviewSnapshot projects the package verifier's sealed data for the
// Hub to bind to its enrolled owner. It never reopens bundle files.
func (p *Extension) WebBundleReviewSnapshot(manager, page string) *extwire.PageSnapshot {
	s := p.ReviewableWebBundle(page)
	if s == nil {
		return nil
	}
	lineage := p.webBundlePageLineage(page, s)
	out := &extwire.PageSnapshot{
		Identity: extwire.PageSnapshotIdentity{PageSnapshotRef: extwire.PageSnapshotRef{
			Manager: manager, ExtensionID: wireids.ExtensionID(p.Record.ID), PageID: extwire.WebBundlePageID(page),
		}, InstallID: p.webBundleInstallID()},
		SourceRevision: lineage.Revision, Digest: extwire.PageDigest(s.Digest()), Tier: extwire.WebBundleTier(s.Tier()),
		PriorDigest: lineage.PriorDigest,
		Entry:       s.Entry(), BackendArtifactDigest: extwire.PageDigest(s.backend), UpgradeDiff: lineage.Diff, UpgradeActions: lineage.Actions,
		Publisher: MarketKeyID(p.Record.MarketKey), Permissions: webBundleReviewPermissions(p.Record.Granted),
		ActionContract: extwire.NewPageActionContract(s.contract.AllowedActions).WithMetadata(s.contract.ActionMetadata),
	}
	out.Files = make([]extwire.PageSnapshotFile, 0, len(s.contract.Files))
	var bytes int64
	for _, f := range s.contract.Files {
		bytes += f.Bytes
		out.Files = append(out.Files, extwire.PageSnapshotFile{Path: f.Path, SHA256: extwire.PageDigest(f.Sha256), Bytes: int(f.Bytes)})
	}
	out.StaticScanSummary.Findings = make([]string, 0, len(s.scan.Findings))
	for _, finding := range s.scan.Findings {
		out.StaticScanSummary.Findings = append(out.StaticScanSummary.Findings, finding.Kind+" ("+finding.Path+")")
	}
	out.EvidenceTooLarge = bytes > extwire.WebBundleReviewEvidenceLimit
	if !out.EvidenceTooLarge {
		out.Contents = make(map[string][]byte, len(s.data))
		for i, f := range s.contract.Files {
			out.Contents[f.Path] = []byte(s.data[i])
		}
	}
	return out
}

func webBundleReviewPermissions(p Permissions) *wire.Permissions {
	out := &wire.Permissions{
		Network: slices.Clone(p.Network), Hub: slices.Clone(p.Hub), HubAPI: p.HubAPI,
		LauncherKeys: p.LauncherKeys, GhLogin: p.GhLogin, UsageGateways: p.UsageGateways, AgentRuntimes: p.AgentRuntimes,
		ErrorReports: p.ErrorReports, RoutineFacts: p.RoutineFacts, MeetingAudio: p.MeetingAudio, AuthRelay: p.AuthRelay,
	}
	if p.Browser != nil {
		out.Browser = &wire.BrowserPermission{Sites: slices.Clone(p.Browser.Sites)}
	}
	if p.Storage != nil {
		storage := wire.StoragePermission(*p.Storage)
		storage.Keys = slices.Clone(storage.Keys)
		storage.Patterns = slices.Clone(storage.Patterns)
		out.Storage = &storage
	}
	return out
}

func (p *Extension) ReviewableWebBundle(page string) *WebBundleSnapshot {
	if p == nil || !p.Record.Enabled || slices.Contains(p.Record.DisabledContributions, ContributionKey("ui", page)) {
		return nil
	}
	return p.verifiedWebBundle(page)
}

func (p *Extension) verifiedWebBundle(page string) *WebBundleSnapshot {
	if p.Problem != "" {
		return nil
	}
	s := p.WebBundleSnapshot(page)
	if s != nil && s.backend != "" && p.Record.Remote != nil {
		// An attached process has no verified backend artifact.
		return nil
	}
	return s
}

// WebBundleInstallation lists the package's sealed versions without loading
// evidence for a review or establishing authority for any owner.
func (p *Extension) WebBundleInstallation(id string) extwire.WebBundleInstallation {
	out := extwire.WebBundleInstallation{ExtensionID: wireids.ExtensionID(id)}
	if p == nil {
		return out
	}
	out.InstallID = p.webBundleInstallID()
	out.Pages = make(map[extwire.WebBundlePageID]extwire.WebBundleSourceVersion, len(p.webBundles))
	for page := range p.webBundles {
		if s := p.verifiedWebBundle(page); s != nil {
			out.Pages[extwire.WebBundlePageID(page)] = extwire.WebBundleSourceVersion{
				Digest: extwire.PageDigest(s.Digest()), Revision: p.Record.WebBundleLineage.Pages[page].Revision,
			}
		}
	}
	return out
}

// MatchesWebBundle verifies that a job or use still addresses the installed
// activation, including when rollback returns to the same bytes.
func (p *Extension) MatchesWebBundle(id extwire.PageSnapshotIdentity, digest extwire.PageDigest, revision string) bool {
	page := string(id.PageID)
	s := p.ReviewableWebBundle(page)
	return s != nil && string(id.ExtensionID) == p.Record.ID && id.InstallID == p.webBundleInstallID() &&
		p.Record.WebBundleLineage.Pages[page].Revision == revision && extwire.BoundWebBundleDigest(id, extwire.PageDigest(s.Digest())) == digest
}

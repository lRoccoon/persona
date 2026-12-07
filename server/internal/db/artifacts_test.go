package db

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

func artifactRandID(prefix string) string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return prefix + hex.EncodeToString(b[:])
}

func TestArtifactsSchemaAndOwnerAdmission(t *testing.T) {
	d := open(t)
	ctx := context.Background()

	// Ensure hub migrations remain strictly expand-only.
	violations, err := CheckEmbeddedMigrations(HubSet)
	if err != nil {
		t.Fatalf("CheckEmbeddedMigrations: %v", err)
	}
	if len(violations) > 0 {
		t.Fatalf("unexpected migration contract violations: %v", violations)
	}

	issuer := "hub-" + artifactRandID("")
	makeCred := func(role, kind, machineID string) (string, string) {
		t.Helper()
		id := artifactRandID("dev_")
		hash := artifactRandID("tokhash_")
		dt := DeviceToken{
			ID:        id,
			Name:      "test-" + kind,
			Kind:      kind,
			Role:      role,
			MachineID: machineID,
		}
		if err := d.CreateDeviceToken(ctx, dt, hash); err != nil {
			t.Fatalf("CreateDeviceToken(%s/%s): %v", role, kind, err)
		}
		return id, hash
	}

	// Single-user hub (no owner_subjects for this issuer):
	// interactive human device is admitted as "hub:<issuer>".
	webID, webHash := makeCred("full", "web", "")
	caller, err := d.AdmitArtifactHumanOwner(ctx, issuer, webID, webHash)
	if err != nil {
		t.Fatalf("single-user web device admitted: %v", err)
	}
	if caller.OwnerSubject != "hub:"+issuer {
		t.Fatalf("single-user subject = %q, want %q", caller.OwnerSubject, "hub:"+issuer)
	}

	// Single-user hub MUST refuse non-interactive/machine/manager/master/restricted credentials.
	for _, tc := range []struct {
		name, role, kind, machine string
	}{
		{"node_link_role", "link", "link", "box-1"},
		{"node_link_full_role", "full", "link", "box-1"},
		{"node_machine_bound_web", "full", "web", "box-1"},
		{"manager_kind", "full", "manager", ""},
		{"assistant_kind", "full", "assistant", ""},
		{"node_kind", "full", "node", ""},
		{"extension_kind", "full", "extension", ""},
		{"peer_kind", "full", "peer", ""},
		{"pair_kind", "full", "pair", ""},
		{"master_kind", "full", "master", ""},
		{"readonly_role", "readonly", "readonly", ""},
		{"answer_role", "answer", "watch", ""},
		{"scoped_role", "scoped", "web", ""},
	} {
		id, hash := makeCred(tc.role, tc.kind, tc.machine)
		if _, err := d.AdmitArtifactHumanOwner(ctx, issuer, id, hash); !errors.Is(err, ErrOwnerAdmission) {
			t.Errorf("single-user hub admitted %s (role=%s kind=%s machine=%s): got err=%v, want ErrOwnerAdmission",
				tc.name, tc.role, tc.kind, tc.machine, err)
		}
	}
	// Empty credential ID (raw hub master token) must also be refused.
	if _, err := d.AdmitArtifactHumanOwner(ctx, issuer, "", ""); !errors.Is(err, ErrOwnerAdmission) {
		t.Fatalf("single-user hub admitted raw master token: got %v, want ErrOwnerAdmission", err)
	}

	// Enrolling an owner switches this issuer to strict registered-owner isolation.
	subA, err := d.CreateOwnerSubject(ctx, issuer, "Owner A", "admin-1", "test")
	if err != nil {
		t.Fatalf("CreateOwnerSubject A: %v", err)
	}
	subB, err := d.CreateOwnerSubject(ctx, issuer, "Owner B", "admin-1", "test")
	if err != nil {
		t.Fatalf("CreateOwnerSubject B: %v", err)
	}
	// Previously admitted single-user web device is now refused until enrolled.
	if _, err := d.AdmitArtifactHumanOwner(ctx, issuer, webID, webHash); !errors.Is(err, ErrOwnerAdmission) {
		t.Fatalf("unenrolled device on registered hub: got %v, want ErrOwnerAdmission", err)
	}
	if _, err := d.EnrollOwner(ctx, issuer, webID, subA.Subject, "admin-1", "enroll A", 0); err != nil {
		t.Fatalf("EnrollOwner A: %v", err)
	}
	callerA, err := d.AdmitArtifactHumanOwner(ctx, issuer, webID, webHash)
	if err != nil || callerA.OwnerSubject != subA.Subject {
		t.Fatalf("enrolled owner A: caller=%+v err=%v", callerA, err)
	}
	// Revoking the device immediately revokes admission.
	if ok, err := d.RevokeDeviceToken(ctx, webID); err != nil || !ok {
		t.Fatalf("RevokeDeviceToken: ok=%v err=%v", ok, err)
	}
	if _, err := d.AdmitArtifactHumanOwner(ctx, issuer, webID, webHash); !errors.Is(err, ErrOwnerAdmission) {
		t.Fatalf("revoked device admitted: got %v, want ErrOwnerAdmission", err)
	}
	_ = subB
}

func TestArtifactsLifecycleAutoUpdateAndQuotas(t *testing.T) {
	d := open(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	issuer := "hub-" + artifactRandID("")

	// Blob dedup + quota counting.
	sha1 := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	sha2 := "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	if err := d.UpsertArtifactBlob(ctx, sha1, 1024, now); err != nil {
		t.Fatalf("UpsertArtifactBlob 1: %v", err)
	}
	if err := d.UpsertArtifactBlob(ctx, sha1, 1024, now); err != nil {
		t.Fatalf("UpsertArtifactBlob dup: %v", err)
	}
	if err := d.UpsertArtifactBlob(ctx, sha2, 2048, now); err != nil {
		t.Fatalf("UpsertArtifactBlob 2: %v", err)
	}
	has, err := d.HasArtifactBlobs(ctx, []string{sha1, sha2, "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"})
	if err != nil {
		t.Fatalf("HasArtifactBlobs: %v", err)
	}
	if !has[sha1] || !has[sha2] || len(has) != 2 {
		t.Fatalf("HasArtifactBlobs = %v, want {sha1, sha2}", has)
	}

	// Create draft for owner A.
	manifest1 := []byte(`[{"path":"index.html","sha256":"` + sha1 + `","size_bytes":1024,"content_type":"text/html; charset=utf-8"}]`)
	draft, err := d.CreateArtifactDraft(ctx, ArtifactDraftInput{
		DraftID:             artifactRandID("drf_"),
		Issuer:              issuer,
		OwnerSubject:        "owner-a",
		SourceKind:          "assistant_tool",
		SourceManager:       "assistant",
		SourceMachine:       "mac-1",
		SourceConversation:  "conv-1",
		AllowAutoUpdateOpt:  true,
		Title:               "Demo Report",
		Summary:             "Interactive report",
		NetworkLevel:        "standard",
		AllowDownloads:      false,
		EntryPath:           "index.html",
		ManifestJSON:        manifest1,
		ContentSHA256:       "digest-v1",
		TotalBytes:          1024,
		FileCount:           1,
		WarningsJSON:        []byte(`[]`),
		SuggestedExpiryDays: 7,
		ExpiresAt:           now.Add(7 * 24 * time.Hour),
		Now:                 now,
	}, 20)
	if err != nil {
		t.Fatalf("CreateArtifactDraft: %v", err)
	}

	// Publishing with mismatched content_sha256 or stale revision must fail with ErrArtifactDraftChanged.
	if _, err := d.PublishArtifactDraft(ctx, ArtifactPublishInput{
		DraftID:          draft.DraftID,
		Issuer:           issuer,
		OwnerSubject:     "owner-a",
		ExpectedRevision: draft.Revision,
		ContentSHA256:    "wrong-digest",
		TokenHash:        artifactRandID("th_"),
		TokenSealed:      "sealed-1",
		ExpiresAt:        artifactPtrTime(now.Add(7 * 24 * time.Hour)),
		AutoUpdate:       true,
		MaxActivePerUser: 100,
		MaxVersions:      20,
		Now:              now,
	}); !errors.Is(err, ErrArtifactDraftChanged) {
		t.Fatalf("publish wrong digest = %v, want ErrArtifactDraftChanged", err)
	}

	// Cross-owner publish must fail with ErrArtifactNotFound.
	if _, err := d.PublishArtifactDraft(ctx, ArtifactPublishInput{
		DraftID:          draft.DraftID,
		Issuer:           issuer,
		OwnerSubject:     "owner-b",
		ExpectedRevision: draft.Revision,
		ContentSHA256:    "digest-v1",
		TokenHash:        artifactRandID("th_"),
		TokenSealed:      "sealed-1",
		ExpiresAt:        artifactPtrTime(now.Add(7 * 24 * time.Hour)),
		MaxActivePerUser: 100,
		MaxVersions:      20,
		Now:              now,
	}); !errors.Is(err, ErrArtifactNotFound) {
		t.Fatalf("cross-owner publish = %v, want ErrArtifactNotFound", err)
	}

	// Valid publish with auto-update enabled for conv-1.
	tokHash1 := artifactRandID("th_")
	art, err := d.PublishArtifactDraft(ctx, ArtifactPublishInput{
		DraftID:          draft.DraftID,
		Issuer:           issuer,
		OwnerSubject:     "owner-a",
		ExpectedRevision: draft.Revision,
		ContentSHA256:    "digest-v1",
		TokenHash:        tokHash1,
		TokenSealed:      "sealed-1",
		ExpiresAt:        artifactPtrTime(now.Add(7 * 24 * time.Hour)),
		AutoUpdate:       true,
		ByActor:          "dev_1",
		MaxActivePerUser: 100,
		MaxVersions:      20,
		Now:              now,
	})
	if err != nil {
		t.Fatalf("PublishArtifactDraft: %v", err)
	}
	if art.CurrentVersion != 1 || !art.AutoUpdateEnabled || art.AutoUpdateConversation != "conv-1" {
		t.Fatalf("published artifact unexpected: %+v", art)
	}

	// Auto-update from ANOTHER conversation must be refused with ErrArtifactAutoUpdateBlocked.
	manifest2 := []byte(`[{"path":"index.html","sha256":"` + sha2 + `","size_bytes":2048,"content_type":"text/html; charset=utf-8"}]`)
	if _, err := d.AutoUpdateArtifact(ctx, ArtifactAutoUpdateInput{
		ArtifactID:     art.ArtifactID,
		Issuer:         issuer,
		OwnerSubject:   "owner-a",
		Manager:        "assistant",
		Machine:        "mac-1",
		Conversation:   "conv-other",
		Title:          "Demo Report",
		NetworkLevel:   "standard",
		AllowDownloads: false,
		EntryPath:      "index.html",
		ManifestJSON:   manifest2,
		ContentSHA256:  "digest-v2",
		TotalBytes:     2048,
		FileCount:      1,
		MaxVersions:    20,
		Now:            now.Add(time.Minute),
	}); !errors.Is(err, ErrArtifactAutoUpdateBlocked) {
		t.Fatalf("auto-update from other conv = %v, want ErrArtifactAutoUpdateBlocked", err)
	}

	// Auto-update escalating network (standard -> open) must be refused.
	if _, err := d.AutoUpdateArtifact(ctx, ArtifactAutoUpdateInput{
		ArtifactID:     art.ArtifactID,
		Issuer:         issuer,
		OwnerSubject:   "owner-a",
		Manager:        "assistant",
		Machine:        "mac-1",
		Conversation:   "conv-1",
		Title:          "Demo Report",
		NetworkLevel:   "open",
		AllowDownloads: false,
		EntryPath:      "index.html",
		ManifestJSON:   manifest2,
		ContentSHA256:  "digest-v2",
		TotalBytes:     2048,
		FileCount:      1,
		MaxVersions:    20,
		Now:            now.Add(time.Minute),
	}); !errors.Is(err, ErrArtifactAutoUpdateBlocked) {
		t.Fatalf("auto-update network escalation = %v, want ErrArtifactAutoUpdateBlocked", err)
	}

	// Auto-update escalating downloads (false -> true) must be refused.
	if _, err := d.AutoUpdateArtifact(ctx, ArtifactAutoUpdateInput{
		ArtifactID:     art.ArtifactID,
		Issuer:         issuer,
		OwnerSubject:   "owner-a",
		Manager:        "assistant",
		Machine:        "mac-1",
		Conversation:   "conv-1",
		Title:          "Demo Report",
		NetworkLevel:   "standard",
		AllowDownloads: true,
		EntryPath:      "index.html",
		ManifestJSON:   manifest2,
		ContentSHA256:  "digest-v2",
		TotalBytes:     2048,
		FileCount:      1,
		MaxVersions:    20,
		Now:            now.Add(time.Minute),
	}); !errors.Is(err, ErrArtifactAutoUpdateBlocked) {
		t.Fatalf("auto-update downloads escalation = %v, want ErrArtifactAutoUpdateBlocked", err)
	}

	// Eligible auto-update from same conv commits version 2 and keeps same token hash.
	updated, err := d.AutoUpdateArtifact(ctx, ArtifactAutoUpdateInput{
		ArtifactID:     art.ArtifactID,
		Issuer:         issuer,
		OwnerSubject:   "owner-a",
		Manager:        "assistant",
		Machine:        "mac-1",
		Conversation:   "conv-1",
		Title:          "Demo Report",
		NetworkLevel:   "standard",
		AllowDownloads: false,
		EntryPath:      "index.html",
		ManifestJSON:   manifest2,
		ContentSHA256:  "digest-v2",
		TotalBytes:     2048,
		FileCount:      1,
		Note:           "Updated chart",
		MaxVersions:    20,
		Now:            now.Add(2 * time.Minute),
	})
	if err != nil {
		t.Fatalf("AutoUpdateArtifact eligible: %v", err)
	}
	if updated.CurrentVersion != 2 || updated.TokenHash != tokHash1 {
		t.Fatalf("updated = %+v, want v2 same token", updated)
	}

	// Restore to version 1 creates version 3 and disables auto-update.
	restored, err := d.RestoreArtifactVersionForOwner(ctx, issuer, "owner-a", art.ArtifactID, 1, updated.Revision, "dev_1", 20, now.Add(3*time.Minute))
	if err != nil {
		t.Fatalf("RestoreArtifactVersionForOwner: %v", err)
	}
	if restored.CurrentVersion != 3 || restored.ContentSHA256 != "digest-v1" || restored.AutoUpdateEnabled {
		t.Fatalf("restored = %+v, want v3 digest-v1 auto_update=false", restored)
	}

	// Admin list must return tokenless rows; admin revoke marks revoked_by_kind='admin'.
	adminRows, err := d.AdminListArtifacts(ctx, issuer, 100)
	if err != nil || len(adminRows) != 1 || adminRows[0].ArtifactID != art.ArtifactID {
		t.Fatalf("AdminListArtifacts = %+v err=%v", adminRows, err)
	}
	if err := d.AdminRevokeArtifact(ctx, issuer, art.ArtifactID, "admin-hash", "policy violation", now.Add(4*time.Minute)); err != nil {
		t.Fatalf("AdminRevokeArtifact: %v", err)
	}
	afterRevoke, err := d.GetArtifactByTokenHash(ctx, tokHash1)
	if err != nil || afterRevoke.Status != "revoked" || afterRevoke.RevokedByKind != "admin" {
		t.Fatalf("after AdminRevoke: %+v err=%v", afterRevoke, err)
	}
}

func TestResolveArtifactManagerOwnerAutoBindAndIsolation(t *testing.T) {
	ctx := context.Background()

	// 1. Single-owner hub with only the built-in assistant manager auto-binds on resolution.
	d1 := open(t)
	issuer1 := "hub-art-auto-" + artifactRandID("")
	if err := d1.SaveBusIdentity(ctx, BusIdentity{ID: BuiltinAssistantManagerID, Role: "manager", Name: "Assistant"}, "hash-art-auto-1"); err != nil {
		t.Fatal(err)
	}
	// Before any owner subject exists, keeps single-user "hub:<issuer>" fallback.
	if got, err := d1.ResolveArtifactManagerOwner(ctx, issuer1, BuiltinAssistantManagerID); err != nil || got != artifactSingleUserPrefix+issuer1 {
		t.Fatalf("0-owner ResolveArtifactManagerOwner = (%q, %v), want %q", got, err, artifactSingleUserPrefix+issuer1)
	}
	sub1, err := d1.CreateOwnerSubject(ctx, issuer1, "Owner One", "admin-1", "create sole owner")
	if err != nil {
		t.Fatal(err)
	}
	resolved, err := d1.ResolveArtifactManagerOwner(ctx, issuer1, BuiltinAssistantManagerID)
	if err != nil || resolved != sub1.Subject {
		t.Fatalf("single-owner ResolveArtifactManagerOwner = (%q, %v), want %q", resolved, err, sub1.Subject)
	}
	audits, err := d1.ManagerOwnerBindingAudits(ctx, issuer1, BuiltinAssistantManagerID)
	if err != nil || len(audits) != 1 || audits[0].Administrator != ManagerBindingActorAuto {
		t.Fatalf("expected 1 system:auto audit row, got (%+v, %v)", audits, err)
	}
	// After explicit admin unbind, refuses without re-auto-binding.
	if _, err := d1.UnbindManagerOwner(ctx, issuer1, BuiltinAssistantManagerID, "admin-1", "unbind", 1); err != nil {
		t.Fatal(err)
	}
	if _, err := d1.ResolveArtifactManagerOwner(ctx, issuer1, BuiltinAssistantManagerID); !errors.Is(err, ErrOwnerAdmission) {
		t.Fatalf("after unbind ResolveArtifactManagerOwner err = %v, want ErrOwnerAdmission", err)
	}

	// 2. Multi-owner hub never auto-binds.
	d2 := open(t)
	issuer2 := "hub-art-multi-" + artifactRandID("")
	if err := d2.SaveBusIdentity(ctx, BusIdentity{ID: BuiltinAssistantManagerID, Role: "manager", Name: "Assistant"}, "hash-art-multi-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := d2.CreateOwnerSubject(ctx, issuer2, "Owner A", "admin-1", "A"); err != nil {
		t.Fatal(err)
	}
	if _, err := d2.CreateOwnerSubject(ctx, issuer2, "Owner B", "admin-1", "B"); err != nil {
		t.Fatal(err)
	}
	if _, err := d2.ResolveArtifactManagerOwner(ctx, issuer2, BuiltinAssistantManagerID); !errors.Is(err, ErrOwnerAdmission) {
		t.Fatalf("multi-owner ResolveArtifactManagerOwner err = %v, want ErrOwnerAdmission", err)
	}

	// 3. Multi-manager hub never auto-binds even with a single owner.
	d3 := open(t)
	issuer3 := "hub-art-mmgr-" + artifactRandID("")
	if err := d3.SaveBusIdentity(ctx, BusIdentity{ID: BuiltinAssistantManagerID, Role: "manager", Name: "Assistant"}, "hash-art-mm1"); err != nil {
		t.Fatal(err)
	}
	if err := d3.SaveBusIdentity(ctx, BusIdentity{ID: "m-extra", Role: "manager", Name: "Extra"}, "hash-art-mm2"); err != nil {
		t.Fatal(err)
	}
	if _, err := d3.CreateOwnerSubject(ctx, issuer3, "Owner Solo", "admin-1", "Solo"); err != nil {
		t.Fatal(err)
	}
	if _, err := d3.ResolveArtifactManagerOwner(ctx, issuer3, BuiltinAssistantManagerID); !errors.Is(err, ErrOwnerAdmission) {
		t.Fatalf("multi-manager ResolveArtifactManagerOwner err = %v, want ErrOwnerAdmission", err)
	}
}

func TestRevokeArtifactByAssistantScopingAndAudit(t *testing.T) {
	d := open(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	issuer := "hub-art-unpub-" + artifactRandID("")
	ownerA := "owner-a"
	ownerB := "owner-b"

	sha := "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
	if err := d.UpsertArtifactBlob(ctx, sha, 512, now); err != nil {
		t.Fatal(err)
	}
	manifest := []byte(`[{"path":"index.html","sha256":"` + sha + `","size_bytes":512,"content_type":"text/html"}]`)

	// 1. Assistant-published page from (assistant, mac-1, conv-1) WITHOUT auto-update enabled.
	draft1, err := d.CreateArtifactDraft(ctx, ArtifactDraftInput{
		Issuer: issuer, OwnerSubject: ownerA, SourceKind: "assistant_tool",
		SourceManager: BuiltinAssistantManagerID, SourceMachine: "mac-1", SourceConversation: "conv-1",
		Title: "Draft One", NetworkLevel: "standard", EntryPath: "index.html",
		ManifestJSON: manifest, ContentSHA256: "dig-1", TotalBytes: 512, FileCount: 1,
		ExpiresAt: now.Add(time.Hour), Now: now,
	}, 20)
	if err != nil {
		t.Fatal(err)
	}
	art1, err := d.PublishArtifactDraft(ctx, ArtifactPublishInput{
		DraftID: draft1.DraftID, Issuer: issuer, OwnerSubject: ownerA,
		ExpectedRevision: draft1.Revision, ContentSHA256: "dig-1",
		TokenHash: "tok-unpub-1", TokenSealed: "sealed-1",
		AutoUpdate: false, ByActor: "dev-1", MaxActivePerUser: 20, MaxVersions: 20, Now: now,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 2. Owner-uploaded page (never assistant-unpublishable).
	draftOwner, err := d.CreateArtifactDraft(ctx, ArtifactDraftInput{
		Issuer: issuer, OwnerSubject: ownerA, SourceKind: "owner_upload",
		Title: "Owner Upload", NetworkLevel: "standard", EntryPath: "index.html",
		ManifestJSON: manifest, ContentSHA256: "dig-owner", TotalBytes: 512, FileCount: 1,
		ExpiresAt: now.Add(time.Hour), Now: now,
	}, 20)
	if err != nil {
		t.Fatal(err)
	}
	artOwner, err := d.PublishArtifactDraft(ctx, ArtifactPublishInput{
		DraftID: draftOwner.DraftID, Issuer: issuer, OwnerSubject: ownerA,
		ExpectedRevision: draftOwner.Revision, ContentSHA256: "dig-owner",
		TokenHash: "tok-unpub-owner", TokenSealed: "sealed-owner",
		ByActor: "dev-1", MaxActivePerUser: 20, MaxVersions: 20, Now: now,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Originating conversation lookup returns art1's source even with auto_update=false.
	origins, err := d.ListArtifactOriginConversationsForOwner(ctx, issuer, ownerA)
	if err != nil || origins[art1.ArtifactID].SourceConversation != "conv-1" || origins[art1.ArtifactID].SourceManager != BuiltinAssistantManagerID {
		t.Fatalf("ListArtifactOriginConversationsForOwner = (%+v, %v)", origins, err)
	}

	// Wrong owner -> ErrArtifactNotFound (no cross-owner leak).
	if _, _, err := d.RevokeArtifactByAssistant(ctx, issuer, ownerB, BuiltinAssistantManagerID, "mac-1", "conv-1", art1.ArtifactID, "remove", now); !errors.Is(err, ErrArtifactNotFound) {
		t.Fatalf("wrong owner err = %v, want ErrArtifactNotFound", err)
	}
	// Wrong conversation -> ErrArtifactOriginMismatch.
	if _, _, err := d.RevokeArtifactByAssistant(ctx, issuer, ownerA, BuiltinAssistantManagerID, "mac-1", "conv-other", art1.ArtifactID, "remove", now); !errors.Is(err, ErrArtifactOriginMismatch) {
		t.Fatalf("wrong conv err = %v, want ErrArtifactOriginMismatch", err)
	}
	// Wrong manager -> ErrArtifactOriginMismatch.
	if _, _, err := d.RevokeArtifactByAssistant(ctx, issuer, ownerA, "m-other", "mac-1", "conv-1", art1.ArtifactID, "remove", now); !errors.Is(err, ErrArtifactOriginMismatch) {
		t.Fatalf("wrong manager err = %v, want ErrArtifactOriginMismatch", err)
	}
	// Owner-uploaded page -> ErrArtifactOriginMismatch.
	if _, _, err := d.RevokeArtifactByAssistant(ctx, issuer, ownerA, BuiltinAssistantManagerID, "mac-1", "conv-1", artOwner.ArtifactID, "remove", now); !errors.Is(err, ErrArtifactOriginMismatch) {
		t.Fatalf("owner_upload err = %v, want ErrArtifactOriginMismatch", err)
	}

	// Originating (manager, machine, conversation) succeeds and writes an audit row.
	revoked, revokedNow, err := d.RevokeArtifactByAssistant(ctx, issuer, ownerA, BuiltinAssistantManagerID, "mac-1", "conv-1", art1.ArtifactID, "Owner asked to take down", now.Add(time.Minute))
	if err != nil || !revokedNow || revoked.Status != "revoked" || revoked.RevokedByKind != "assistant" || revoked.RevokedReason != "Owner asked to take down" {
		t.Fatalf("RevokeArtifactByAssistant = (%+v, %v, %v)", revoked, revokedNow, err)
	}
	var auditCount int
	if err := d.pool.QueryRow(ctx, `SELECT COUNT(*) FROM published_artifact_audit WHERE issuer = $1 AND artifact_id = $2 AND action = 'assistant_revoke' AND administrator = $3`,
		issuer, art1.ArtifactID, "manager:"+BuiltinAssistantManagerID).Scan(&auditCount); err != nil || auditCount != 1 {
		t.Fatalf("assistant_revoke audit count = (%d, %v), want 1", auditCount, err)
	}

	// Repeat call is idempotent and does not write a second audit row.
	again, revokedAgain, err := d.RevokeArtifactByAssistant(ctx, issuer, ownerA, BuiltinAssistantManagerID, "mac-1", "conv-1", art1.ArtifactID, "second call", now.Add(2*time.Minute))
	if err != nil || revokedAgain || again.Status != "revoked" || again.RevokedByKind != "assistant" {
		t.Fatalf("repeat RevokeArtifactByAssistant = (%+v, %v, %v)", again, revokedAgain, err)
	}
	if err := d.pool.QueryRow(ctx, `SELECT COUNT(*) FROM published_artifact_audit WHERE issuer = $1 AND artifact_id = $2 AND action = 'assistant_revoke'`,
		issuer, art1.ArtifactID).Scan(&auditCount); err != nil || auditCount != 1 {
		t.Fatalf("audit count after repeat = (%d, %v), want 1", auditCount, err)
	}
}

func TestArtifactsPermanentDeleteSweepAuditAndConcurrency(t *testing.T) {
	d := open(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	issuer := "hub-" + artifactRandID("")

	// Exclusive blobs for art1 v1, art1 v2, and art1's pending update draft, plus a blob shared with art2.
	shaV1 := artifactRandID("") + artifactRandID("") + artifactRandID("") + artifactRandID("")
	shaV2 := artifactRandID("") + artifactRandID("") + artifactRandID("") + artifactRandID("")
	shaDraft := artifactRandID("") + artifactRandID("") + artifactRandID("") + artifactRandID("")
	shaShared := artifactRandID("") + artifactRandID("") + artifactRandID("") + artifactRandID("")
	for _, sha := range []string{shaV1, shaV2, shaDraft, shaShared} {
		if err := d.UpsertArtifactBlob(ctx, sha, 512, now); err != nil {
			t.Fatalf("UpsertArtifactBlob(%s): %v", sha, err)
		}
	}

	makeManifest := func(shas ...string) []byte {
		var parts []string
		for i, sha := range shas {
			name := "index.html"
			if i > 0 {
				name = "asset-" + itoa(i) + ".js"
			}
			parts = append(parts, `{"path":"`+name+`","sha256":"`+sha+`","size_bytes":512,"mime":"text/html; charset=utf-8"}`)
		}
		return []byte("[" + strings.Join(parts, ",") + "]")
	}

	// Publish art1 (v1 uses shaV1 + shaShared), then auto-update v2 (shaV2 + shaShared).
	dr1, err := d.CreateArtifactDraft(ctx, ArtifactDraftInput{
		DraftID:            artifactRandID("drf_"),
		Issuer:             issuer,
		OwnerSubject:       "owner-a",
		SourceKind:         "assistant_tool",
		SourceManager:      "assistant",
		SourceMachine:      "mac-1",
		SourceConversation: "conv-1",
		AllowAutoUpdateOpt: true,
		Title:              "Confidential Secret Page Title",
		Summary:            "Private summary",
		NetworkLevel:       "standard",
		EntryPath:          "index.html",
		ManifestJSON:       makeManifest(shaV1, shaShared),
		ContentSHA256:      "digest-1",
		TotalBytes:         1024,
		FileCount:          2,
		ExpiresAt:          now.Add(7 * 24 * time.Hour),
		Now:                now,
	}, 20)
	if err != nil {
		t.Fatalf("CreateArtifactDraft 1: %v", err)
	}
	tokHash1 := artifactRandID("th_")
	art1, err := d.PublishArtifactDraft(ctx, ArtifactPublishInput{
		DraftID:          dr1.DraftID,
		Issuer:           issuer,
		OwnerSubject:     "owner-a",
		ExpectedRevision: dr1.Revision,
		ContentSHA256:    "digest-1",
		TokenHash:        tokHash1,
		TokenSealed:      "sealed-art1",
		ExpiresAt:        artifactPtrTime(now.Add(7 * 24 * time.Hour)),
		AutoUpdate:       true,
		MaxActivePerUser: 100,
		MaxVersions:      20,
		Now:              now,
	})
	if err != nil {
		t.Fatalf("PublishArtifactDraft 1: %v", err)
	}
	art1, err = d.AutoUpdateArtifact(ctx, ArtifactAutoUpdateInput{
		ArtifactID:    art1.ArtifactID,
		Issuer:        issuer,
		OwnerSubject:  "owner-a",
		Manager:       "assistant",
		Machine:       "mac-1",
		Conversation:  "conv-1",
		Title:         "Confidential Secret Page Title",
		NetworkLevel:  "standard",
		EntryPath:     "index.html",
		ManifestJSON:  makeManifest(shaV2, shaShared),
		ContentSHA256: "digest-2",
		TotalBytes:    1024,
		FileCount:     2,
		MaxVersions:   20,
		Now:           now.Add(time.Minute),
	})
	if err != nil {
		t.Fatalf("AutoUpdateArtifact v2: %v", err)
	}

	// Publish art2 sharing shaShared so GC must preserve shaShared.
	dr2, err := d.CreateArtifactDraft(ctx, ArtifactDraftInput{
		DraftID:       artifactRandID("drf_"),
		Issuer:        issuer,
		OwnerSubject:  "owner-a",
		SourceKind:    "owner_upload",
		Title:         "Other Live Site",
		NetworkLevel:  "standard",
		EntryPath:     "index.html",
		ManifestJSON:  makeManifest(shaShared),
		ContentSHA256: "digest-other",
		TotalBytes:    512,
		FileCount:     1,
		ExpiresAt:     now.Add(7 * 24 * time.Hour),
		Now:           now,
	}, 20)
	if err != nil {
		t.Fatalf("CreateArtifactDraft 2: %v", err)
	}
	if _, err := d.PublishArtifactDraft(ctx, ArtifactPublishInput{
		DraftID:          dr2.DraftID,
		Issuer:           issuer,
		OwnerSubject:     "owner-a",
		ExpectedRevision: dr2.Revision,
		ContentSHA256:    "digest-other",
		TokenHash:        artifactRandID("th_"),
		TokenSealed:      "sealed-art2",
		ExpiresAt:        artifactPtrTime(now.Add(7 * 24 * time.Hour)),
		MaxActivePerUser: 100,
		MaxVersions:      20,
		Now:              now,
	}); err != nil {
		t.Fatalf("PublishArtifactDraft 2: %v", err)
	}

	// Create a pending update draft targeting art1 + preview tokens for both art1 and that draft.
	pendingTargetDraft, err := d.CreateArtifactDraft(ctx, ArtifactDraftInput{
		DraftID:          artifactRandID("drf_"),
		Issuer:           issuer,
		OwnerSubject:     "owner-a",
		SourceKind:       "assistant_tool",
		SourceManager:    "assistant",
		TargetArtifactID: art1.ArtifactID,
		Title:            "Pending Update",
		NetworkLevel:     "standard",
		EntryPath:        "index.html",
		ManifestJSON:     makeManifest(shaDraft),
		ContentSHA256:    "digest-draft",
		TotalBytes:       512,
		FileCount:        1,
		ExpiresAt:        now.Add(7 * 24 * time.Hour),
		Now:              now,
	}, 20)
	if err != nil {
		t.Fatalf("CreateArtifactDraft pending target: %v", err)
	}
	draftPrevHash := artifactRandID("prevd_")
	if err := d.CreateArtifactPreview(ctx, PublishedArtifactPreview{
		TokenHash:      draftPrevHash,
		Issuer:         issuer,
		OwnerSubject:   "owner-a",
		TargetKind:     "draft",
		TargetID:       pendingTargetDraft.DraftID,
		TargetRevision: pendingTargetDraft.Revision,
		ExpiresAt:      now.Add(time.Hour),
		CreatedAt:      now,
	}); err != nil {
		t.Fatalf("CreateArtifactPreview draft: %v", err)
	}

	// 1. Active artifact MUST be rejected with ErrArtifactNotRevoked (both owner & admin).
	if _, err := d.PermanentDeleteArtifactForOwner(ctx, issuer, "owner-a", art1.ArtifactID, art1.Revision, "", now.Add(2*time.Minute)); !errors.Is(err, ErrArtifactNotRevoked) {
		t.Fatalf("owner delete active = %v, want ErrArtifactNotRevoked", err)
	}
	if _, err := d.AdminPermanentDeleteArtifact(ctx, issuer, art1.ArtifactID, art1.Revision, "admin-1", "cleanup", now.Add(2*time.Minute)); !errors.Is(err, ErrArtifactNotRevoked) {
		t.Fatalf("admin delete active = %v, want ErrArtifactNotRevoked", err)
	}

	// 2. Revoke art1, then mint an artifact preview token on the revoked revision.
	art1, err = d.RevokeArtifactForOwner(ctx, issuer, "owner-a", art1.ArtifactID, art1.Revision, "", now.Add(3*time.Minute))
	if err != nil {
		t.Fatalf("RevokeArtifactForOwner: %v", err)
	}
	artPrevHash := artifactRandID("preva_")
	if err := d.CreateArtifactPreview(ctx, PublishedArtifactPreview{
		TokenHash:      artPrevHash,
		Issuer:         issuer,
		OwnerSubject:   "owner-a",
		TargetKind:     "artifact",
		TargetID:       art1.ArtifactID,
		TargetRevision: art1.Revision,
		ExpiresAt:      now.Add(time.Hour),
		CreatedAt:      now.Add(3 * time.Minute),
	}); err != nil {
		t.Fatalf("CreateArtifactPreview artifact: %v", err)
	}

	// While merely revoked, SweepArtifactGarbage MUST NOT reclaim shaV1 or shaV2 (versions still exist).
	sweptWhileRevoked, err := d.SweepArtifactGarbage(ctx, now.Add(2*time.Hour), now.Add(time.Hour))
	if err != nil {
		t.Fatalf("SweepArtifactGarbage while revoked: %v", err)
	}
	for _, sha := range sweptWhileRevoked {
		if sha == shaV1 || sha == shaV2 || sha == shaDraft || sha == shaShared {
			t.Fatalf("blob %s swept prematurely while artifact was only revoked", sha)
		}
	}

	// 3. Stale revision & wrong owner are rejected.
	if _, err := d.PermanentDeleteArtifactForOwner(ctx, issuer, "owner-a", art1.ArtifactID, art1.Revision-1, "", now.Add(4*time.Minute)); !errors.Is(err, ErrArtifactRevisionConflict) {
		t.Fatalf("stale revision delete = %v, want ErrArtifactRevisionConflict", err)
	}
	if _, err := d.PermanentDeleteArtifactForOwner(ctx, issuer, "owner-b", art1.ArtifactID, art1.Revision, "", now.Add(4*time.Minute)); !errors.Is(err, ErrArtifactNotFound) {
		t.Fatalf("wrong owner delete = %v, want ErrArtifactNotFound", err)
	}

	// 4. Permanent delete succeeds atomically.
	delAt := now.Add(5 * time.Minute)
	delRes, err := d.PermanentDeleteArtifactForOwner(ctx, issuer, "owner-a", art1.ArtifactID, art1.Revision, "", delAt)
	if err != nil {
		t.Fatalf("PermanentDeleteArtifactForOwner: %v", err)
	}
	if delRes.ArtifactID != art1.ArtifactID || delRes.AuditID <= 0 || len(delRes.RevokedDrafts) != 1 || delRes.RevokedDrafts[0].DraftID != pendingTargetDraft.DraftID {
		t.Fatalf("unexpected delete result: %+v", delRes)
	}

	// Artifact, all versions, and both preview tokens are completely gone.
	if _, err := d.GetArtifactForOwner(ctx, issuer, "owner-a", art1.ArtifactID); !errors.Is(err, ErrArtifactNotFound) {
		t.Fatalf("GetArtifactForOwner after delete = %v, want ErrArtifactNotFound", err)
	}
	if _, err := d.GetArtifactByTokenHash(ctx, tokHash1); !errors.Is(err, ErrArtifactNotFound) {
		t.Fatalf("GetArtifactByTokenHash after delete = %v, want ErrArtifactNotFound", err)
	}
	var verCount int
	if err := d.pool.QueryRow(ctx, `SELECT COUNT(*) FROM published_artifact_versions WHERE artifact_id = $1`, art1.ArtifactID).Scan(&verCount); err != nil || verCount != 0 {
		t.Fatalf("remaining versions = %d err=%v, want 0", verCount, err)
	}
	if _, _, _, _, ok, err := d.ResolveArtifactPreview(ctx, artPrevHash, delAt); err != nil || ok {
		t.Fatalf("artifact preview still resolved after delete: ok=%v err=%v", ok, err)
	}
	if _, _, _, _, ok, err := d.ResolveArtifactPreview(ctx, draftPrevHash, delAt); err != nil || ok {
		t.Fatalf("draft preview still resolved after delete: ok=%v err=%v", ok, err)
	}

	// Pending draft targeting art1 is withdrawn and cannot be published.
	afterDraft, err := d.GetArtifactDraftForOwner(ctx, issuer, "owner-a", pendingTargetDraft.DraftID)
	if err != nil || afterDraft.Status != "withdrawn" {
		t.Fatalf("pending draft after delete = %+v err=%v, want status=withdrawn", afterDraft, err)
	}
	if _, err := d.PublishArtifactDraft(ctx, ArtifactPublishInput{
		DraftID:          pendingTargetDraft.DraftID,
		Issuer:           issuer,
		OwnerSubject:     "owner-a",
		ExpectedRevision: pendingTargetDraft.Revision,
		ContentSHA256:    "digest-draft",
		TokenHash:        artifactRandID("th_"),
		TokenSealed:      "sealed-never",
		Now:              delAt,
	}); !errors.Is(err, ErrArtifactDraftChanged) {
		t.Fatalf("publishing withdrawn draft = %v, want ErrArtifactDraftChanged", err)
	}

	// Republishing or creating a new draft targeting the deleted artifact_id is impossible.
	if _, err := d.RepublishArtifactForOwner(ctx, issuer, "owner-a", art1.ArtifactID, art1.Revision, artifactRandID("th_"), "sealed-x", nil, "", 100, delAt); !errors.Is(err, ErrArtifactNotFound) {
		t.Fatalf("republish deleted artifact = %v, want ErrArtifactNotFound", err)
	}
	if _, err := d.CreateArtifactDraft(ctx, ArtifactDraftInput{
		DraftID:          artifactRandID("drf_"),
		Issuer:           issuer,
		OwnerSubject:     "owner-a",
		SourceKind:       "owner_upload",
		TargetArtifactID: art1.ArtifactID,
		Title:            "Attempt Recreate",
		NetworkLevel:     "standard",
		EntryPath:        "index.html",
		ManifestJSON:     makeManifest(shaShared),
		ContentSHA256:    "digest-x",
		TotalBytes:       512,
		FileCount:        1,
		ExpiresAt:        delAt.Add(time.Hour),
		Now:              delAt,
	}, 20); !errors.Is(err, ErrArtifactNotFound) {
		t.Fatalf("create draft targeting deleted artifact = %v, want ErrArtifactNotFound", err)
	}
	// Second permanent delete returns ErrArtifactNotFound.
	if _, err := d.PermanentDeleteArtifactForOwner(ctx, issuer, "owner-a", art1.ArtifactID, art1.Revision, "", delAt); !errors.Is(err, ErrArtifactNotFound) {
		t.Fatalf("second permanent delete = %v, want ErrArtifactNotFound", err)
	}

	// 5. Audit entry keeps only who, when, and artifact_id (no title/content/filenames/URLs).
	audits, err := d.ListArtifactAudit(ctx, issuer, art1.ArtifactID, 10)
	if err != nil || len(audits) != 1 {
		t.Fatalf("ListArtifactAudit = %+v err=%v", audits, err)
	}
	aud := audits[0]
	if aud.Action != "owner_permanent_delete" || aud.ArtifactID != art1.ArtifactID || aud.Administrator != "owner:owner-a" || aud.Reason != "" || !aud.CreatedAt.Equal(delAt) {
		t.Fatalf("unexpected audit entry: %+v", aud)
	}

	// 6. SweepArtifactGarbage now reclaims shaV1, shaV2, shaDraft while preserving shaShared!
	sweptAfter, err := d.SweepArtifactGarbage(ctx, now.Add(2*time.Hour), now.Add(time.Hour))
	if err != nil {
		t.Fatalf("SweepArtifactGarbage after delete: %v", err)
	}
	sweptSet := map[string]bool{}
	for _, sha := range sweptAfter {
		sweptSet[sha] = true
	}
	for _, wantSwept := range []string{shaV1, shaV2, shaDraft} {
		if !sweptSet[wantSwept] {
			t.Errorf("expected unreferenced blob %s to be reclaimed by sweep (swept=%v)", wantSwept, sweptAfter)
		}
	}
	if sweptSet[shaShared] {
		t.Errorf("shared blob %s must NOT be reclaimed while art2 references it", shaShared)
	}
	stillHas, err := d.HasArtifactBlobs(ctx, []string{shaV1, shaV2, shaDraft, shaShared})
	if err != nil {
		t.Fatalf("HasArtifactBlobs: %v", err)
	}
	if stillHas[shaV1] || stillHas[shaV2] || stillHas[shaDraft] || !stillHas[shaShared] {
		t.Fatalf("HasArtifactBlobs after sweep = %v, want only shaShared", stillHas)
	}

	// 7. Concurrent permanent-delete vs republish: exactly one succeeds, the other gets a conflict/not_found.
	dr3, err := d.CreateArtifactDraft(ctx, ArtifactDraftInput{
		DraftID:       artifactRandID("drf_"),
		Issuer:        issuer,
		OwnerSubject:  "owner-a",
		SourceKind:    "owner_upload",
		Title:         "Race Test Page",
		NetworkLevel:  "standard",
		EntryPath:     "index.html",
		ManifestJSON:  makeManifest(shaShared),
		ContentSHA256: "digest-race",
		TotalBytes:    512,
		FileCount:     1,
		ExpiresAt:     now.Add(24 * time.Hour),
		Now:           now,
	}, 20)
	if err != nil {
		t.Fatalf("CreateArtifactDraft race: %v", err)
	}
	raceArt, err := d.PublishArtifactDraft(ctx, ArtifactPublishInput{
		DraftID:          dr3.DraftID,
		Issuer:           issuer,
		OwnerSubject:     "owner-a",
		ExpectedRevision: dr3.Revision,
		ContentSHA256:    "digest-race",
		TokenHash:        artifactRandID("th_"),
		TokenSealed:      "sealed-race",
		MaxActivePerUser: 100,
		MaxVersions:      20,
		Now:              now,
	})
	if err != nil {
		t.Fatalf("PublishArtifactDraft race: %v", err)
	}
	raceArt, err = d.RevokeArtifactForOwner(ctx, issuer, "owner-a", raceArt.ArtifactID, raceArt.Revision, "", now.Add(time.Minute))
	if err != nil {
		t.Fatalf("RevokeArtifactForOwner race: %v", err)
	}

	var wg sync.WaitGroup
	start := make(chan struct{})
	var delErr, repubErr error
	wg.Add(2)
	go func() {
		defer wg.Done()
		<-start
		_, delErr = d.PermanentDeleteArtifactForOwner(ctx, issuer, "owner-a", raceArt.ArtifactID, raceArt.Revision, "", now.Add(2*time.Minute))
	}()
	go func() {
		defer wg.Done()
		<-start
		_, repubErr = d.RepublishArtifactForOwner(ctx, issuer, "owner-a", raceArt.ArtifactID, raceArt.Revision, artifactRandID("th_"), "sealed-race-2", nil, "", 100, now.Add(2*time.Minute))
	}()
	close(start)
	wg.Wait()

	if (delErr == nil) == (repubErr == nil) {
		t.Fatalf("concurrent delete vs republish: want exactly one winner, got delErr=%v repubErr=%v", delErr, repubErr)
	}
	if delErr == nil && !errors.Is(repubErr, ErrArtifactNotFound) {
		t.Fatalf("delete won, want repubErr=ErrArtifactNotFound, got %v", repubErr)
	}
	if repubErr == nil && !errors.Is(delErr, ErrArtifactRevisionConflict) {
		t.Fatalf("republish won, want delErr=ErrArtifactRevisionConflict, got %v", delErr)
	}
}

func TestArtifactsAgentSessionProvenanceAndAutoUpdateIsolation(t *testing.T) {
	d := open(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	issuer := "hub-agent-" + artifactRandID("")

	manifest1 := []byte(`[{"path":"index.html","sha256":"a1","size_bytes":100,"content_type":"text/html; charset=utf-8"}]`)
	manifest2 := []byte(`[{"path":"index.html","sha256":"a2","size_bytes":120,"content_type":"text/html; charset=utf-8"}]`)

	// Create an Agent-session draft carrying machine, session, display names, and to-do provenance.
	draft, err := d.CreateArtifactDraft(ctx, ArtifactDraftInput{
		DraftID:             artifactRandID("drf_"),
		Issuer:              issuer,
		OwnerSubject:        "owner-agent",
		SourceKind:          "agent_session",
		SourceManager:       "assistant",
		SourceMachine:       "laptop-1",
		SourceMachineName:   "Work Laptop",
		SourceConversation:  "agent-sess-1",
		SourceSessionTitle:  "Docs polish",
		SourceTodoID:        "todo_99",
		SourceTodoTitle:     "Refresh landing page",
		AllowAutoUpdateOpt:  true,
		Title:               "Agent Site",
		Summary:             "Built locally",
		NetworkLevel:        "standard",
		AllowDownloads:      false,
		EntryPath:           "index.html",
		ManifestJSON:        manifest1,
		ContentSHA256:       "ag-digest-v1",
		TotalBytes:          100,
		FileCount:           1,
		WarningsJSON:        []byte(`[]`),
		SuggestedExpiryDays: 7,
		ExpiresAt:           now.Add(24 * time.Hour),
		Now:                 now,
	}, 20)
	if err != nil {
		t.Fatalf("CreateArtifactDraft agent: %v", err)
	}
	if draft.SourceKind != "agent_session" || draft.SourceMachine != "laptop-1" || draft.SourceMachineName != "Work Laptop" ||
		draft.SourceConversation != "agent-sess-1" || draft.SourceSessionTitle != "Docs polish" ||
		draft.SourceTodoID != "todo_99" || draft.SourceTodoTitle != "Refresh landing page" {
		t.Fatalf("draft provenance mismatch: %+v", draft)
	}

	// Owner confirms publish with auto-update enabled for this exact Agent session.
	tokHash := artifactRandID("th_")
	art, err := d.PublishArtifactDraft(ctx, ArtifactPublishInput{
		DraftID:          draft.DraftID,
		Issuer:           issuer,
		OwnerSubject:     "owner-agent",
		ExpectedRevision: draft.Revision,
		ContentSHA256:    "ag-digest-v1",
		TokenHash:        tokHash,
		TokenSealed:      "sealed-ag",
		ExpiresAt:        artifactPtrTime(now.Add(7 * 24 * time.Hour)),
		AutoUpdate:       true,
		ByActor:          "dev_phone",
		MaxActivePerUser: 20,
		MaxVersions:      20,
		Now:              now,
	})
	if err != nil {
		t.Fatalf("PublishArtifactDraft agent: %v", err)
	}
	if art.SourceKind != "agent_session" || art.SourceMachine != "laptop-1" || art.SourceMachineName != "Work Laptop" ||
		art.SourceSession != "agent-sess-1" || art.SourceSessionTitle != "Docs polish" ||
		art.SourceTodoID != "todo_99" || art.SourceTodoTitle != "Refresh landing page" ||
		!art.AutoUpdateEnabled || art.AutoUpdateSourceKind != "agent_session" ||
		art.AutoUpdateMachine != "laptop-1" || art.AutoUpdateConversation != "agent-sess-1" {
		t.Fatalf("published artifact provenance/auto-update mismatch: %+v", art)
	}

	// Cross-kind isolation: assistant_tool with the same (machine, session) MUST NOT inherit Agent auto-update.
	if _, err := d.AutoUpdateArtifact(ctx, ArtifactAutoUpdateInput{
		ArtifactID: art.ArtifactID, Issuer: issuer, OwnerSubject: "owner-agent",
		SourceKind: "assistant_tool", Manager: "assistant", Machine: "laptop-1", Conversation: "agent-sess-1",
		Title: "Agent Site", NetworkLevel: "standard", EntryPath: "index.html",
		ManifestJSON: manifest2, ContentSHA256: "ag-digest-v2", TotalBytes: 120, FileCount: 1,
		MaxVersions: 20, Now: now.Add(time.Minute),
	}); !errors.Is(err, ErrArtifactAutoUpdateBlocked) {
		t.Fatalf("assistant_tool auto-update on agent_session artifact = %v, want ErrArtifactAutoUpdateBlocked", err)
	}

	// Cross-kind revoke isolation: RevokeArtifactByAssistant MUST NOT revoke an agent_session artifact.
	if _, _, err := d.RevokeArtifactByAssistant(ctx, issuer, "owner-agent", "assistant", "laptop-1", "agent-sess-1", art.ArtifactID, "try revoke", now.Add(time.Minute)); !errors.Is(err, ErrArtifactOriginMismatch) {
		t.Fatalf("RevokeArtifactByAssistant on agent_session artifact = %v, want ErrArtifactOriginMismatch", err)
	}

	// Another Agent session on the same machine MUST NOT auto-update.
	if _, err := d.AutoUpdateArtifact(ctx, ArtifactAutoUpdateInput{
		ArtifactID: art.ArtifactID, Issuer: issuer, OwnerSubject: "owner-agent",
		SourceKind: "agent_session", Manager: "assistant", Machine: "laptop-1", Conversation: "agent-sess-2",
		Title: "Agent Site", NetworkLevel: "standard", EntryPath: "index.html",
		ManifestJSON: manifest2, ContentSHA256: "ag-digest-v2", TotalBytes: 120, FileCount: 1,
		MaxVersions: 20, Now: now.Add(time.Minute),
	}); !errors.Is(err, ErrArtifactAutoUpdateBlocked) {
		t.Fatalf("different agent session auto-update = %v, want ErrArtifactAutoUpdateBlocked", err)
	}

	// Same Agent session on a different machine MUST NOT auto-update.
	if _, err := d.AutoUpdateArtifact(ctx, ArtifactAutoUpdateInput{
		ArtifactID: art.ArtifactID, Issuer: issuer, OwnerSubject: "owner-agent",
		SourceKind: "agent_session", Manager: "assistant", Machine: "laptop-2", Conversation: "agent-sess-1",
		Title: "Agent Site", NetworkLevel: "standard", EntryPath: "index.html",
		ManifestJSON: manifest2, ContentSHA256: "ag-digest-v2", TotalBytes: 120, FileCount: 1,
		MaxVersions: 20, Now: now.Add(time.Minute),
	}); !errors.Is(err, ErrArtifactAutoUpdateBlocked) {
		t.Fatalf("different machine auto-update = %v, want ErrArtifactAutoUpdateBlocked", err)
	}

	// Exact same (owner, manager, machine, agent_session, source_kind=agent_session) succeeds and writes by_kind='agent_auto'.
	updated, err := d.AutoUpdateArtifact(ctx, ArtifactAutoUpdateInput{
		ArtifactID: art.ArtifactID, Issuer: issuer, OwnerSubject: "owner-agent",
		SourceKind: "agent_session", Manager: "assistant", Machine: "laptop-1", Conversation: "agent-sess-1",
		Title: "Agent Site", NetworkLevel: "standard", EntryPath: "index.html",
		ManifestJSON: manifest2, ContentSHA256: "ag-digest-v2", TotalBytes: 120, FileCount: 1,
		Note: "Second build", MaxVersions: 20, Now: now.Add(2 * time.Minute),
	})
	if err != nil {
		t.Fatalf("AutoUpdateArtifact same agent session: %v", err)
	}
	if updated.CurrentVersion != 2 || updated.TokenHash != tokHash {
		t.Fatalf("updated = %+v, want v2 same token", updated)
	}
	versions, err := d.ListArtifactVersionsForOwner(ctx, issuer, "owner-agent", art.ArtifactID)
	if err != nil || len(versions) != 2 {
		t.Fatalf("ListArtifactVersionsForOwner = %+v err=%v", versions, err)
	}
	if versions[0].ByKind != "agent_auto" || versions[1].ByKind != "agent_confirmed" {
		t.Fatalf("version by_kind = [%q, %q], want [agent_auto, agent_confirmed]", versions[0].ByKind, versions[1].ByKind)
	}
}

func artifactPtrTime(t time.Time) *time.Time { return &t }

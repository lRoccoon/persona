package db

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"
)

func TestManagerOwnerBindingsCRUDAndAudit(t *testing.T) {
	d := open(t)
	ctx := context.Background()
	issuer := "synthetic-hub-authority"

	if err := d.SaveBusIdentity(ctx, BusIdentity{ID: "assistant", Role: "manager", Name: "Built-in assistant"}, "mgr-hash-1"); err != nil {
		t.Fatal(err)
	}
	if err := d.SaveBusIdentity(ctx, BusIdentity{ID: "mgr-2", Role: "manager", Name: "Second assistant"}, "mgr-hash-2"); err != nil {
		t.Fatal(err)
	}

	subA, err := d.CreateOwnerSubject(ctx, issuer, "Owner A", "admin-1", "Create owner A")
	if err != nil {
		t.Fatal(err)
	}
	subB, err := d.CreateOwnerSubject(ctx, issuer, "Owner B", "admin-1", "Create owner B")
	if err != nil {
		t.Fatal(err)
	}

	// Unbound manager returns nil binding and Verify returns false.
	got, err := d.ManagerOwnerBindingByID(ctx, issuer, "assistant")
	if err != nil || got != nil {
		t.Fatalf("unbound ManagerOwnerBindingByID = (%v, %v), want (nil, nil)", got, err)
	}
	if _, ok, err := d.VerifyManagerOwnerBinding(ctx, issuer, "assistant", subA.Subject); err != nil || ok {
		t.Fatalf("unbound VerifyManagerOwnerBinding = (%v, %v), want (false, nil)", ok, err)
	}

	// Missing reason or unknown manager fails.
	if _, err := d.BindManagerOwner(ctx, issuer, "assistant", subA.Subject, "admin-1", "  ", 0); !errors.Is(err, ErrEnrollmentConflict) {
		t.Fatalf("blank reason err = %v, want ErrEnrollmentConflict", err)
	}
	if _, err := d.BindManagerOwner(ctx, issuer, "unknown-mgr", subA.Subject, "admin-1", "bind", 0); err == nil {
		t.Fatal("expected unknown manager bind to fail")
	}

	// Initial bind succeeds at revision 1.
	b, err := d.BindManagerOwner(ctx, issuer, "assistant", subA.Subject, "admin-1", "Initial binding", 0)
	if err != nil {
		t.Fatal(err)
	}
	if b.ManagerID != "assistant" || b.Subject != subA.Subject || b.Revision != 1 || b.BoundBy != "admin-1" {
		t.Fatalf("unexpected initial binding: %+v", b)
	}
	if rev, ok, err := d.VerifyManagerOwnerBinding(ctx, issuer, "assistant", subA.Subject); err != nil || !ok || rev != 1 {
		t.Fatalf("VerifyManagerOwnerBinding A = (%d, %v, %v), want (1, true, nil)", rev, ok, err)
	}
	if _, ok, err := d.VerifyManagerOwnerBinding(ctx, issuer, "assistant", subB.Subject); err != nil || ok {
		t.Fatalf("VerifyManagerOwnerBinding B = (%v, %v), want (false, nil)", ok, err)
	}

	// Stale expected_revision conflicts.
	if _, err := d.BindManagerOwner(ctx, issuer, "assistant", subB.Subject, "admin-1", "Rebind stale", 0); !errors.Is(err, ErrEnrollmentConflict) {
		t.Fatalf("stale rebind err = %v, want ErrEnrollmentConflict", err)
	}

	// Confirming same subject is an audited no-op keeping revision 1.
	confirmed, err := d.BindManagerOwner(ctx, issuer, "assistant", subA.Subject, "admin-1", "Confirm binding", 1)
	if err != nil || confirmed.Revision != 1 || confirmed.Subject != subA.Subject {
		t.Fatalf("confirm binding = (%+v, %v)", confirmed, err)
	}

	// Rebinding to subB advances revision to 2 and live-switches verification.
	rebound, err := d.BindManagerOwner(ctx, issuer, "assistant", subB.Subject, "admin-2", "Transfer manager", 1)
	if err != nil || rebound.Revision != 2 || rebound.Subject != subB.Subject {
		t.Fatalf("rebound = (%+v, %v)", rebound, err)
	}
	if _, ok, err := d.VerifyManagerOwnerBinding(ctx, issuer, "assistant", subA.Subject); err != nil || ok {
		t.Fatalf("old owner A still verified after rebind: ok=%v err=%v", ok, err)
	}
	if rev, ok, err := d.VerifyManagerOwnerBinding(ctx, issuer, "assistant", subB.Subject); err != nil || !ok || rev != 2 {
		t.Fatalf("new owner B verify = (%d, %v, %v), want (2, true, nil)", rev, ok, err)
	}

	// List bindings returns current rows for issuer.
	list, err := d.ManagerOwnerBindings(ctx, issuer)
	if err != nil || len(list) != 1 || list[0].ManagerID != "assistant" || list[0].Subject != subB.Subject {
		t.Fatalf("ManagerOwnerBindings = (%+v, %v)", list, err)
	}

	// Unbind requires matching revision and removes binding + writes audit.
	if _, err := d.UnbindManagerOwner(ctx, issuer, "assistant", "admin-2", "Unbind stale", 1); !errors.Is(err, ErrEnrollmentConflict) {
		t.Fatalf("stale unbind err = %v, want ErrEnrollmentConflict", err)
	}
	if _, err := d.UnbindManagerOwner(ctx, issuer, "assistant", "admin-2", "Temporary unbind", 2); err != nil {
		t.Fatal(err)
	}
	if got, err := d.ManagerOwnerBindingByID(ctx, issuer, "assistant"); err != nil || got != nil {
		t.Fatalf("after unbind got (%v, %v), want (nil, nil)", got, err)
	}

	// Deleting a manager from bus_identities retires its owner binding automatically.
	if _, err := d.BindManagerOwner(ctx, issuer, "mgr-2", subA.Subject, "admin-1", "Bind mgr-2", 0); err != nil {
		t.Fatal(err)
	}
	if _, err := d.DeleteBusIdentity(ctx, "mgr-2"); err != nil {
		t.Fatal(err)
	}
	if got, err := d.ManagerOwnerBindingByID(ctx, issuer, "mgr-2"); err != nil || got != nil {
		t.Fatalf("deleted manager binding remained: (%v, %v)", got, err)
	}

	// Audit table captured every transition.
	audits, err := d.ManagerOwnerBindingAudits(ctx, issuer, "assistant")
	if err != nil {
		t.Fatal(err)
	}
	if len(audits) != 4 {
		t.Fatalf("assistant audit count = %d, want 4 (%+v)", len(audits), audits)
	}
	mgr2Audits, err := d.ManagerOwnerBindingAudits(ctx, issuer, "mgr-2")
	if err != nil || len(mgr2Audits) != 2 || mgr2Audits[0].Action != "manager_removed" {
		t.Fatalf("mgr-2 audits = (%+v, %v), want manager_removed latest", mgr2Audits, err)
	}
}

func TestOwnerSubjectActiveCredentialsAndManagerHandle(t *testing.T) {
	d := open(t)
	ctx := context.Background()
	issuer := "synthetic-hub-authority"

	if err := d.SaveBusIdentity(ctx, BusIdentity{ID: "assistant", Role: "manager", Name: "Assistant"}, "mgr-hash-handle"); err != nil {
		t.Fatal(err)
	}
	h1, err := d.EnsureManagerShareHandle(ctx, "assistant")
	if err != nil || len(h1) != 16 {
		t.Fatalf("EnsureManagerShareHandle = (%d bytes, %v)", len(h1), err)
	}
	h2, err := d.EnsureManagerShareHandle(ctx, "assistant")
	if err != nil || string(h1) != string(h2) {
		t.Fatalf("EnsureManagerShareHandle not idempotent: %x vs %x, err=%v", h1, h2, err)
	}
	if mgr, err := d.ShareManagerByHandle(ctx, h1); err != nil || mgr != "assistant" {
		t.Fatalf("ShareManagerByHandle = (%q, %v), want assistant", mgr, err)
	}

	subA, err := d.CreateOwnerSubject(ctx, issuer, "Owner A", "admin-1", "create A")
	if err != nil {
		t.Fatal(err)
	}
	subB, err := d.CreateOwnerSubject(ctx, issuer, "Owner B", "admin-1", "create B")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	for _, tc := range []struct {
		id, hash, subject string
		revoke            bool
	}{
		{"cred-a1", "hash-a1", subA.Subject, false},
		{"cred-a2", "hash-a2", subA.Subject, true},
		{"cred-b1", "hash-b1", subB.Subject, false},
	} {
		if err := d.CreateDeviceToken(ctx, DeviceToken{ID: tc.id, Name: tc.id, Kind: "phone", Role: "full", CreatedAt: now}, tc.hash); err != nil {
			t.Fatal(err)
		}
		if _, err := d.EnrollOwner(ctx, issuer, tc.id, tc.subject, "admin-1", "enroll", 0); err != nil {
			t.Fatal(err)
		}
		if tc.revoke {
			if _, err := d.WithdrawOwner(ctx, issuer, tc.id, "admin-1", "withdraw", 1); err != nil {
				t.Fatal(err)
			}
		}
	}

	credsA, err := d.OwnerSubjectActiveCredentials(ctx, issuer, subA.Subject)
	if err != nil {
		t.Fatal(err)
	}
	if len(credsA) != 1 || credsA[0] != "cred-a1" {
		t.Fatalf("OwnerSubjectActiveCredentials(A) = %v, want [cred-a1]", credsA)
	}
	credsB, err := d.OwnerSubjectActiveCredentials(ctx, issuer, subB.Subject)
	if err != nil || len(credsB) != 1 || credsB[0] != "cred-b1" {
		t.Fatalf("OwnerSubjectActiveCredentials(B) = %v, want [cred-b1]", credsB)
	}
}

func TestEnsureSingleOwnerBuiltinManagerBinding(t *testing.T) {
	ctx := context.Background()

	t.Run("auto-binds sole owner and built-in assistant, audits, stays idempotent, respects unbind", func(t *testing.T) {
		d := open(t)
		issuer := "synthetic-hub-autobind-1"
		if err := d.SaveBusIdentity(ctx, BusIdentity{ID: BuiltinAssistantManagerID, Role: "manager", Name: "Assistant"}, "mgr-hash-ab-1"); err != nil {
			t.Fatal(err)
		}

		// Zero owner subjects -> stays nil.
		if got, err := d.EnsureSingleOwnerBuiltinManagerBinding(ctx, issuer, BuiltinAssistantManagerID); err != nil || got != nil {
			t.Fatalf("0 owners: got=(%v, %v), want (nil, nil)", got, err)
		}

		subA, err := d.CreateOwnerSubject(ctx, issuer, "Owner A", "admin-1", "Create sole owner")
		if err != nil {
			t.Fatal(err)
		}

		// Single owner + built-in assistant -> auto-binds with system:auto audit row.
		b1, err := d.EnsureSingleOwnerBuiltinManagerBinding(ctx, issuer, BuiltinAssistantManagerID)
		if err != nil || b1 == nil {
			t.Fatalf("auto-bind: got=(%v, %v), want binding", b1, err)
		}
		if b1.ManagerID != BuiltinAssistantManagerID || b1.Subject != subA.Subject || b1.Revision != 1 || b1.BoundBy != ManagerBindingActorAuto {
			t.Fatalf("unexpected auto-binding: %+v", b1)
		}
		audits, err := d.ManagerOwnerBindingAudits(ctx, issuer, BuiltinAssistantManagerID)
		if err != nil || len(audits) != 1 {
			t.Fatalf("audits after auto-bind = (%+v, %v), want 1 entry", audits, err)
		}
		if audits[0].Action != ManagerBindingActionBound || audits[0].Administrator != ManagerBindingActorAuto || audits[0].Reason != ManagerBindingReasonAuto || audits[0].Subject != subA.Subject || audits[0].Revision != 1 {
			t.Fatalf("unexpected auto-bind audit row: %+v", audits[0])
		}

		// Idempotent: second call returns identical binding and adds no audit row.
		b2, err := d.EnsureSingleOwnerBuiltinManagerBinding(ctx, issuer, BuiltinAssistantManagerID)
		if err != nil || b2 == nil || b2.Subject != b1.Subject || b2.Revision != 1 || b2.BoundBy != ManagerBindingActorAuto {
			t.Fatalf("idempotent auto-bind = (%+v, %v)", b2, err)
		}
		audits, err = d.ManagerOwnerBindingAudits(ctx, issuer, BuiltinAssistantManagerID)
		if err != nil || len(audits) != 1 {
			t.Fatalf("audits after repeat call = %d (err=%v), want 1", len(audits), err)
		}

		// Admin confirming the same owner transitions bound_by from system:auto to the admin without bumping revision.
		confirmed, err := d.BindManagerOwner(ctx, issuer, BuiltinAssistantManagerID, subA.Subject, "admin-confirm", "Confirm automatic binding", 1)
		if err != nil || confirmed.Revision != 1 || confirmed.BoundBy != "admin-confirm" {
			t.Fatalf("admin confirm of auto-bound manager = (%+v, %v)", confirmed, err)
		}

		// Existing binding is never altered even if another owner is added and manager is rebound.
		subB, err := d.CreateOwnerSubject(ctx, issuer, "Owner B", "admin-1", "Create owner B")
		if err != nil {
			t.Fatal(err)
		}
		rebound, err := d.BindManagerOwner(ctx, issuer, BuiltinAssistantManagerID, subB.Subject, "admin-1", "Move to B", 1)
		if err != nil || rebound.Subject != subB.Subject || rebound.Revision != 2 {
			t.Fatalf("rebound = (%+v, %v)", rebound, err)
		}
		kept, err := d.EnsureSingleOwnerBuiltinManagerBinding(ctx, issuer, BuiltinAssistantManagerID)
		if err != nil || kept == nil || kept.Subject != subB.Subject || kept.Revision != 2 {
			t.Fatalf("existing binding changed: got=(%+v, %v), want subB rev 2", kept, err)
		}

		// Explicit admin unbind on a single-owner issuer prevents future auto-bind.
		dUnbind := open(t)
		issuerUnbind := "synthetic-hub-autobind-unbind"
		if err := dUnbind.SaveBusIdentity(ctx, BusIdentity{ID: BuiltinAssistantManagerID, Role: "manager", Name: "Assistant"}, "mgr-hash-ab-u"); err != nil {
			t.Fatal(err)
		}
		subU, err := dUnbind.CreateOwnerSubject(ctx, issuerUnbind, "Solo Owner", "admin-1", "Create solo owner")
		if err != nil {
			t.Fatal(err)
		}
		autoB, err := dUnbind.EnsureSingleOwnerBuiltinManagerBinding(ctx, issuerUnbind, BuiltinAssistantManagerID)
		if err != nil || autoB == nil || autoB.Subject != subU.Subject {
			t.Fatalf("initial auto-bind = (%+v, %v)", autoB, err)
		}
		if _, err := dUnbind.UnbindManagerOwner(ctx, issuerUnbind, BuiltinAssistantManagerID, "admin-1", "Disable assistant sharing", autoB.Revision); err != nil {
			t.Fatal(err)
		}
		afterUnbind, err := dUnbind.EnsureSingleOwnerBuiltinManagerBinding(ctx, issuerUnbind, BuiltinAssistantManagerID)
		if err != nil || afterUnbind != nil {
			t.Fatalf("auto-bind after explicit admin unbind = (%+v, %v), want (nil, nil)", afterUnbind, err)
		}
	})

	t.Run("multi-owner, multi-manager, and non-builtin manager never auto-bind", func(t *testing.T) {
		// 1. Multiple owner subjects with only built-in assistant.
		dMultiOwner := open(t)
		issuer1 := "synthetic-hub-multi-owner"
		if err := dMultiOwner.SaveBusIdentity(ctx, BusIdentity{ID: BuiltinAssistantManagerID, Role: "manager", Name: "Assistant"}, "mgr-hash-mo"); err != nil {
			t.Fatal(err)
		}
		if _, err := dMultiOwner.CreateOwnerSubject(ctx, issuer1, "Owner A", "admin-1", "A"); err != nil {
			t.Fatal(err)
		}
		if _, err := dMultiOwner.CreateOwnerSubject(ctx, issuer1, "Owner B", "admin-1", "B"); err != nil {
			t.Fatal(err)
		}
		if got, err := dMultiOwner.EnsureSingleOwnerBuiltinManagerBinding(ctx, issuer1, BuiltinAssistantManagerID); err != nil || got != nil {
			t.Fatalf("multi-owner auto-bind = (%+v, %v), want (nil, nil)", got, err)
		}

		// 2. Single owner subject with two registered managers.
		dMultiMgr := open(t)
		issuer2 := "synthetic-hub-multi-mgr"
		if err := dMultiMgr.SaveBusIdentity(ctx, BusIdentity{ID: BuiltinAssistantManagerID, Role: "manager", Name: "Assistant"}, "mgr-hash-mm1"); err != nil {
			t.Fatal(err)
		}
		if err := dMultiMgr.SaveBusIdentity(ctx, BusIdentity{ID: "m-second", Role: "manager", Name: "Second"}, "mgr-hash-mm2"); err != nil {
			t.Fatal(err)
		}
		if _, err := dMultiMgr.CreateOwnerSubject(ctx, issuer2, "Solo Owner", "admin-1", "Solo"); err != nil {
			t.Fatal(err)
		}
		if got, err := dMultiMgr.EnsureSingleOwnerBuiltinManagerBinding(ctx, issuer2, BuiltinAssistantManagerID); err != nil || got != nil {
			t.Fatalf("multi-manager auto-bind (assistant) = (%+v, %v), want (nil, nil)", got, err)
		}
		if got, err := dMultiMgr.EnsureSingleOwnerBuiltinManagerBinding(ctx, issuer2, "m-second"); err != nil || got != nil {
			t.Fatalf("multi-manager auto-bind (m-second) = (%+v, %v), want (nil, nil)", got, err)
		}

		// 3. Single owner subject with only a non-builtin manager.
		dCustomMgr := open(t)
		issuer3 := "synthetic-hub-custom-mgr"
		if err := dCustomMgr.SaveBusIdentity(ctx, BusIdentity{ID: "m-custom", Role: "manager", Name: "Custom"}, "mgr-hash-cm"); err != nil {
			t.Fatal(err)
		}
		if _, err := dCustomMgr.CreateOwnerSubject(ctx, issuer3, "Solo Owner", "admin-1", "Solo"); err != nil {
			t.Fatal(err)
		}
		if got, err := dCustomMgr.EnsureSingleOwnerBuiltinManagerBinding(ctx, issuer3, "m-custom"); err != nil || got != nil {
			t.Fatalf("custom sole manager auto-bind = (%+v, %v), want (nil, nil)", got, err)
		}
	})
}

func TestEnsureSingleOwnerBuiltinManagerBindingConcurrency(t *testing.T) {
	ctx := context.Background()

	t.Run("parallel auto-bind storm writes exactly one binding and one audit row", func(t *testing.T) {
		d := open(t)
		issuer := "synthetic-hub-storm"
		if err := d.SaveBusIdentity(ctx, BusIdentity{ID: BuiltinAssistantManagerID, Role: "manager", Name: "Assistant"}, "mgr-hash-storm"); err != nil {
			t.Fatal(err)
		}
		sub, err := d.CreateOwnerSubject(ctx, issuer, "Solo Owner", "admin-1", "Solo")
		if err != nil {
			t.Fatal(err)
		}

		const workers = 12
		start := make(chan struct{})
		errs := make(chan error, workers)
		var wg sync.WaitGroup
		for range workers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				b, err := d.EnsureSingleOwnerBuiltinManagerBinding(ctx, issuer, BuiltinAssistantManagerID)
				if err != nil {
					errs <- err
					return
				}
				if b == nil || b.Subject != sub.Subject || b.Revision != 1 {
					errs <- fmt.Errorf("unexpected binding: %+v", b)
				}
			}()
		}
		close(start)
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Fatal(err)
		}
		audits, err := d.ManagerOwnerBindingAudits(ctx, issuer, BuiltinAssistantManagerID)
		if err != nil || len(audits) != 1 || audits[0].Administrator != ManagerBindingActorAuto {
			t.Fatalf("storm audits = (%+v, %v), want exactly 1 system:auto audit", audits, err)
		}
	})

	t.Run("races cleanly against concurrent second owner creation", func(t *testing.T) {
		for trial := range 6 {
			d := open(t)
			issuer := fmt.Sprintf("synthetic-hub-race-owner-%d", trial)
			if err := d.SaveBusIdentity(ctx, BusIdentity{ID: BuiltinAssistantManagerID, Role: "manager", Name: "Assistant"}, fmt.Sprintf("mgr-hash-ro-%d", trial)); err != nil {
				t.Fatal(err)
			}
			subA, err := d.CreateOwnerSubject(ctx, issuer, "Owner A", "admin-1", "A")
			if err != nil {
				t.Fatal(err)
			}

			start := make(chan struct{})
			var (
				wg        sync.WaitGroup
				bindRes   *ManagerOwnerBinding
				bindErr   error
				subB      OwnerSubject
				createErr error
			)
			wg.Add(2)
			go func() {
				defer wg.Done()
				<-start
				bindRes, bindErr = d.EnsureSingleOwnerBuiltinManagerBinding(ctx, issuer, BuiltinAssistantManagerID)
			}()
			go func() {
				defer wg.Done()
				<-start
				subB, createErr = d.CreateOwnerSubject(ctx, issuer, "Owner B", "admin-1", "B")
			}()
			close(start)
			wg.Wait()
			if bindErr != nil {
				t.Fatalf("trial %d auto-bind err: %v", trial, bindErr)
			}
			if createErr != nil {
				t.Fatalf("trial %d create owner B err: %v", trial, createErr)
			}
			stored, err := d.ManagerOwnerBindingByID(ctx, issuer, BuiltinAssistantManagerID)
			if err != nil {
				t.Fatalf("trial %d read binding: %v", trial, err)
			}
			if bindRes == nil {
				if stored != nil {
					t.Fatalf("trial %d auto-bind returned nil but binding persisted: %+v", trial, stored)
				}
			} else {
				if bindRes.Subject != subA.Subject || bindRes.Subject == subB.Subject {
					t.Fatalf("trial %d bound wrong subject %q (subA=%q subB=%q)", trial, bindRes.Subject, subA.Subject, subB.Subject)
				}
				if stored == nil || stored.Subject != subA.Subject {
					t.Fatalf("trial %d stored binding mismatch: %+v", trial, stored)
				}
			}
		}
	})

	t.Run("races cleanly against concurrent second manager registration", func(t *testing.T) {
		for trial := range 6 {
			d := open(t)
			issuer := fmt.Sprintf("synthetic-hub-race-mgr-%d", trial)
			if err := d.SaveBusIdentity(ctx, BusIdentity{ID: BuiltinAssistantManagerID, Role: "manager", Name: "Assistant"}, fmt.Sprintf("mgr-hash-rm1-%d", trial)); err != nil {
				t.Fatal(err)
			}
			subA, err := d.CreateOwnerSubject(ctx, issuer, "Owner A", "admin-1", "A")
			if err != nil {
				t.Fatal(err)
			}

			start := make(chan struct{})
			var (
				wg      sync.WaitGroup
				bindRes *ManagerOwnerBinding
				bindErr error
				mgrErr  error
			)
			wg.Add(2)
			go func() {
				defer wg.Done()
				<-start
				bindRes, bindErr = d.EnsureSingleOwnerBuiltinManagerBinding(ctx, issuer, BuiltinAssistantManagerID)
			}()
			go func() {
				defer wg.Done()
				<-start
				mgrErr = d.SaveBusIdentity(ctx, BusIdentity{ID: "m-second", Role: "manager", Name: "Second"}, fmt.Sprintf("mgr-hash-rm2-%d", trial))
			}()
			close(start)
			wg.Wait()
			if bindErr != nil {
				t.Fatalf("trial %d auto-bind err: %v", trial, bindErr)
			}
			if mgrErr != nil {
				t.Fatalf("trial %d SaveBusIdentity err: %v", trial, mgrErr)
			}
			stored, err := d.ManagerOwnerBindingByID(ctx, issuer, BuiltinAssistantManagerID)
			if err != nil {
				t.Fatalf("trial %d read binding: %v", trial, err)
			}
			if bindRes == nil {
				if stored != nil {
					t.Fatalf("trial %d auto-bind returned nil but binding persisted: %+v", trial, stored)
				}
			} else if stored == nil || stored.Subject != subA.Subject {
				t.Fatalf("trial %d stored binding mismatch: %+v", trial, stored)
			}
		}
	})
}

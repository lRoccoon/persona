package contextbudget_test

import (
	"context"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/assistant/logicalhistory/contextbudget"
	"github.com/nwverse/persona/server/internal/assistant/memrecall"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func seedStandingSnapshot(t *testing.T, b *contextbudget.Book, machine, session, before, standing, after string) {
	t.Helper()
	res, _ := ask(t, b, machine, session, func(ctx context.Context) (any, bool, error) {
		contextbudget.AuthorizedWithStanding(ctx, func(rctx context.Context) string {
			return memrecall.ReportStanding(rctx, standing, false)
		})
		sec := memrecall.ReportStanding(ctx, standing, false)
		return assistantwire.ContextResult{Text: snapshotAt(time.Now().UTC(), before+"\n"+sec+"\n"+after)}, true, nil
	})
	if !strings.Contains(res.Text, standing) {
		t.Fatalf("seed snapshot missing standing:\n%s", res.Text)
	}
}

type synctestTB struct {
	rapid.TB
	t *testing.T
}

func (w synctestTB) Helper()                           { w.t.Helper() }
func (w synctestTB) Name() string                      { return w.t.Name() }
func (w synctestTB) Logf(format string, args ...any)   { w.t.Logf(format, args...) }
func (w synctestTB) Log(args ...any)                   { w.t.Log(args...) }
func (w synctestTB) Errorf(format string, args ...any) { w.t.Errorf(format, args...) }
func (w synctestTB) Error(args ...any)                 { w.t.Error(args...) }
func (w synctestTB) Fatalf(format string, args ...any) { w.t.Fatalf(format, args...) }
func (w synctestTB) Fatal(args ...any)                 { w.t.Fatal(args...) }
func (w synctestTB) FailNow()                          { w.t.FailNow() }
func (w synctestTB) Fail()                             { w.t.Fail() }
func (w synctestTB) Failed() bool                      { return w.t.Failed() }

type releaseSet struct {
	closed bool
	chans  []chan struct{}
}

func newReleaseSet() *releaseSet {
	return &releaseSet{}
}

func (r *releaseSet) channel() chan struct{} {
	ch := make(chan struct{})
	r.chans = append(r.chans, ch)
	return ch
}

func (r *releaseSet) closeAll() {
	if r.closed {
		return
	}
	r.closed = true
	for _, ch := range r.chans {
		close(ch)
	}
}

func TestStandInStripsStandingWhenLiveCheckTimesOut(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var b contextbudget.Book
		oldStanding := standingBlock("old rule alpha", "old rule beta")
		before, after := "- Tasks: keep before", "- Rules: keep after"
		seedStandingSnapshot(t, &b, "mac", "s1", before, oldStanding, after)
		rel := newReleaseSet()
		defer rel.closeAll()
		readRelease := rel.channel()
		resolverRelease := rel.channel()
		res, _ := ask(t, &b, "mac", "s1", func(ctx context.Context) (any, bool, error) {
			contextbudget.AuthorizedWithStanding(ctx, func(context.Context) string {
				<-resolverRelease
				return ""
			})
			<-readRelease
			return assistantwire.ContextResult{Text: snapshotAt(time.Now().UTC(), "- Tasks: late")}, true, nil
		})
		if want := snapshotAt(time.Now().UTC(), before+"\n"+after); res.Text != want {
			t.Fatalf("stand-in with timed out live check = %q, want %q", res.Text, want)
		}
		rel.closeAll()
		synctest.Wait()
	})
}

func TestStandInStripsStandingWithoutResolver(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var b contextbudget.Book
		oldStanding := standingBlock("no resolver rule one", "no resolver rule two")
		before, after := "- Tasks: keep before", "- Notes: keep after"
		seedStandingSnapshot(t, &b, "mac", "s1", before, oldStanding, after)
		rel := newReleaseSet()
		defer rel.closeAll()
		release := rel.channel()
		res, _ := ask(t, &b, "mac", "s1", func(ctx context.Context) (any, bool, error) {
			contextbudget.Authorized(ctx)
			<-release
			return assistantwire.ContextResult{Text: snapshotAt(time.Now().UTC(), "- Tasks: late")}, true, nil
		})
		if want := snapshotAt(time.Now().UTC(), before+"\n"+after); res.Text != want {
			t.Fatalf("stand-in without resolver = %q, want %q", res.Text, want)
		}
		rel.closeAll()
		synctest.Wait()
	})
}

func TestStandInStripsStandingOnUnconfirmedEmpty(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var b contextbudget.Book
		oldStanding := standingBlock("unconfirmed rule one", "unconfirmed rule two")
		before, after := "- Tasks: keep before", "- Rules: keep after"
		seedStandingSnapshot(t, &b, "mac", "s1", before, oldStanding, after)
		rel := newReleaseSet()
		defer rel.closeAll()
		release := rel.channel()
		res, _ := ask(t, &b, "mac", "s1", func(ctx context.Context) (any, bool, error) {
			contextbudget.AuthorizedWithStanding(ctx, func(rctx context.Context) string {
				return memrecall.ReportStanding(rctx, "", false)
			})
			<-release
			return assistantwire.ContextResult{Text: snapshotAt(time.Now().UTC(), "- Tasks: late")}, true, nil
		})
		if want := snapshotAt(time.Now().UTC(), before+"\n"+after); res.Text != want {
			t.Fatalf("stand-in with unconfirmed empty check = %q, want %q", res.Text, want)
		}
		rel.closeAll()
		synctest.Wait()
	})
}

func TestStandInStripsStandingWhenLiveSourceIsInvalidated(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var b contextbudget.Book
		const scope = "role=leader|scene=owner_leader|space=work|domain=work|projects=alpha|topics=?|lang=English|check=1"
		oldStanding := standingBlock("stale rule one", "stale rule two")
		siblingStanding := standingBlock("sibling rule one", "sibling rule two")
		before, after := "- Tasks: keep before", "- Rules: keep after"
		ask(t, &b, "mac", "s1", func(ctx context.Context) (any, bool, error) {
			contextbudget.AuthorizedWithStanding(ctx, func(rctx context.Context) string {
				return memrecall.ReportStandingScoped(rctx, oldStanding, scope, false)
			})
			sec := memrecall.ReportStandingScoped(ctx, oldStanding, scope, false)
			return assistantwire.ContextResult{Text: snapshotAt(time.Now().UTC(), before+"\n"+sec+"\n"+after)}, true, nil
		})
		ask(t, &b, "mac", "s2", func(ctx context.Context) (any, bool, error) {
			contextbudget.AuthorizedWithStanding(ctx, func(rctx context.Context) string {
				return memrecall.ReportStandingScoped(rctx, siblingStanding, scope, false)
			})
			sec := memrecall.ReportStandingScoped(ctx, siblingStanding, scope, false)
			return assistantwire.ContextResult{Text: snapshotAt(time.Now().UTC(), "- Tasks: sibling\n"+sec)}, true, nil
		})
		rel := newReleaseSet()
		defer rel.closeAll()
		release := rel.channel()
		res, _ := ask(t, &b, "mac", "s1", func(ctx context.Context) (any, bool, error) {
			contextbudget.AuthorizedWithStanding(ctx, func(rctx context.Context) string {
				return memrecall.ReportStandingScoped(rctx, "", scope, false)
			})
			<-release
			return assistantwire.ContextResult{Text: snapshotAt(time.Now().UTC(), "- Tasks: late")}, true, nil
		})
		if want := snapshotAt(time.Now().UTC(), before+"\n"+after); res.Text != want {
			t.Fatalf("stand-in with invalidated source = %q, want %q", res.Text, want)
		}
		if strings.Contains(res.Text, "sibling rule") || strings.Contains(res.Text, "stale rule") {
			t.Fatalf("stand-in emitted stale standing:\n%s", res.Text)
		}
		rel.closeAll()
		synctest.Wait()
	})
}

func TestStandInStripsStandingWhenLiveSourceIsConfirmedEmpty(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var b contextbudget.Book
		oldStanding := standingBlock("revoked rule one", "revoked rule two")
		before, after := "- Tasks: keep before", "- Rules: keep after"
		seedStandingSnapshot(t, &b, "mac", "s1", before, oldStanding, after)
		rel := newReleaseSet()
		defer rel.closeAll()
		release := rel.channel()
		res, _ := ask(t, &b, "mac", "s1", func(ctx context.Context) (any, bool, error) {
			contextbudget.AuthorizedWithStanding(ctx, func(rctx context.Context) string {
				return memrecall.ReportStanding(rctx, "", true)
			})
			<-release
			return assistantwire.ContextResult{Text: snapshotAt(time.Now().UTC(), "- Tasks: late")}, true, nil
		})
		if want := snapshotAt(time.Now().UTC(), before+"\n"+after); res.Text != want {
			t.Fatalf("stand-in with confirmed empty check = %q, want %q", res.Text, want)
		}
		rel.closeAll()
		synctest.Wait()
	})
}

func TestStandInEmitsLiveConfirmedStanding(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var b contextbudget.Book
		oldStanding := standingBlock("old rule alpha", "old rule beta")
		liveStanding := standingBlock("live rule gamma")
		before, after := "- Tasks: keep before", "- Rules: keep after"
		seedStandingSnapshot(t, &b, "mac", "s1", before, oldStanding, after)
		rel := newReleaseSet()
		defer rel.closeAll()
		release := rel.channel()
		res, _ := ask(t, &b, "mac", "s1", func(ctx context.Context) (any, bool, error) {
			contextbudget.AuthorizedWithStanding(ctx, func(rctx context.Context) string {
				return memrecall.ReportStanding(rctx, liveStanding, false)
			})
			<-release
			return assistantwire.ContextResult{Text: snapshotAt(time.Now().UTC(), "- Tasks: late")}, true, nil
		})
		if want := snapshotAt(time.Now().UTC(), before+"\n"+liveStanding+"\n"+after); res.Text != want {
			t.Fatalf("stand-in with confirmed live standing = %q, want %q", res.Text, want)
		}
		rel.closeAll()
		synctest.Wait()
	})
}

func TestStandInNarrowsStandingToLiveFilteredSubset(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var b contextbudget.Book
		oldStanding := standingBlock("rule alpha", "rule bravo", "rule charlie")
		liveStanding := standingBlock("rule alpha", "rule charlie")
		before, after := "- Tasks: keep before", "- Rules: keep after"
		seedStandingSnapshot(t, &b, "mac", "s1", before, oldStanding, after)
		rel := newReleaseSet()
		defer rel.closeAll()
		release := rel.channel()
		res, _ := ask(t, &b, "mac", "s1", func(ctx context.Context) (any, bool, error) {
			contextbudget.AuthorizedWithStanding(ctx, func(rctx context.Context) string {
				return memrecall.ReportStanding(rctx, liveStanding, false)
			})
			<-release
			return assistantwire.ContextResult{Text: snapshotAt(time.Now().UTC(), "- Tasks: late")}, true, nil
		})
		if want := snapshotAt(time.Now().UTC(), before+"\n"+liveStanding+"\n"+after); res.Text != want {
			t.Fatalf("narrowed stand-in = %q, want %q", res.Text, want)
		}
		if strings.Contains(res.Text, "rule bravo") {
			t.Fatalf("narrowed stand-in kept revoked entry:\n%s", res.Text)
		}
		rel.closeAll()
		synctest.Wait()
	})
}

func TestStandInStripsStandingWhenLiveCheckPanics(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var b contextbudget.Book
		oldStanding := standingBlock("panic rule one", "panic rule two")
		before, after := "- Tasks: keep before", "- Rules: keep after"
		seedStandingSnapshot(t, &b, "mac", "s1", before, oldStanding, after)
		rel := newReleaseSet()
		defer rel.closeAll()
		release := rel.channel()
		res, _ := ask(t, &b, "mac", "s1", func(ctx context.Context) (any, bool, error) {
			contextbudget.AuthorizedWithStanding(ctx, func(context.Context) string {
				panic("synthetic live check failure")
			})
			<-release
			return assistantwire.ContextResult{Text: snapshotAt(time.Now().UTC(), "- Tasks: late")}, true, nil
		})
		if want := snapshotAt(time.Now().UTC(), before+"\n"+after); res.Text != want {
			t.Fatalf("stand-in with failed live check = %q, want %q", res.Text, want)
		}
		rel.closeAll()
		synctest.Wait()
	})
}

func TestStandInStandingFollowsLivePermission(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rapid.Check(synctestTB{t: t}, func(rt *rapid.T) {
			var b contextbudget.Book
			before := rapid.StringMatching(`- Tasks: [a-z0-9 ]{1,20}`).Draw(rt, "before")
			after := rapid.StringMatching(`- Notes: [a-z0-9 ]{1,20}`).Draw(rt, "after")
			rules := rapid.SliceOfN(rapid.StringMatching(`[a-z0-9 ]{1,16}`), 1, 4).Draw(rt, "rules")
			oldStanding := standingBlock(rules...)
			mode := rapid.IntRange(0, 4).Draw(rt, "mode")
			var liveStanding string
			if mode == 3 {
				liveRules := rapid.SliceOfN(rapid.StringMatching(`[a-z0-9 ]{1,16}`), 1, 3).Draw(rt, "liveRules")
				liveStanding = standingBlock(liveRules...)
			}
			out, handled, err := b.Answer(t.Context(), "mac", request("s1"), t.Logf, func(ctx context.Context) (any, bool, error) {
				contextbudget.AuthorizedWithStanding(ctx, func(rctx context.Context) string {
					return memrecall.ReportStanding(rctx, oldStanding, false)
				})
				sec := memrecall.ReportStanding(ctx, oldStanding, false)
				return assistantwire.ContextResult{Text: snapshotAt(time.Now().UTC(), before+"\n"+sec+"\n"+after)}, true, nil
			})
			res, ok := out.(assistantwire.ContextResult)
			if !handled || err != nil || !ok || !strings.Contains(res.Text, oldStanding) {
				rt.Fatalf("seed answer = %T, %v, %v, %q", out, handled, err, res.Text)
			}
			rel := newReleaseSet()
			readRelease := rel.channel()
			resolverRelease := rel.channel()
			defer rel.closeAll()
			var liveResolver contextbudget.StandingResolverFunc
			switch mode {
			case 0:
				liveResolver = nil
			case 1:
				liveResolver = func(rctx context.Context) string { return memrecall.ReportStanding(rctx, "", false) }
			case 2:
				liveResolver = func(rctx context.Context) string { return memrecall.ReportStanding(rctx, "", true) }
			case 3:
				liveResolver = func(rctx context.Context) string { return memrecall.ReportStanding(rctx, liveStanding, false) }
			case 4:
				liveResolver = func(context.Context) string {
					<-resolverRelease
					return ""
				}
			}
			out2, handled2, err2 := b.Answer(t.Context(), "mac", request("s1"), t.Logf, func(ctx context.Context) (any, bool, error) {
				if liveResolver == nil {
					contextbudget.Authorized(ctx)
				} else {
					contextbudget.AuthorizedWithStanding(ctx, liveResolver)
				}
				<-readRelease
				return assistantwire.ContextResult{Text: snapshotAt(time.Now().UTC(), "- Tasks: late")}, true, nil
			})
			res2, ok2 := out2.(assistantwire.ContextResult)
			if !handled2 || err2 != nil || !ok2 {
				rt.Fatalf("stand-in answer = %T, %v, %v", out2, handled2, err2)
			}
			section := before + "\n" + after
			if liveStanding != "" {
				section = before + "\n" + liveStanding + "\n" + after
			}
			if want := snapshotAt(time.Now().UTC(), section); res2.Text != want {
				rt.Fatalf("mode %d stand-in = %q, want %q", mode, res2.Text, want)
			}
			rel.closeAll()
			synctest.Wait()
		})
	})
}

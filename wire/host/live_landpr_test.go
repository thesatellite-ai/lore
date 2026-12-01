package host

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/adapters/live"
	"github.com/thesatellite-ai/lore/logic/clock"
	opssync "github.com/thesatellite-ai/lore/ops/sync"
	"github.com/thesatellite-ai/lore/store"
)

// lprFixture is a clone with a bare remote and one finished live row (a
// comment lands as soon as it is written) waiting to land.
type lprFixture struct {
	f    ltFixture
	bare string
	main string // the remote main before any sync
}

func newLPRFixture(t *testing.T, client bool, ask LandAskFunc) lprFixture {
	t.Helper()
	f := newLiveFixtureWith(t, "", clock.NewFake(ltBase))
	f.s.release()
	top := f.s.top
	bare := filepath.Join(t.TempDir(), "r.git")
	gitT(t, top, "init", "-q", "--bare", "-b", "main", bare)
	gitT(t, top, "remote", "add", "origin", bare)
	gitT(t, top, "push", "-q", "origin", "main")
	gitT(t, top, "fetch", "-q", "origin")
	f.s.h.cfg.ClientRepo = func(context.Context) bool { return client }
	f.s.h.cfg.LandAsk = ask
	r := &liveRun{h: f.s.h, sessions: map[string]*liveSession{}, kind: live.FetchAlways, asked: true}
	ctx := withRun(context.Background(), r)
	b := &liveBackend{inner: f.inner, top: top, folder: live.RootFolder}
	if err := b.Write(ctx, []store.Change{{Row: ltRow(t, "comments", ltComment, 1, "a note", false)}}); err != nil {
		t.Fatal(err)
	}
	r.finish(ctx)
	return lprFixture{f: f, bare: bare, main: gitOutT(t, bare, "rev-parse", "refs/heads/main")}
}

// sync runs `lore sync` once and returns its lines.
func (x lprFixture) sync(t *testing.T) string {
	t.Helper()
	r := &liveRun{h: x.f.s.h, sessions: map[string]*liveSession{}, kind: live.FetchAlways, asked: true}
	ctx := withRun(context.Background(), r)
	out, err := (liveSync{h: x.f.s.h}).SyncRun(ctx, opssync.RunIn{})
	r.finish(ctx)
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	return strings.Join(out.Lines, "\n")
}

// liveRows counts the row files on the clone's live ref.
func (x lprFixture) liveRows(t *testing.T) int {
	t.Helper()
	n := 0
	for _, p := range strings.Split(gitOutT(t, x.f.s.top, "ls-tree", "-r", "--name-only", live.RefLive), "\n") {
		if strings.HasSuffix(p, ".json") && !strings.HasPrefix(p, "_live/") {
			n++
		}
	}
	return n
}

// remoteRef is the remote's commit of ref ("" when it has none).
func (x lprFixture) remoteRef(t *testing.T, ref string) string {
	t.Helper()
	return strings.TrimSpace(gitOutT(t, x.bare, "for-each-ref", "--format=%(objectname)", ref))
}

// TestClientRepoLandsThroughPullRequest (devco:D-1046, #226 item 5): in a
// client repo `lore sync` pushed "lore: land 1 row" straight onto main,
// which takes changes only through pull requests. Now the rows go to
// branch lore/land, built on main's tip, the line names how to open the
// pull request, main does not move, and a second sync before the merge
// pushes nothing. After the merge the rows leave live.
func TestClientRepoLandsThroughPullRequest(t *testing.T) {
	saved := ghOnPath
	ghOnPath = func() bool { return true }
	t.Cleanup(func() { ghOnPath = saved })
	x := newLPRFixture(t, true, nil)
	got := x.sync(t)
	if after := x.remoteRef(t, "refs/heads/main"); after != x.main {
		t.Fatalf("a client repo's sync pushed to main (%s -> %s):\n%s", x.main, after, got)
	}
	pr := x.remoteRef(t, "refs/heads/"+LandPRBranch)
	if pr == "" {
		t.Fatalf("no %s branch on the remote:\n%s", LandPRBranch, got)
	}
	if parent := gitOutT(t, x.bare, "rev-parse", pr+"^"); parent != x.main {
		t.Fatalf("%s is built on %s, want main's tip %s", LandPRBranch, parent, x.main)
	}
	if files := gitOutT(t, x.bare, "show", "--name-only", "--format=", pr); !strings.Contains(files, ltComment) {
		t.Fatalf("%s does not hold the row:\n%s", LandPRBranch, files)
	}
	for _, want := range []string{"went to branch " + LandPRBranch + ", not main", "pull requests", "git config " + GitKeyLandDirect + " true"} {
		if !strings.Contains(got, want) {
			t.Fatalf("sync's lines lack %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "landed on main") {
		t.Fatalf("sync says it landed on main:\n%s", got)
	}
	// the remote is a local path, not GitHub: no gh command that cannot work there
	if !strings.Contains(got, "open a pull request from "+LandPRBranch+" into main") || strings.Contains(got, "gh pr create") {
		t.Fatalf("want the plain pull request step for a non-GitHub remote:\n%s", got)
	}

	if n := x.liveRows(t); n != 1 {
		t.Fatalf("%d live row(s) before the merge, want the row to stay live", n)
	}
	again := x.sync(t)
	if now := x.remoteRef(t, "refs/heads/"+LandPRBranch); now != pr {
		t.Fatalf("a second sync before the merge pushed %s again (%s -> %s):\n%s", LandPRBranch, pr, now, again)
	}
	if !strings.Contains(again, "wait for their pull request in branch "+LandPRBranch) {
		t.Fatalf("the second sync does not say the rows wait for the pull request:\n%s", again)
	}

	// the pull request merges (a fast-forward of main on the remote): the
	// next syncs push nothing more, the rows leave live
	gitT(t, x.bare, "update-ref", "refs/heads/main", pr, x.main)
	x.sync(t)
	x.sync(t)
	if now := x.remoteRef(t, "refs/heads/main"); now != pr {
		t.Fatalf("main moved after the merge: %s, want %s", now, pr)
	}
	if n := x.liveRows(t); n != 0 {
		t.Fatalf("%d row(s) still live after the merge", n)
	}
}

// TestLandDirectStillLandsOnMain: an own repo lands on main as before;
// a client repo does with git config lore.landdirect true, or when the
// person at the terminal answers yes (asked once).
func TestLandDirectStillLandsOnMain(t *testing.T) {
	for name, c := range map[string]struct {
		client    bool
		direct    bool
		answer    bool
		wantAsked int
	}{
		"own repo":                {},
		"client, landdirect":      {client: true, direct: true},
		"client, person says yes": {client: true, answer: true, wantAsked: 1},
	} {
		t.Run(name, func(t *testing.T) {
			asked := 0
			ask := func(_ context.Context, q string) bool {
				asked++
				if !strings.Contains(q, "client repo") || !strings.Contains(q, LandPRBranch) {
					t.Errorf("question %q names neither the client repo nor %s", q, LandPRBranch)
				}
				return c.answer
			}
			x := newLPRFixture(t, c.client, ask)
			if c.direct {
				gitT(t, x.f.s.top, "config", GitKeyLandDirect, "true")
			}
			got := x.sync(t)
			if after := x.remoteRef(t, "refs/heads/main"); after == x.main || !strings.Contains(got, "landed on main") {
				t.Fatalf("the row did not land on main:\n%s", got)
			}
			if pr := x.remoteRef(t, "refs/heads/"+LandPRBranch); pr != "" {
				t.Fatalf("a direct landing also pushed %s", LandPRBranch)
			}
			if asked != c.wantAsked {
				t.Fatalf("asked %d time(s), want %d", asked, c.wantAsked)
			}
		})
	}
}

// TestClientRepoNoAnswerGoesToPRBranch: a person who answers no (or no
// terminal: LandAsk false) gets the pull request branch.
func TestClientRepoNoAnswerGoesToPRBranch(t *testing.T) {
	x := newLPRFixture(t, true, func(context.Context, string) bool { return false })
	got := x.sync(t)
	if after := x.remoteRef(t, "refs/heads/main"); after != x.main {
		t.Fatalf("a no pushed to main:\n%s", got)
	}
	if x.remoteRef(t, "refs/heads/"+LandPRBranch) == "" {
		t.Fatalf("no %s after a no:\n%s", LandPRBranch, got)
	}
}

// TestPRStepPerHost: the pull request step works where it is printed.
func TestPRStepPerHost(t *testing.T) {
	for url, want := range map[string]string{
		"git@github.com:acme/shop.git":    "acme/shop",
		"https://github.com/acme/shop":    "acme/shop",
		"ssh://git@github.com/acme/shop/": "acme/shop",
		"git@gitlab.example.com:acme/x":   "",
		"/tmp/r.git":                      "",
	} {
		slug, ok := githubSlug(url)
		if slug != want || ok != (want != "") {
			t.Errorf("githubSlug(%q) = %q %v, want %q", url, slug, ok, want)
		}
	}
	x := newLPRFixture(t, true, nil)
	gitT(t, x.f.s.top, "remote", "set-url", "origin", "git@github.com:acme/shop.git")
	saved := ghOnPath
	t.Cleanup(func() { ghOnPath = saved })
	ghOnPath = func() bool { return true }
	if got := x.f.s.prStep(context.Background(), "main", LandPRBranch); got != "open it with `gh pr create --base main --head lore/land --fill`" {
		t.Fatalf("with gh: %q", got)
	}
	ghOnPath = func() bool { return false }
	if got := x.f.s.prStep(context.Background(), "main", LandPRBranch); got != "open it at https://github.com/acme/shop/compare/main...lore/land?expand=1" {
		t.Fatalf("without gh: %q", got)
	}
}

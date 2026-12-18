package orgcfg

// devco:D-1149 (bug hunt H-410): lore sync asks every org store for its
// HEAD branch (withHeadRefresh). That answer comes with the fetch itself
// (git's followRemoteHEAD): one connection to the git host per store, not
// a fetch and then an ls-remote. A laptop reading its stores over ssh paid
// a second connection (1.3-3.4 s) per store per sync for it.

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/thesatellite-ai/lore/adapters/gitref"
)

func TestSyncFetchAnswersTheHeadBranchInOneConnection(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	remote := filepath.Join(root, "notes.git")
	if _, err := gitRun(ctx, "init", "--quiet", "--bare", "--initial-branch=trunk", remote); err != nil {
		t.Fatal(err)
	}
	seed := filepath.Join(root, "seed")
	if _, err := gitRun(ctx, "clone", "--quiet", remote, seed); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"-c", "user.name=Ada", "-c", "user.email=ada@example.com", "commit", "--quiet", "--allow-empty", "-m", "first"},
		{"push", "--quiet", "origin", "HEAD:trunk"},
		{"push", "--quiet", "origin", "HEAD:release"},
	} {
		if _, err := gitRun(ctx, append([]string{"-C", seed}, args...)...); err != nil {
			t.Fatal(err)
		}
	}
	dir := filepath.Join(t.TempDir(), "clone")
	if err := ensureClone(ctx, dir, remote, false); err != nil {
		t.Fatal(err)
	}

	// sync runs the fetch counts the connections to the remote of one
	// sync's fetch of the clone (fetch, ls-remote)
	sync := func() []string {
		var net []string
		tctx := gitref.WithTracer(withHeadRefresh(ctx), func(c gitref.TraceCall) {
			for _, a := range c.Args {
				if a == "fetch" || a == "ls-remote" {
					net = append(net, a)
					break
				}
			}
		})
		if err := fetchLocked(tctx, nil, dir, time.Now()); err != nil {
			t.Fatal(err)
		}
		return net
	}
	if net := sync(); len(net) != 1 {
		t.Fatalf("a sync's fetch of one store made %d connections (%s), want 1: the fetch answers the HEAD branch", len(net), strings.Join(net, ", "))
	}
	if got := recordedBranch(dir); got != "trunk" {
		t.Fatalf("recorded HEAD branch = %q, want trunk", got)
	}
	if _, err := gitRun(ctx, "-C", dir, "symbolic-ref", "--quiet", remoteHeadRef); err == nil {
		t.Fatalf("the fetch left %s in the clone: no other path makes it", remoteHeadRef)
	}

	// the store's admin moves HEAD to another branch: the next sync
	// follows it, still in one connection
	if _, err := gitRun(ctx, "-C", remote, "symbolic-ref", "HEAD", "refs/heads/release"); err != nil {
		t.Fatal(err)
	}
	if net := sync(); len(net) != 1 {
		t.Fatalf("the sync after a HEAD move made %d connections (%s), want 1", len(net), strings.Join(net, ", "))
	}
	if got := recordedBranch(dir); got != "release" {
		t.Fatalf("recorded HEAD branch after the move = %q, want release", got)
	}
}

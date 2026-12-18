package git

// devco:D-1112 (bug hunt H-376): the folders of one store clone share what
// one process reads of it. Where every git read is a process (no gitfast
// Session reads the clone), opening and reading N folders asked git the
// same questions N times: origin's url, the branch, the marker, the
// commit a cursor names, and every table of every folder listed on its
// own. Now the clone is listed once per commit and diffed once per commit
// pair, and each folder's answer is cut from it, the same rows as before.

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/adapters/backend/rowfs"
	"github.com/thesatellite-ai/lore/model/hlc"
	"github.com/thesatellite-ai/lore/model/row"
	"github.com/thesatellite-ai/lore/store"
	"github.com/thesatellite-ai/lore/tests/fakeexec"
)

// countingGit is a git wrapper that logs each command line, and the count
// of logged lines holding sub.
func countingGit(t *testing.T) (bin string, count func(sub string) int, reset func()) {
	t.Helper()
	real, err := lookGit(DefaultBinary)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	log := filepath.Join(dir, "calls.log")
	script := "#!/bin/sh\necho \"$*\" >> '" + log + "'\nexec '" + real + "' \"$@\"\n"
	bin = fakeexec.Write(t, filepath.Join(dir, "git"), script, 0o700)
	count = func(sub string) int {
		raw, rerr := os.ReadFile(log)
		if os.IsNotExist(rerr) {
			return 0
		}
		if rerr != nil {
			t.Fatal(rerr)
		}
		return strings.Count(string(raw), sub)
	}
	reset = func() { _ = os.Remove(log) }
	return bin, count, reset
}

// cloneFolderRows reads every listed folder of the clone at dir through
// fresh backends: each folder's full read, then a read hinted to the
// roster tables (as every command's identity lookup makes), then a read
// since cursor.
func cloneFolderRows(t *testing.T, remote, dir string, folders []string, cursor map[string]store.Cursor, opts ...Option) map[string][]string {
	t.Helper()
	ctx := context.Background()
	out := map[string][]string{}
	for _, f := range folders {
		b, err := OpenClone(ctx, remote, dir, f, store.OpenOptions{}, opts...)
		if err != nil {
			t.Fatalf("open %s: %v", f, err)
		}
		full, cur, err := b.Read(ctx, "")
		if err != nil {
			t.Fatalf("read %s: %v", f, err)
		}
		hinted, _, err := b.Read(store.WithTables(ctx, row.Table("actors"), memories), "")
		if err != nil {
			t.Fatalf("hinted read %s: %v", f, err)
		}
		since, _, err := b.Read(ctx, cursor[f])
		if err != nil {
			t.Fatalf("read %s since %s: %v", f, cursor[f], err)
		}
		var got []string
		for _, part := range []struct {
			name string
			rows []store.Row
		}{{"full", full}, {"hinted", hinted}, {"since", since}} {
			for _, r := range part.rows {
				got = append(got, part.name+" "+r.Key().ID.String()+" "+string(r.Doc))
			}
		}
		out[f] = got
		if cursor[f] == "" {
			cursor[f] = cur
		}
		if err := b.Close(); err != nil {
			t.Fatal(err)
		}
	}
	return out
}

func TestCloneFoldersShareOneListingD1112(t *testing.T) {
	remote := newRemote(t, true)
	dir := filepath.Join(t.TempDir(), "c")
	folders := []string{rowfs.FolderRoot, "alpha", "beta", "gamma", "delta"}
	g := newGen(t)
	ctx := context.Background()
	write1 := func(body string) {
		for _, f := range folders {
			b, err := OpenClone(ctx, remote, dir, f, store.OpenOptions{})
			if err != nil {
				t.Fatalf("open %s: %v", f, err)
			}
			write(t, b, store.Change{Row: g.row(newID(t), body+" of "+f, hlc.HLC{})})
			if err := b.Close(); err != nil {
				t.Fatal(err)
			}
		}
	}
	write1("first note")
	cursors := map[string]store.Cursor{}
	cloneFolderRows(t, remote, dir, folders, cursors) // the cursors at the first notes
	write1("second note")
	// a hand-made commit: the ids the next reads diff and list are new to
	// this process, as after a sync that brought a teammate's notes
	gitT(t, dir, "commit", "--quiet", "--allow-empty", "-m", "a teammate's commit")

	bin, count, reset := countingGit(t)
	reset()
	got := cloneFolderRows(t, remote, dir, folders, cursors, WithGit(bin))
	n := len(folders)
	for _, c := range []struct {
		sub  string
		want int
	}{
		{"ls-tree", 1},      // every folder's full and hinted read cut from one listing
		{"diff ", 1},        // every folder's read since its cursor cut from one diff
		{"symbolic-ref", 1}, // the branch at open
		{"remote.origin.url", 1},
		{"rev-parse --verify --quiet", 1}, // the one cursor commit all folders hold
	} {
		if have := count(c.sub); have > c.want {
			t.Errorf("reading %d folders of one clone ran %d git %s, want at most %d (one per clone, not per folder)", n, have, c.sub, c.want)
		}
	}

	// the same rows as each folder listing its own tables (a listing too
	// big to keep falls back to exactly that)
	defer func(keep int) { cloneListMax = keep }(cloneListMax)
	cloneListMax = 0
	cloneReadsByDir.Delete(filepath.Clean(dir))
	reset()
	want := cloneFolderRows(t, remote, dir, folders, cursors, WithGit(bin))
	if count("ls-tree") < n {
		t.Fatalf("with no listing kept the folders listed their tables %d times, want one per folder at least", count("ls-tree"))
	}
	for _, f := range folders {
		if !slices.Equal(got[f], want[f]) {
			t.Errorf("folder %q read from the clone's one listing:\n%s\nread on its own:\n%s", f, strings.Join(got[f], "\n"), strings.Join(want[f], "\n"))
		}
		if len(got[f]) == 0 {
			t.Errorf("folder %q read no rows", f)
		}
	}
}

func TestPathspecsCutFromAListingD1112(t *testing.T) {
	specs := []string{"alpha/memories", "beta/tasks/one.json"}
	for p, want := range map[string]bool{
		"alpha/memories/x.json":  true,
		"alpha/memoriesx/x.json": false,
		"alpha/memories":         true,
		"beta/tasks/one.json":    true,
		"beta/tasks/one.jsonx":   false,
		"alpha":                  false,
	} {
		if got := pathUnder(p, specs); got != want {
			t.Errorf("pathUnder(%q) = %v, want %v", p, got, want)
		}
	}
	if !pathUnder("any/file.json", nil) {
		t.Error("no pathspec must take every path, as git does")
	}
	for _, bad := range [][]string{{"a/*"}, {":(glob)a"}, {"a/"}, {"/a"}, {"a/../b"}, {""}, {"a/[b]"}} {
		if plainSpecs(bad) {
			t.Errorf("plainSpecs(%q) = true: a listing cannot match it as git does", bad)
		}
	}
	if !plainSpecs([]string{"_store/memories", "alpha/.lore/data"}) {
		t.Error("plain table pathspecs were refused")
	}
}

// devco:D-1112: a store whose setup routes it (an ssh alias, a key) passes
// the route to the calls that reach the remote only; a local read carries
// none, so gitfast answers it from the clone's files (lore 0.1.96 ran every
// read of a routed store as a git process).
func TestRouteOnlyOnCallsThatReachTheRemoteD1112(t *testing.T) {
	r := runner{routeArgs: []string{"-c", "url.git@alias:.insteadOf=git@github.com:"}, routeEnv: []string{"GIT_SSH_COMMAND=ssh -i key"}}
	plain := t.TempDir()
	partial := t.TempDir()
	gitT(t, plain, "init", "--quiet", ".")
	gitT(t, partial, "init", "--quiet", ".")
	gitT(t, partial, "config", "remote.origin.promisor", "true")
	for _, c := range []struct {
		dir    string
		args   []string
		env    []string
		routed bool
	}{
		{plain, []string{"fetch", "origin"}, nil, true},
		{plain, []string{"push", "origin", "main"}, nil, true},
		{plain, []string{"ls-remote", "origin"}, nil, true},
		{plain, []string{"remote", "get-url", "origin"}, nil, true},
		{plain, []string{"config", "--get-regexp", "^url\\."}, nil, true},
		{plain, []string{"config", "--get", "url.git@alias:.insteadof"}, nil, true},
		{plain, []string{"config", "--get", "remote.origin.url"}, nil, false},
		{plain, []string{"ls-tree", "-r", "-z", "--name-only", "HEAD"}, nil, false},
		{plain, []string{"symbolic-ref", "--short", "HEAD"}, nil, false},
		{plain, []string{"rev-parse", "--verify", "--quiet", "HEAD^{commit}"}, nil, false},
		{plain, []string{"cat-file", "--batch"}, nil, false},
		{plain, []string{"diff", "--name-status", "-z", "a", "b"}, nil, false},
		{partial, []string{"ls-tree", "-r", "HEAD"}, nil, false},
		{partial, []string{"cat-file", "--batch"}, nil, true}, // may fetch a blob the clone lacks
		{partial, []string{"cat-file", "--batch"}, []string{noLazyFetchEnv}, false},
		{partial, []string{"checkout", "main"}, nil, true},
	} {
		cl := call{dir: c.dir, args: c.args, env: c.env}
		if got := r.routed(cl); got != c.routed {
			t.Errorf("git %s (partial %v): routed %v, want %v", strings.Join(c.args, " "), c.dir == partial, got, c.routed)
		}
		hasRoute := slices.Contains(r.argsOf(cl), r.routeArgs[1])
		if hasRoute != c.routed {
			t.Errorf("git %s: the route options are on the command line %v, want %v", strings.Join(c.args, " "), hasRoute, c.routed)
		}
	}
	if (runner{}).routed(call{args: []string{"fetch"}}) {
		t.Error("a store with no route routed a call")
	}
}

// TestKeepListingStopsPastTheLimit is devco:D-1123 (bug hunt H-385): a
// clone whose listing is past cloneListMax is marked too big after reading
// at most cloneListMax entries of it, never held whole (a 1.25M-row store
// held ~440 MB of listing only to drop it), and a listing within the limit
// is kept with every path.
func TestKeepListingStopsPastTheLimit(t *testing.T) {
	b, g, ctx := clone(t, newRemote(t, true)), newGen(t), context.Background()
	for i := range 60 {
		write(t, b, store.Change{Row: g.row(newID(t), "note "+strconv.Itoa(i), hlc.HLC{})})
	}
	h, err := b.head(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func(keep int) { cloneListMax = keep }(cloneListMax)
	for _, c := range []struct {
		name     string
		limit    int
		wantRead int64
	}{
		{"an index past the limit: not listed", 10, 0},
		{"an index within reach: no more than the limit is kept", 40, 41},
	} {
		cloneListMax = c.limit
		if past := b.indexPastListMax(ctx); past != (c.wantRead == 0) {
			t.Fatalf("%s: index past the limit %v", c.name, past)
		}
		cr := &cloneReads{}
		before := listingEntries.Load()
		if err := b.keepListing(ctx, cr, h); err != nil {
			t.Fatal(err)
		}
		if read := listingEntries.Load() - before; !cr.tooBig[h] || read > c.wantRead || cr.list != nil {
			t.Fatalf("%s: too big %v, %d entries read (at most %d), %d kept", c.name, cr.tooBig[h], read, c.wantRead, len(cr.list))
		}
	}
	cloneListMax = 1 << 18
	cr := &cloneReads{}
	if err := b.keepListing(ctx, cr, h); err != nil {
		t.Fatal(err)
	}
	if cr.tooBig[h] || cr.listAt != h || len(cr.list) < 60 || len(cr.blobs) < 60 {
		t.Fatalf("within the limit: too big %v, %d paths, %d blob ids kept at %q", cr.tooBig[h], len(cr.list), len(cr.blobs), cr.listAt)
	}
}

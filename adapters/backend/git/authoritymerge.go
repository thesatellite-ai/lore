package git

// authoritymerge.go — what a merge commit changes itself (devco:D-1184).
//
// A merge joins lines of commits the replay judged one by one, so what it
// only carries needs no second look. Whatever else its tree says is the
// merger's own change and gets the checks of a plain commit:
//
//	file of the merge, against its version on each parent
//	  ├ neither parent's version
//	  │   ├ lore's row merge of the two accepted versions ─▶ carried
//	  │   └ anything else                                 ─▶ own change
//	  └ one parent's version, and another parent changed the file since
//	    the lines parted (that change is dropped)
//	      ├ lore's row merge gives that very version      ─▶ carried
//	      └ anything else ─▶ own change, from the dropped version to
//	                         the one kept
//
// An own change goes through refusal, fileRefusal and roleRefusal like a
// plain commit's; a carried row keeps the writer its stamp was committed
// by. The parents' versions count only when the replay accepted them: a
// merge of a held version is no way to have it read.

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"path"
	"slices"
	"strings"
	"sync"

	"github.com/thesatellite-ai/lore/logic/merge"
	"github.com/thesatellite-ai/lore/logic/trash"
	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/schema"
)

// mergeFile is one file of a merge commit that differs from at least one
// parent.
type mergeFile struct {
	path  string
	blob  string   // the merge's version (zero = absent)
	sides []string // each parent's version, "" when it is the merge's own
}

// kept is the first parent whose version the merge has, -1 when none.
func (f mergeFile) kept() int { return slices.Index(f.sides, "") }

// mergeFiles lists, for each merge among commits, the files that differ
// from a parent, by commit id. One git process for all of them: a store
// that syncs a lot has a merge every few commits.
func (b *Backend) mergeFiles(ctx context.Context, commits []replayCommit) (map[string][]mergeFile, error) {
	type pair struct{ commit, parent int }
	var pairs []pair
	var ask [][2]string
	for i, c := range commits {
		if len(c.parents) < 2 {
			continue
		}
		for j, p := range c.parents {
			pairs = append(pairs, pair{i, j})
			ask = append(ask, [2]string{c.id, p})
		}
	}
	if len(pairs) == 0 {
		return nil, nil
	}
	files := map[string][]mergeFile{}
	at := map[string]int{} // the current merge's files by path
	cur := -1              // the merge being read
	err := b.diffPairs(ctx, ask, func(n int, p, side, merged string) {
		if cur != pairs[n].commit {
			cur, at = pairs[n].commit, map[string]int{}
		}
		if !isRowFile(p) && path.Base(p) != orgFileName {
			return
		}
		c := commits[cur]
		k, ok := at[p]
		if !ok {
			k = len(files[c.id])
			at[strings.Clone(p)] = k
			files[c.id] = append(files[c.id], mergeFile{path: strings.Clone(p), blob: strings.Clone(merged), sides: make([]string, len(c.parents))})
		}
		files[c.id][k].sides[pairs[n].parent] = strings.Clone(side)
	})
	if err != nil {
		return nil, err
	}
	return files, nil
}

// diffPairs hands each file that differs between the two commits of a
// pair to each: the pair's number, the path, and its versions at the
// second commit and at the first (zero = absent). The strings are parts
// of git's whole output: one kept is cloned.
func (b *Backend) diffPairs(ctx context.Context, pairs [][2]string, each func(n int, p, second, first string)) error {
	var in strings.Builder
	for _, p := range pairs {
		in.WriteString(p[0] + " " + p[1] + "\n")
	}
	out, err := b.git.run(ctx, call{dir: b.work, bulk: true, stdin: []byte(in.String()),
		args: []string{"diff-tree", "--stdin", "--always", "-r", "--raw", "-z", "--no-abbrev", "--no-renames"}})
	if err != nil {
		return errs.Wrap(errs.Internal, "git: read the store's merges for the roster check", err)
	}
	n := -1 // the pair being read
	toks := strings.Split(string(out), "\x00")
	for i := 0; i < len(toks); i++ {
		tok := strings.TrimLeft(toks[i], "\n")
		if tok == "" {
			continue
		}
		if tok[0] != ':' { // "<commit>": the next pair starts
			if n++; n >= len(pairs) || tok != pairs[n][0] {
				return errs.New(errs.Internal, "git: diff-tree listed the store's merges out of order")
			}
			continue
		}
		meta := strings.Fields(tok[1:]) // <mode> <mode> <blob> <blob> <status>
		if i++; n < 0 || i >= len(toks) || len(meta) < 5 {
			return errs.New(errs.Internal, "git: diff-tree output of the store's merges ended early")
		}
		each(n, toks[i], meta[2], meta[3])
	}
	if n != len(pairs)-1 {
		return errs.New(errs.Internal, "git: diff-tree left out some of the store's merges")
	}
	return nil
}

// mergeOwn is a merge commit as the replay judges it.
type mergeOwn struct {
	// commit is the merge with every file to decide: those neither parent
	// had, and those where it dropped a parent's change
	commit replayCommit
	// own is commit with only the merger's own changes (refusal)
	own replayCommit
	// carried are the paths of commit that are not the merger's own
	carried map[string]bool
	// settled are the carried paths whose version is one parent's as it was
	settled map[string]bool
	// orgFiles are the org files put back to what they said before another
	// parent changed them
	orgFiles []fileChange
}

// mergeLook is which of a merge's files its author's own change can be in.
func (s *rosterState) mergeLook(files []mergeFile, actor string) []mergeFile {
	// whose every change is judged, an ordinary row's too: only for them
	// can putting back an accepted version of one be refused
	walled := actor != "" && (s.everContractor(actor) || s.left(actor))
	var look []mergeFile
	for _, f := range files {
		t := tableOfPath(f.path)
		// and a row it leaves out, by someone who is not on the roster
		dropped := actor == "" && zeroBlob(f.blob)
		if f.kept() < 0 || walled || dropped || !isRowFile(f.path) || crossFile(t) || pinnable(t) || t == schema.TablePolicies {
			look = append(look, f)
		}
	}
	return look
}

// mergeNames are the versions judgeMerge compares for the files look of a
// merge of lines that parted at bases, as git names them, each once.
func mergeNames(a *authority, look []mergeFile, bases []string) []string {
	var names []string
	want := func(n string) {
		if n != "" && !zeroBlob(n) {
			names = append(names, n)
		}
	}
	for _, f := range look {
		want(f.blob)
		want(a.accepted[f.path])
		for _, s := range f.sides {
			want(s)
		}
		for _, base := range bases {
			want(base + ":" + f.path)
		}
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// judgeMerge works out what the merge c changes itself. files are its
// files (mergeFiles), actor its author's actor. The rows it reads are
// added to w, and where c dropped an accepted version the replay stands on
// that version again, so the checks see what the merge replaced.
func (b *Backend) judgeMerge(ctx context.Context, a *authority, w *replayWindow, r *mergeReads, c replayCommit, actor string, files []mergeFile) (mergeOwn, error) {
	m := mergeOwn{commit: c, own: c, carried: map[string]bool{}, settled: map[string]bool{}}
	st := a.state
	look := st.mergeLook(files, actor)
	if len(look) == 0 {
		return m, nil
	}
	bases, err := r.basesOf(ctx, a, c)
	if err != nil {
		return m, err
	}
	raws, err := r.blobs(ctx, mergeNames(a, look, bases))
	if err != nil {
		return m, err
	}
	docs := map[string]rosterDoc{}
	for n, raw := range raws {
		var d rosterDoc
		if json.Unmarshal(bytes.TrimSpace(raw), &d) == nil {
			d.content = contentKey(raw)
			docs[n] = d
			w.fixed[n] = d
		}
	}
	for _, f := range look {
		baseOf := func(i int) (string, bool) { // a base whose version is f's on parent i
			side := f.sides[i]
			if side == "" {
				side = f.blob
			}
			for _, base := range bases {
				raw, ok := raws[base+":"+f.path]
				if zeroBlob(side) && !ok {
					return base, true
				}
				if ok && !zeroBlob(side) && sameVersion(raw, raws[side]) {
					return base, true
				}
			}
			return "", false
		}
		keep := f.kept()
		if !isRowFile(f.path) {
			if keep < 0 {
				continue // in c.changes already
			}
			if _, same := baseOf(keep); !same {
				continue // both lines changed it: lore's own merge may keep one
			}
			for i, s := range f.sides {
				if _, same := baseOf(i); s != "" && !same {
					m.orgFiles = append(m.orgFiles, fileChange{path: f.path, oldBlob: s, newBlob: f.blob})
					break
				}
			}
			continue
		}
		merged := st.rowMerge(f, docs, raws, bases)
		if keep < 0 {
			m.carried[f.path] = merged
			continue
		}
		dropped := ""
		for i, s := range f.sides {
			if s == "" {
				continue
			}
			if _, same := baseOf(i); same {
				continue // that line did not change the file: nothing dropped
			}
			if zeroBlob(s) {
				// a removal: lore's sync keeps the row the other line changed
				if _, same := baseOf(keep); same && a.accepted[f.path] == "" {
					dropped = s
				}
				continue
			}
			if d, ok := docs[s]; ok && st.accepted(f.path, d) {
				dropped = s
			}
		}
		if dropped == "" {
			continue
		}
		if merged {
			m.carried[f.path], m.settled[f.path] = true, true
		} else if d, ok := docs[dropped]; ok {
			a.accepted[f.path] = dropped
			if t := tableOfPath(f.path); kept(t) && (!st.orgless || t == schema.TableProjects) {
				st.setDoc(f.path, d)
			}
		}
		m.commit.changes = append(slices.Clip(m.commit.changes), fileChange{path: f.path, oldBlob: dropped, newBlob: f.blob})
	}
	m.own.changes = nil
	for _, f := range m.commit.changes {
		if !m.carried[f.path] {
			m.own.changes = append(m.own.changes, f)
		}
	}
	return m, nil
}

// mergeBases are the commits the lines c merges parted at: none for lines
// of unrelated histories. They come from g when it is there and holds
// them (commitGraph), else from git.
func (b *Backend) mergeBases(ctx context.Context, g *commitGraph, c replayCommit) ([]string, error) {
	var bases []string
	for _, p := range c.parents[1:] {
		if g != nil {
			if found, ok := g.bases(c.parents[0], p); ok {
				for _, base := range found {
					if !slices.Contains(bases, base) {
						bases = append(bases, base)
					}
				}
				continue
			}
		}
		out, err := b.git.run(ctx, call{dir: b.work, args: []string{"merge-base", "--all", c.parents[0], p}})
		if err != nil {
			if code, ran := exitCode(err); ran && code == 1 {
				continue
			}
			return nil, errs.Wrap(errs.Internal, "git: find where two lines of the store parted", err)
		}
		for _, base := range strings.Fields(string(out)) {
			if !slices.Contains(bases, base) {
				bases = append(bases, base)
			}
		}
	}
	return bases, nil
}

// sameVersion reports whether two versions of a file say the same: the
// same bytes, or the same row in another encoding.
func sameVersion(a, b []byte) bool {
	if bytes.Equal(a, b) {
		return true
	}
	k := contentKey(a)
	return k != (contentSum{}) && k == contentKey(b)
}

// accepted reports whether the replay accepted a version of p with d's
// stamp and content.
func (s *rosterState) accepted(p string, d rosterDoc) bool {
	sum := stampSum(d.HLC)
	return d.content != (contentSum{}) && slices.ContainsFunc(s.stamps[p], func(r stampRec) bool { return r.HLC == sum && r.Content == d.content })
}

// rowMerge reports whether f's version is what lore's own row merge makes
// of the two parents' versions, both accepted: with the fields both lines
// changed settled for either one, as a person settles a sync. One version
// may be held when the merge says what the accepted one says (sameDeleted).
func (s *rosterState) rowMerge(f mergeFile, docs map[string]rosterDoc, raws map[string][]byte, bases []string) bool {
	if len(f.sides) != 2 || zeroBlob(f.blob) {
		return false
	}
	var side [2][]byte
	var held, taken []byte // the side held back and the accepted one, when there is one of each
	for i, blob := range f.sides {
		if blob == "" {
			blob = f.blob
		}
		d, ok := docs[blob]
		side[i] = raws[blob]
		switch {
		case !ok:
			return false
		case s.accepted(f.path, d):
			taken = side[i]
		case held != nil:
			return false
		default:
			held = side[i]
		}
	}
	if held != nil && !sameDeleted(raws[f.blob], taken) {
		return false
	}
	if len(bases) == 0 {
		bases = []string{""}
	}
	got := raws[f.blob]
	for _, base := range bases {
		for _, theirs := range []bool{false, true} {
			want, err := rowMerger().MergePrefer(raws[base+":"+f.path], side[0], side[1], theirs)
			if err != nil {
				continue // a side is not a row this lore reads: not lore's merge
			}
			if sameVersion(want, got) {
				return true
			}
			if tableOfPath(f.path) == schema.TableProjects && eachFieldFrom(got, want, side[0], side[1]) {
				return true
			}
		}
	}
	return false
}

// sameDeleted reports whether two versions of a row are both in the trash
// and differ at most in when, why and by whom it was deleted. Why: a member
// whose own delete of a row is held, and who syncs after an admin deleted
// the same row, gets lore's row merge of the two, which keeps the earlier
// delete; the row says what the admin's version says.
func sameDeleted(a, b []byte) bool {
	var da, db rosterDoc
	var ma, mb map[string]json.RawMessage
	if json.Unmarshal(a, &da) != nil || json.Unmarshal(b, &db) != nil || json.Unmarshal(a, &ma) != nil || json.Unmarshal(b, &mb) != nil {
		return false
	}
	if da.DeletedAt == "" || db.DeletedAt == "" {
		return false
	}
	for _, k := range trash.Fields() {
		delete(ma, k)
		delete(mb, k)
	}
	delete(ma, contentFormatKey)
	delete(mb, contentFormatKey)
	return maps.EqualFunc(ma, mb, func(x, y json.RawMessage) bool { return bytes.Equal(appendCompact(nil, x), appendCompact(nil, y)) })
}

// eachFieldFrom reports whether every field of got is want's or, for a
// field no check reads, one of the sides'. Why, for project rows only: any
// member edits them, and an older lore settled some fields otherwise; its
// merges must not be held for that.
func eachFieldFrom(got, want []byte, sides ...[]byte) bool {
	var g, w map[string]json.RawMessage
	if json.Unmarshal(got, &g) != nil || json.Unmarshal(want, &w) != nil {
		return false
	}
	from := []map[string]json.RawMessage{w}
	for _, raw := range sides {
		var m map[string]json.RawMessage
		if json.Unmarshal(raw, &m) != nil {
			return false
		}
		from = append(from, m)
	}
	for _, m := range from {
		for k := range m {
			if _, ok := g[k]; !ok {
				g[k] = nil // left out: some side must have left it out too
			}
		}
	}
	for k, v := range g {
		if k == contentFormatKey {
			continue
		}
		of := from
		if checkedFields[k] {
			of = from[:1]
		}
		if !slices.ContainsFunc(of, func(m map[string]json.RawMessage) bool { return bytes.Equal(m[k], v) }) {
			return false
		}
	}
	return true
}

// checkedFields are the fields of a project row the checks read: who
// wrote it, its stamp, its id and whether it is there.
var checkedFields = map[string]bool{
	"id": true, "_table": true, "_hlc": true, "_deleted": true, "deleted_at": true,
	"updated_by": true, "created_by": true, "created_by_actor_id": true,
}

// rowMerger is lore's row merge with the tables this lore knows: never the
// clone's own Merger, so every reader of a store judges a merge alike.
var rowMerger = sync.OnceValue(func() merge.Driver {
	reg, err := schema.NewRegistry(schema.Builtin()...)
	if err != nil {
		return merge.Driver{} // unreachable (the built-in tables are tested); every string is free text then
	}
	return merge.Driver{Registry: reg}
})

// carriedCredit is the credit of d, a carried version of p: the actor
// whose commit brought its stamp, when that is not the writer it states.
// prev is the file's credit before the merge.
func (s *rosterState) carriedCredit(p string, d rosterDoc, prev credit) (credit, bool) {
	if prev.hlc != "" && prev.hlc == d.HLC {
		return prev, true
	}
	sum := stampSum(d.HLC)
	by := ""
	for _, r := range s.stamps[p] {
		if r.HLC != sum || r.Actor == "" {
			continue
		}
		if d.UpdatedBy == "" || r.Actor == d.UpdatedBy || s.mergedEnd(r.Actor) == s.mergedEnd(d.UpdatedBy) || s.owns(r.Actor, d.UpdatedBy) {
			return credit{}, false
		}
		if by == "" {
			by = r.Actor
		}
	}
	return credit{actor: by, claimed: d.UpdatedBy, hlc: d.HLC}, by != ""
}

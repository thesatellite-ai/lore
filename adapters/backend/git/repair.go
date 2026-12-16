package git

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/thesatellite-ai/lore/model/errs"
)

// repair.go — `lore sync --repair` (devco:D-1056): a clone whose own
// commits hold rows that came from the remote gets them made again as
// "only my rows".
//
// How a clone got there: in lore 0.1.80 and earlier a sync that merged the remote
// and then squashed for the push could make one batch commit on a local
// commit (the base of a branch layer) with the merge's tree. That commit
// has one parent, so every row the merge brought in reads as the member's
// own change: other people's rows and roster rows, which the roster check
// then holds back together with the member's own rows.
//
//	base ─ a ─ BAD(own rows + merged-in rows) ─ c ─ M(remote)      before
//	base ─ a ─ BAD'(own rows) ─ c'                                 after
//
// The repair walks the clone's own line (first parents down to the first
// commit the remote holds) and takes out of each commit every change the
// remote's history made itself (same path, same content); merges of the
// remote are dropped. The sync that asked then merges the remote again and
// pushes as usual. Nothing is lost: what is taken out is on the remote,
// and the old tip stays in a backup ref.

// repairKey marks a run that asked for the repair.
type repairKey struct{}

// WithRepair returns ctx marking a sync that repairs each clone it syncs
// (`lore sync --repair`). It rides the context like WithGitSetUp so every
// sync path of a clone sees it.
func WithRepair(ctx context.Context) context.Context {
	return context.WithValue(ctx, repairKey{}, true)
}

// RepairAsked reports whether ctx is a sync that asked for the repair
// (WithRepair).
func RepairAsked(ctx context.Context) bool {
	asked, _ := ctx.Value(repairKey{}).(bool)
	return asked
}

// RepairCommand is the command that repairs a clone whose commits hold
// rows of the remote, as lore prints it.
const RepairCommand = "lore sync --repair"

// repairNothing is the note of a repair that found nothing to do.
const repairNothing = "nothing to repair: no local commit holds a row that came from the remote"

// repairBackupPrefix names the backup ref of a repaired clone's old tip.
const repairBackupPrefix = backupRefNS + "repair-"

// treeChange is one file a commit changed over its first parent: the
// file's mode and blob in the commit (an all-zero blob: removed).
type treeChange struct {
	mode, blob, path string
}

// removed reports whether the change removes the file.
func (c treeChange) removed() bool { return strings.Trim(c.blob, "0") == "" }

// ownCommit is one commit of the clone's own line with its changes over
// its first parent split by where they came from.
type ownCommit struct {
	id      string
	parents []string
	// own are the changes the remote's history did not make
	own []treeChange
	// swallowed counts the changes the remote's history made itself (same
	// path and content): in a merge they are the merge, in a commit with
	// one parent they are rows of the remote held as this clone's own
	swallowed int
}

// merge reports whether the commit has more than one parent.
func (c ownCommit) merge() bool { return len(c.parents) > 1 }

// ownLine lists the clone's own line from tip, oldest first: the commits
// on tip's first-parent line that remote does not hold, each with its
// changes split (ownCommit). base is the commit they sit on ("" with no
// commit of the clone's own, or a line that never meets the remote).
func (b *Backend) ownLine(ctx context.Context, tip, remote string) (base string, line []ownCommit, err error) {
	list, err := b.lines(ctx, "list the clone's own commits", "rev-list", "--first-parent", "--reverse", "--parents", tip, "^"+remote)
	if err != nil {
		return "", nil, err
	}
	for _, l := range list {
		f := strings.Fields(l)
		if len(f) < 2 {
			return "", nil, nil // a root commit: the line never meets the remote
		}
		line = append(line, ownCommit{id: f[0], parents: f[1:]})
	}
	if len(line) == 0 {
		return "", nil, nil
	}
	base = line[0].parents[0]
	out, err := b.git.run(ctx, call{dir: b.work, args: []string{"log", "-m", "--raw", "--no-abbrev", "--no-renames", "-z", "--format=", base + ".." + remote}})
	if err != nil {
		return "", nil, errs.Wrap(errs.Internal, "git: list what the remote changed", err)
	}
	theirs := map[string]bool{}
	for _, c := range rawChanges(out) {
		theirs[c.path+"\x00"+c.blob] = true
	}
	for i, c := range line {
		out, err := b.git.run(ctx, call{dir: b.work, args: []string{"diff-tree", "-r", "--raw", "--no-abbrev", "--no-renames", "-z", c.parents[0], c.id}})
		if err != nil {
			return "", nil, errs.Wrap(errs.Internal, "git: list a commit's changes", err)
		}
		for _, ch := range rawChanges(out) {
			if theirs[ch.path+"\x00"+ch.blob] {
				line[i].swallowed++
				continue
			}
			line[i].own = append(line[i].own, ch)
		}
	}
	return base, line, nil
}

// rawChanges reads git's --raw -z output (":<mode> <mode> <blob> <blob>
// <status>" NUL path NUL …) as the changes it lists.
func rawChanges(out []byte) []treeChange {
	var list []treeChange
	tok := splitZ(out)
	for i := 0; i+1 < len(tok); i++ {
		head := strings.TrimLeft(tok[i], "\n")
		f := strings.Fields(head)
		if !strings.HasPrefix(head, ":") || len(f) != rawFields {
			continue
		}
		list = append(list, treeChange{mode: f[1], blob: f[3], path: tok[i+1]})
		i++
	}
	return list
}

// rawFields is the field count of a --raw line before its path.
const rawFields = 5

// swallowedBy is, for the commits on tip's own line that have one parent
// and hold rows of the remote, commit ─▶ how many (repair.go's header);
// empty for a clean clone.
func (b *Backend) swallowedBy(ctx context.Context, tip, remote string) (map[string]int, error) {
	if tip == "" || remote == "" {
		return nil, nil
	}
	_, line, err := b.ownLine(ctx, tip, remote)
	if err != nil {
		return nil, err
	}
	bad := map[string]int{}
	for _, c := range line {
		if !c.merge() && c.swallowed > 0 {
			bad[c.id] = c.swallowed
		}
	}
	return bad, nil
}

// repairSwallowed makes the clone's own line again without the rows of
// the remote its commits hold (repair.go's header) and moves the branch
// and the worktree there; remote is the fetched remote tip. It returns one
// line saying what it did, repairNothing for a clean clone. The caller
// holds the store lock, has set hand edits aside and merges remote next.
func (b *Backend) repairSwallowed(ctx context.Context, remote string) (string, error) {
	h, err := b.head(ctx)
	if err != nil || h == "" || remote == "" {
		return repairNothing, err
	}
	base, line, err := b.ownLine(ctx, h, remote)
	if err != nil {
		return "", err
	}
	taken := 0
	for _, c := range line {
		if !c.merge() {
			taken += c.swallowed
		}
	}
	if taken == 0 {
		return repairNothing, nil
	}
	backup := repairBackupPrefix + h[:min(len(h), shortCommitLen)]
	if _, err := b.git.run(ctx, call{dir: b.work, args: []string{"update-ref", backup, h}}); err != nil {
		return "", errs.Wrap(errs.Internal, "git: keep a backup of the local history", err)
	}
	next, made := base, 0
	idMap := map[string]string{} // a commit made again or dropped ─▶ where its work is now
	for _, c := range line {
		if len(c.own) == 0 {
			idMap[c.id] = next // a merge of the remote, or a commit with nothing of the clone's own
			continue
		}
		if c.parents[0] == next && c.swallowed == 0 && !c.merge() {
			next = c.id // untouched so far: the commit stays itself (a layer's base keeps its id)
			continue
		}
		tree, err := b.treeWith(ctx, next+"^{tree}", c.own)
		if err != nil {
			return "", err
		}
		m, err := b.metaOf(ctx, c.id)
		if err != nil {
			return "", err
		}
		if strings.HasPrefix(m.msg, batchSubject) {
			// a batch names its rows: count the ones it holds now
			msg, err := b.batchMessage(ctx, next, tree)
			if err != nil {
				return "", err
			}
			m.msg = b.cfg.withTrailers(ctx, msg)
		}
		n, err := b.commitTree(ctx, tree, []string{next}, m.msg, m.env)
		if err != nil {
			return "", err
		}
		idMap[c.id], next = n, n
		made++
	}
	layers, err := b.openLayerRefs(ctx, true)
	if err != nil {
		return "", err
	}
	if _, _, err := b.rebaseLayers(ctx, layers, idMap, h); err != nil {
		return "", err
	}
	if err := b.resetTo(ctx, next); err != nil {
		return "", err
	}
	return "repaired: " + strconv.Itoa(made) + " local commit(s) made again with only your own rows (" + strconv.Itoa(taken) +
		" file(s) that came from the remote taken out of them; none of your rows dropped); the old history is kept in this clone at " + backup, nil
}

// treeWith is tree with changes applied (a removed file dropped), built
// in a private index file so the clone's own index is untouched.
func (b *Backend) treeWith(ctx context.Context, tree string, changes []treeChange) (string, error) {
	gitDir, err := b.git.run(ctx, call{dir: b.work, args: []string{"rev-parse", "--absolute-git-dir"}})
	if err != nil {
		return "", errs.Wrap(errs.Internal, "git: locate the clone's git dir", err)
	}
	idx := filepath.Join(trimmed(gitDir), "lore-repair-index")
	defer func() { _ = os.Remove(idx) }() // a leftover is rebuilt by the next read-tree
	env := []string{"GIT_INDEX_FILE=" + idx}
	if _, err := b.git.run(ctx, call{dir: b.work, args: []string{"read-tree", tree}, env: env}); err != nil {
		return "", errs.Wrap(errs.Internal, "git: build a tree: "+stderrOf(err), err)
	}
	var in strings.Builder
	for _, c := range changes {
		mode := c.mode
		if c.removed() {
			mode = "0" // update-index --index-info: mode 0 removes the path
		}
		in.WriteString(mode + " " + c.blob + "\t" + c.path + "\x00")
	}
	if _, err := b.git.run(ctx, call{dir: b.work, args: []string{"update-index", "-z", "--index-info"}, env: env, stdin: []byte(in.String())}); err != nil {
		return "", errs.Wrap(errs.Internal, "git: build a tree: "+stderrOf(err), err)
	}
	out, err := b.git.run(ctx, call{dir: b.work, args: []string{"write-tree"}, env: env})
	if err != nil {
		return "", errs.Wrap(errs.Internal, "git: write a tree", err)
	}
	return trimmed(out), nil
}

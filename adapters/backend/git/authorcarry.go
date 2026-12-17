package git

// authorcarry.go — a row never reaches the store's remote without the
// actor that wrote it (devco:D-1057, bug hunt H-320).
//
// Every row names its writer (updated_by, else created_by: an act_ id),
// and the writer's first write to a store lands its actors row there, in a
// commit of its own. A clone rebuilt by hand (reset to the remote, then a
// cherry-pick of the row commits only) no longer holds that commit, and
// its push sent rows whose writer no reader of the store could name: a
// bare act_ id where "<person> via <tool>" belongs.
//
//	local commits (remote..tip)
//	  │ changed row files ─▶ their writers ─▶ no actors row at tip?
//	  ▼
//	carryAuthors (lore sync, a layer's landing)
//	  │ the actors row is in this clone's own history (any ref, the
//	  │ reflog) and adding it is the author's to do (the roster check
//	  │ passes: their own row or an agent of theirs)
//	  ▼                                   else
//	one commit "lore: actor register …"    ─▶ by who wrote the rows
//	on tip, pushed with the rows               (authorVerdict, below): kept
//	                                           on the machine with the fix,
//	                                           or sent with a line
//
// The else branch splits by who wrote the row (owner decision 14,
// devco:D-1063, bug hunt H-326; authorVerdict, decided in systemWrite and
// nowhere else):
//
//	a person's or an agent's own write   ─▶ nothing is pushed, the commits
//	(a note, rule, decision, task, a         stay local, and the sync names
//	batch apply, a promote, a landing)       the writer and what to run
//	                                         (AuthorFix), then lore sync
//	a system write (a migration, an      ─▶ the push goes out and the sync
//	adopt, a row move, a roster              says which writer has no
//	registration's own rows)                 actors row (the line above)
//
// Why system writes are a line and not a refusal: their rows legitimately
// name writers the store never held a row for (rows a migration, an adopt
// or a row move brings in keep their first writers; a roster write by an
// identity whose own row lives in another store), nobody at this machine
// can register those actors, and a refusal would keep those pushes on the
// machine for good. `lore doctor` (OrphanWriters) names every such writer
// with its rows and the repair.
//
// A store that keeps no actors rows at all (nothing to resolve a writer
// against) is left alone.

import (
	"bytes"
	"context"
	"encoding/json"
	"sort"
	"strconv"
	"strings"

	"github.com/thesatellite-ai/lore/logic/auditfill"
	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/model/ids"
)

// AuthorFix is what a person runs when rows name a writer that has no
// actors row and this clone's history does not hold it either: the actor
// is registered again, under the same id, and the next sync sends the
// rows a push kept back for it (authorVerdict). (Writing the row for a bare
// actor id is not it: such a row names no owner, and the roster check
// holds it back as a person added to the roster.)
const AuthorFix = "when it is an agent you started with a label, register it again under the same label: lore agent start --label <label> --yes (an agent lore detects by its tool registers itself at its next write to the store), then lore sync"

// missingWriter is one actor that rows of the local commits name as their
// writer while the store holds no actors row for it.
type missingWriter struct {
	// actor is the act_ id
	actor string
	// rows counts the changed row files it wrote; first is one of them
	rows  int
	first string
	// paths is every one of those row files, in the diff's order
	paths []string
}

// rowWriter is the part of a row file that names who wrote it.
type rowWriter struct {
	UpdatedBy   string `json:"updated_by"`
	UpdatedByID string `json:"updated_by_actor_id"`
	CreatedBy   string `json:"created_by"`
	CreatedByID string `json:"created_by_actor_id"`
}

// reservedWriter reports whether id is lore's reserved `unknown` actor
// (auditfill), which a migration from lore 0.1.17 writes as the creator
// and last writer of every row whose writer that version never recorded.
// No store holds, or could ever hold, an actors row for it, and every
// reader shows it as "unknown", so it is never a missing writer: the push
// guard holding it kept the first sync after every upgrade from 0.1.17 on
// the machine, with a repair nobody could run (devco:D-1094, H-358).
func reservedWriter(id string) bool {
	_, ok := auditfill.NameOf(id)
	return ok
}

// writer is the actor that wrote this version of the row: who updated it,
// else who created it (`lore doctor`'s actor_roster check reads the same).
func (w rowWriter) writer() string {
	for _, id := range []string{w.UpdatedBy, w.UpdatedByID, w.CreatedBy, w.CreatedByID} {
		if id != "" {
			return id
		}
	}
	return ""
}

// actorsDir is the folder of actors rows inside a store folder.
const actorsDir = actorsTable + "/"

// missingWriters lists, by id, the writers of the row files tip changes
// over remote (every row file of tip when remote is "") that have no
// actors row anywhere in tip's tree. It is empty for a store that keeps
// no actors rows.
func (b *Backend) missingWriters(ctx context.Context, remote, tip string) ([]missingWriter, error) {
	if b.mode != modeClone || tip == "" || tip == remote {
		return nil, nil
	}
	args := []string{"ls-tree", "-r", "-z", "--name-only", tip}
	if remote != "" {
		args = []string{"diff", "-z", "--name-only", "--no-renames", "--diff-filter=AM", remote, tip}
	}
	out, err := b.git.run(ctx, call{dir: b.work, args: args})
	if err != nil {
		return nil, errs.Wrap(errs.Internal, "git: list the rows a push would send", err)
	}
	var names []string
	for _, p := range strings.Split(string(out), "\x00") {
		if isRowFile(p) && tableOfPath(p) != actorsTable {
			names = append(names, tip+":"+p)
		}
	}
	if len(names) == 0 {
		return nil, nil
	}
	docs, err := b.readBlobs(ctx, names)
	if err != nil {
		return nil, err
	}
	by := map[string]*missingWriter{}
	for _, n := range names { // names' order, so first is the same on every run
		var w rowWriter
		if json.Unmarshal(docs[n], &w) != nil {
			continue
		}
		id := w.writer()
		if _, perr := ids.Parse[ids.Actor](id); perr != nil || reservedWriter(id) {
			continue // not an actor id, or the reserved `unknown`: no actors row could ever hold it
		}
		m := by[id]
		p := strings.TrimPrefix(n, tip+":")
		if m == nil {
			m = &missingWriter{actor: id, first: p}
			by[id] = m
		}
		m.rows++
		m.paths = append(m.paths, p)
	}
	if len(by) == 0 {
		return nil, nil
	}
	held, some, err := b.actorsAt(ctx, tip)
	if err != nil || !some {
		return nil, err
	}
	var missing []missingWriter
	for id, m := range by {
		if !held[id] {
			missing = append(missing, *m)
		}
	}
	sort.Slice(missing, func(i, j int) bool { return missing[i].actor < missing[j].actor })
	return missing, nil
}

// actorsAt is the set of actor ids that have an actors row in commit's
// tree, in any folder; some is false when the tree holds no actors row.
func (b *Backend) actorsAt(ctx context.Context, commit string) (held map[string]bool, some bool, err error) {
	out, err := b.git.run(ctx, call{dir: b.work, args: []string{"ls-tree", "-r", "-z", "--name-only", commit}})
	if err != nil {
		return nil, false, errs.Wrap(errs.Internal, "git: list the store's actors", err)
	}
	held = map[string]bool{}
	for _, p := range strings.Split(string(out), "\x00") {
		if isRowFile(p) && tableOfPath(p) == actorsTable {
			held[strings.TrimSuffix(p[strings.LastIndex(p, "/")+1:], ".json")] = true
		}
	}
	return held, len(held) > 0, nil
}

// lostActor finds the newest actors row of id in the clone's own history:
// every ref (backup refs too) and the reflog, so a commit a reset or a
// rebuilt branch left behind still counts. path is where the row sat,
// blob its content and commit the commit that wrote it; all "" when the
// clone never held one.
func (b *Backend) lostActor(ctx context.Context, id string) (path, blob, commit string, err error) {
	out, err := b.git.run(ctx, call{dir: b.work, args: []string{"log", "--all", "--reflog", "--diff-filter=AM", "-n", "1",
		"--format=%H", "--name-only", "--", ":(glob)**/" + actorsDir + id + ".json"}})
	if err != nil {
		return "", "", "", errs.Wrap(errs.Internal, "git: look for an actor's row in the clone's history", err)
	}
	f := strings.Fields(string(out))
	if len(f) < 2 {
		return "", "", "", nil
	}
	return f[1], b.blobAt(ctx, f[0], f[1]), f[0], nil
}

// carryAuthors puts, on h, one commit per writer missingWriters names
// whose actors row the clone's history still holds: the row as it was,
// with the author, committer and dates of the commit that wrote it (the
// registration made again, so the roster check reads the same author it
// accepted the first time). It moves the branch and those files there and
// returns the new tip and one line for the person ("" and h when nothing
// was carried). A row the roster check would hold back (another person's
// actor: only its owner or an admin adds it) is not carried; authorNote
// then names it.
func (b *Backend) carryAuthors(ctx context.Context, remote, h string) (string, string, error) {
	missing, err := b.missingWriters(ctx, remote, h)
	if err != nil || len(missing) == 0 {
		return h, "", err
	}
	// never widen who may add an actor: a carry is kept only when it adds
	// nothing the roster check holds back that the tip did not hold already
	was, err := b.authorityHold(ctx, h)
	if err != nil {
		return h, "", err
	}
	order, err := b.withTheirWriters(ctx, h, missing)
	if err != nil {
		return h, "", err
	}
	next := h
	var found, paths []string
	for _, m := range order {
		p, blob, from := m.path, m.blob, m.commit
		tree, terr := b.treeOf(ctx, next)
		if terr != nil {
			return h, "", terr
		}
		if tree, terr = b.withFile(ctx, tree, p, blob); terr != nil {
			return h, "", terr
		}
		meta, merr := b.metaOf(ctx, from)
		if merr != nil {
			return h, "", merr
		}
		c, cerr := b.commitTree(ctx, tree, []string{next}, "lore: "+actorRegisterWords+" "+m.id+trailersOf(meta.msg), meta.env)
		if cerr != nil {
			return h, "", cerr
		}
		now, aerr := b.authorityHold(ctx, c)
		if aerr != nil {
			return h, "", aerr
		}
		if was == "" && now != "" {
			continue // not this person's to add
		}
		next, found, paths = c, append(found, m.id), append(paths, p)
	}
	if len(found) == 0 {
		return h, "", nil
	}
	if _, err := b.git.run(ctx, call{dir: b.work, args: []string{"update-ref", "-m", "lore: actor register", "HEAD", next, h}}); err != nil {
		return h, "", errs.Wrap(errs.Internal, "git: move the branch to the actor's commit", err)
	}
	if _, err := b.git.run(ctx, call{dir: b.work, args: append([]string{"checkout", "--quiet", "HEAD", "--"}, paths...)}); err != nil {
		return next, "", errs.Wrap(errs.Internal, "git: put the actor's row into the store clone", err)
	}
	note := "sent the actor row of " + strings.Join(found, ", ") + " with your rows: they name it as their writer and the store did not hold it (found in this clone's history)"
	return next, note, nil
}

// lostRow is one actors row carryAuthors commits again.
type lostRow struct {
	id, path, blob, commit string
}

// maxWriterChain bounds how far withTheirWriters follows an actors row to
// its own writer (an agent's row written by another agent session, whose
// row a person wrote): deeper chains do not exist.
const maxWriterChain = 4

// withTheirWriters is the actors rows to commit again for missing, each
// after the row of its own writer when the store lacks that one too and
// the clone's history holds it: the roster check reads a row's writer, so
// an agent registered by another agent session goes in after that
// session's actor. Writers with no row in the history are left out.
func (b *Backend) withTheirWriters(ctx context.Context, tip string, missing []missingWriter) ([]lostRow, error) {
	held, _, err := b.actorsAt(ctx, tip)
	if err != nil {
		return nil, err
	}
	var order []lostRow
	queued := map[string]bool{}
	var add func(id string, depth int) error
	add = func(id string, depth int) error {
		if queued[id] || held[id] || depth > maxWriterChain {
			return nil
		}
		queued[id] = true
		p, blob, from, err := b.lostActor(ctx, id)
		if err != nil || p == "" || blob == "" {
			return err
		}
		docs, err := b.readBlobs(ctx, []string{from + ":" + p})
		if err != nil {
			return err
		}
		var w rowWriter
		if json.Unmarshal(docs[from+":"+p], &w) == nil && w.writer() != id {
			if err := add(w.writer(), depth+1); err != nil {
				return err
			}
		}
		order = append(order, lostRow{id: id, path: p, blob: blob, commit: from})
		return nil
	}
	for _, m := range missing {
		if err := add(m.actor, 0); err != nil {
			return nil, err
		}
	}
	return order, nil
}

// trailersOf is the trailer block of a commit message (its last paragraph
// when every line of it is "Key: value"), led by a blank line; "" when the
// message has none. The carried commit keeps the first one's trailers:
// they say which agent session wrote the row, and the roster check reads
// the row's writer against them.
func trailersOf(msg string) string {
	msg = strings.TrimRight(msg, "\n")
	i := strings.LastIndex(msg, "\n\n")
	if i < 0 {
		return ""
	}
	block := msg[i+2:]
	for _, line := range strings.Split(block, "\n") {
		key, _, ok := strings.Cut(line, ": ")
		if !ok || key == "" || strings.ContainsAny(key, " \t") {
			return ""
		}
	}
	return "\n\n" + block
}

// authorNote is one line for the person when rows that a push sends name
// a writer with no actors row in the store and the rows are a system
// writer's (missing: what authorVerdict let through): the actor, how many
// rows, and what to run; "" when missing is empty.
func authorNote(missing []missingWriter) string {
	if len(missing) == 0 {
		return ""
	}
	first := missing[0]
	line := strconv.Itoa(first.rows) + " row(s) sent name " + first.actor + " as their writer (one of them: " + first.first + "), and the store holds no actor row for it, so readers see that id instead of a name"
	if len(missing) > 1 {
		line += " (" + strconv.Itoa(len(missing)-1) + " more such writer(s); lore doctor lists them)"
	}
	return line + ". To put it back: " + AuthorFix
}

// Subjects of the commits a system writer makes (systemWrite): the op
// words subject puts after "lore: " for migrate.run, store.adopt and
// row.move, and the title of a move of many rows.
const (
	migrateSubject = "lore: migrate "
	adoptSubject   = "lore: store adopt "
	rowMoveSubject = "lore: row move "
	// movedSubject leads the title of a move of many rows (engine: "move N
	// row(s) from <store> to <store>").
	movedSubject = "lore: move "
)

// layoutSubjects are the commits that move a store's rows to a new layout
// (flatten.go, personalflatten.go): a migration's own commits, which
// rename row files and change no writer. Without them the first sync
// after an upgrade from lore 0.1.17 judged every moved row as written
// here (devco:D-1094, H-358).
var layoutSubjects = []string{FlattenSubject, StoreDirSubject, PersonalFlattenSubject}

// registrationTables are the tables whose rows lore writes for a roster
// registration, beside the actors rows themselves: the folder's project
// row made at its first write and the machine's row.
var registrationTables = map[string]bool{projectsTable: true, "machines": true}

// systemWrite is the one place that says whether a row a push sends was
// written by a system writer, whose push only warns when the row's writer
// has no actors row, or by a person or an agent, whose push is kept back
// until the actor is registered (owner decision 14, devco:D-1063). table
// is the row's table and subject the subject of the newest local commit
// that changed the row file ("" when no local commit did: the row is the
// result of merging the remote in, so its writer came from there).
//
// System writers, each because its rows keep writers this machine cannot
// register:
//   - a roster registration's own rows (registrationTables), written by an
//     identity whose own actors row may live in another store;
//   - a migration (`lore migrate run`) and the layout commits it makes
//     (layoutSubjects), an adopt (`lore store adopt`) and a row move
//     (`lore row move`): the rows keep their first writers;
//   - a batch commit of lore's squash: its commits were judged before the
//     fold (syncClone asks before squashOnto), so a batch a push could not
//     send is not judged a second time without the subjects that said
//     what wrote its rows;
//   - a merge of the remote's rows.
//
// Anything else is a person's or an agent's own write: a note, rule,
// decision or task, a batch apply, a promote, a layer's landing, and a
// commit made by hand.
func systemWrite(table, subject string) bool {
	if registrationTables[table] || subject == "" {
		return true
	}
	for _, p := range append([]string{migrateSubject, adoptSubject, rowMoveSubject, movedSubject}, layoutSubjects...) {
		if strings.HasPrefix(subject, p) {
			return true
		}
	}
	// the squash's "lore: batch 3 rows …", never a person's "lore: batch
	// apply: …"
	rest, ok := strings.CutPrefix(subject, batchSubject)
	return ok && rest != "" && rest[0] >= '0' && rest[0] <= '9'
}

// subjectSep leads each commit's subject in localSubjects' git log.
const subjectSep = "\x01"

// localSubjects maps every file the commits of tip that are not on remote
// changed to the subject of the newest of them that did (merges, which
// list no file, left out); every commit of tip when remote is "".
func (b *Backend) localSubjects(ctx context.Context, remote, tip string) (map[string]string, error) {
	args := []string{"-c", "core.quotePath=false", "log", "--no-renames", "--name-only", "--format=" + subjectSep + "%s", tip}
	if remote != "" {
		args = append(args, "--not", remote)
	}
	out, err := b.git.run(ctx, call{dir: b.work, args: args})
	if err != nil {
		return nil, errs.Wrap(errs.Internal, "git: read the local commits of the rows a push would send", err)
	}
	by := map[string]string{}
	for _, c := range strings.Split(string(out), subjectSep)[1:] { // newest first
		lines := strings.Split(c, "\n")
		for _, p := range lines[1:] {
			if _, seen := by[p]; p != "" && !seen {
				by[p] = lines[0]
			}
		}
	}
	return by, nil
}

// authorVerdict judges the rows tip sends over remote whose writer has no
// actors row in the store (what carryAuthors could not add). held is why
// the push must not run, "" to let it go: a person's or an agent's own
// write names such a writer (systemWrite says which rows are those); it
// names the writer, the count, the commits kept and the fix. note is the
// line a push that goes out says about the system writers' rows
// (authorNote), "" when every writer resolves. local is the tip whose
// commits made the rows (tip itself, except for a partial send, whose one
// commit stands for the local branch's).
func (b *Backend) authorVerdict(ctx context.Context, remote, tip, local string) (held, note string, err error) {
	missing, err := b.missingWriters(ctx, remote, tip)
	if err != nil || len(missing) == 0 {
		return "", "", err
	}
	subjects, err := b.localSubjects(ctx, remote, local)
	if err != nil {
		return "", "", err
	}
	var own, system []missingWriter
	for _, m := range missing {
		o := missingWriter{actor: m.actor}
		for _, p := range m.paths {
			if systemWrite(tableOfPath(p), subjects[p]) {
				continue
			}
			if o.rows++; o.first == "" {
				o.first = p
			}
		}
		if o.rows == 0 {
			system = append(system, m)
			continue
		}
		own = append(own, o)
	}
	if len(own) == 0 {
		return "", authorNote(system), nil
	}
	args := []string{"rev-list", "--count", local}
	if remote != "" {
		args = append(args, "--not", remote)
	}
	n, err := b.git.run(ctx, call{dir: b.work, args: args})
	if err != nil {
		return "", "", errs.Wrap(errs.Internal, "git: count the local commits kept back", err)
	}
	first := own[0]
	held = strconv.Itoa(first.rows) + " row(s) to send name " + first.actor + " as their writer (one of them: " + first.first + "), the store holds no actor row for it and this machine's copy of the store has none in its history, so everyone would see that id instead of a name"
	if len(own) > 1 {
		held += " (" + strconv.Itoa(len(own)-1) + " more such writer(s))"
	}
	return held + "; " + trimmed(n) + " local commit(s) kept on this machine, not pushed. To send them: " + AuthorFix, "", nil
}

// OrphanWriter is one actor that rows of the store name as their creator
// or last writer while no folder of the store holds its actors row.
type OrphanWriter struct {
	// Actor is the act_ id.
	Actor string
	// Rows counts the row files that name it.
	Rows int
	// InHistory is true when this clone's own history still holds the
	// actor's row (a sync from here can send it again).
	InHistory bool
}

// writerGrep matches a row file's writer fields (canonical row JSON: one
// field per line).
const writerGrep = `"(created_by|updated_by|created_by_actor_id|updated_by_actor_id)": *"act_[0-9a-f]+"`

// OrphanWriters lists, by id, the actors the row files at the clone's HEAD
// name as creator or last writer that have no actors row in any folder of
// the store, for `lore doctor` (devco:D-1057). Empty for a store with no
// actors rows, in repo mode and for an unborn clone. One git grep reads
// every row, so a large store costs one process, not one read per row.
func (b *Backend) OrphanWriters(ctx context.Context) ([]OrphanWriter, error) {
	if b.mode != modeClone {
		return nil, nil
	}
	h, err := b.head(ctx)
	if err != nil || h == "" {
		return nil, err
	}
	held, some, err := b.actorsAt(ctx, h)
	if err != nil || !some {
		return nil, err
	}
	// each match is "<commit>:<path>\0<match>", one per line, read as a
	// stream: only the orphans' paths are kept. Why (bug hunt H-274,
	// devco:D-1118): the whole output was held, then split into a string
	// per line: 53 MB of output and ~150 MB live at 100k commits (125k
	// rows), ten times that at 1M, in every lore doctor.
	rows := map[string]map[string]bool{}
	err = b.git.stream(ctx, call{dir: b.work, args: []string{"grep", "-z", "-o", "-E", "-e", writerGrep, h, "--", "*.json"}}, '\n', func(line []byte) error {
		name, match, ok := bytes.Cut(line, []byte{0})
		p := strings.TrimPrefix(string(name), h+":")
		if !ok || !isRowFile(p) || tableOfPath(p) == actorsTable {
			return nil
		}
		id := strings.Trim(string(match[bytes.LastIndexByte(match, ':')+1:]), ` "`)
		if held[id] || reservedWriter(id) {
			return nil
		}
		if rows[id] == nil {
			rows[id] = map[string]bool{}
		}
		rows[id][p] = true
		return nil
	})
	if err != nil {
		if code, ran := exitCode(err); ran && code == 1 {
			return nil, nil // git grep: no match
		}
		return nil, errs.Wrap(errs.Internal, "git: read the store's writers", err)
	}
	list := make([]OrphanWriter, 0, len(rows))
	for id, paths := range rows {
		p, _, _, lerr := b.lostActor(ctx, id)
		if lerr != nil {
			return nil, lerr
		}
		list = append(list, OrphanWriter{Actor: id, Rows: len(paths), InHistory: p != ""})
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Actor < list[j].Actor })
	return list, nil
}

// RestoreWriters commits, on the clone's HEAD, the actors row of every
// orphan writer whose row this clone's history holds and that the roster
// check lets this person add (carryAuthors over the whole store), under
// the store lock; the next sync pushes it. It returns carryAuthors' line,
// "" when nothing could be restored.
func (b *Backend) RestoreWriters(ctx context.Context) (note string, err error) {
	if b.mode != modeClone {
		return "", nil
	}
	lock, err := b.root.Lock(ctx)
	if err != nil {
		return "", err
	}
	defer func() { err = releaseKeep(err, lock) }()
	h, err := b.head(ctx)
	if err != nil || h == "" {
		return "", err
	}
	_, note, err = b.carryAuthors(ctx, "", h)
	return note, err
}

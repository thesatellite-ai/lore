package wire

// handedit_guard.go — what the pick-up never takes as a hand delete (bug
// hunt H-322, devco:D-1059): after a hand `git reset origin/main` in a
// store clone every row the remote had added was missing from the working
// tree, the pick-up read each as "deleted by hand", moved it to the trash
// and pushed that: teammates' rows were gone for everyone.
//
//	pickUpCheckout (store lock held, before anything is unstaged)
//	   ─▶ settleHandReset: HEAD moved by a hand reset ─▶ the files the reset
//	      left behind are put as HEAD holds them (gitbackend.SettleHandReset
//	      decides from the reflog and three commits), said in one line
//	   ─▶ guardHandChanges over the row files edited or deleted by hand
//	      (bug hunt H-325, devco:D-1062: `git checkout <old commit> -- .`
//	      wrote old contents over many row files and each was adopted as a
//	      hand edit and pushed):
//	        every row written by the person (or an agent of theirs) and at
//	        most handChangeLimit of them, edits and deletes together ─▶
//	        lore's edit or delete, as documented
//	        a row someone else wrote, or more than the limit ─▶ nothing of
//	        the clone is adopted: one line with the count, the files and
//	        both ways on, and the files stay as the person left them
//	          lore sync --accept-hand ─▶ the guard steps aside: each change
//	             goes through the engine's edit and delete rules for its row
//	          lore sync --drop-hand   ─▶ each edited or deleted row file is
//	             put back as HEAD holds it
//	      the same guard runs wherever hand changes are adopted (the open
//	      of every command, sync, sync --repair, store push)
//
// A changed or missing file alone is never enough to change a row someone
// else wrote.

import (
	"context"
	"os"
	"strconv"
	"strings"

	gitbackend "github.com/thesatellite-ai/lore/adapters/backend/git"
	"github.com/thesatellite-ai/lore/engine"
	"github.com/thesatellite-ai/lore/model/ids"
	"github.com/thesatellite-ai/lore/model/row"
	opssync "github.com/thesatellite-ai/lore/ops/sync"
	"github.com/thesatellite-ai/lore/schema"
	"github.com/thesatellite-ai/lore/store"
)

const (
	// handChangeLimit is how many row files edited or deleted by hand in
	// one store clone the pick-up takes at once (edits and deletes counted
	// together); more is a bulk change of files (a reset, a checkout of an
	// old commit, an `rm -r`), never taken for a decision (owner decision
	// 13b, bug hunt H-325).
	handChangeLimit = 3
	// handListMax is how many files a line of this file lists by name.
	handListMax = 5
)

// settleHandReset puts back what a hand `git reset` left in co's working
// tree and says so. changed reports that files were touched, so the caller
// reads the hand changes again; ok false: it could not be done (said), and
// the pick-up must not go on over files it cannot judge.
func (st *state) settleHandReset(ctx context.Context, co *handCheckout, say func(string)) (changed, ok bool) {
	res, err := co.gb.SettleHandReset(ctx)
	if err != nil {
		say(handLinePrefix + "could not look for hand edits in " + co.dir + ": " + err.Error())
		return false, false
	}
	n := len(res.Restored) + len(res.Removed)
	if n == 0 {
		return false, true
	}
	say(handResetLine(co.dir, res))
	return true, true
}

// handResetLine is the line said when a hand reset's leftovers were put
// back: the clone, both commits, the count and the first files.
func handResetLine(dir string, res gitbackend.HandReset) string {
	n := len(res.Restored) + len(res.Removed)
	line := handLinePrefix + "store clone " + dir + ": HEAD was moved by hand (git reset from " + shortCommit(res.From) + " to " + shortCommit(res.To) + ") and " + handFileCount(n) + " still held the old commit's state; put back as commit " + shortCommit(res.To) + " holds them (" + strconv.Itoa(len(res.Restored)) + " restored, " + strconv.Itoa(len(res.Removed)) + " removed), no row deleted or edited from them"
	listed := 0
	for _, p := range res.Restored {
		if listed == handListMax {
			break
		}
		line += "\n  restored " + p
		listed++
	}
	for _, p := range res.Removed {
		if listed == handListMax {
			break
		}
		line += "\n  removed " + p + " (deleted in commit " + shortCommit(res.To) + ")"
		listed++
	}
	if n > listed {
		line += "\n  … and " + strconv.Itoa(n-listed) + " more"
	}
	return line
}

// handFileCount is "1 file" / "N files".
func handFileCount(n int) string {
	if n == 1 {
		return "1 file"
	}
	return strconv.Itoa(n) + " files"
}

// handHeldChange is one hand edit or hand delete the guard looked at.
type handHeldChange struct {
	c gitbackend.HandChange
	// fields are the changed fields of an edit (nil for a delete, or for a
	// file lore cannot read as a row).
	fields []string
	// own: the row was written by the person or an agent of theirs.
	own bool
}

// what is "edited" or "deleted" (opssync.HandEdited / HandDeleted).
func (h handHeldChange) what() string {
	if h.c.Kind == gitbackend.HandDeleted {
		return opssync.HandDeleted
	}
	return opssync.HandEdited
}

// guardHandChanges decides what the pick-up does with the row files of co
// edited or deleted by hand (see the file comment). ok false: they are
// held (said, nothing of this clone is adopted in this run). Otherwise the
// returned changes go on: all of them, or after `lore sync --drop-hand`
// the ones left once every edit and delete was put back as HEAD holds it.
// Why: old contents written over many row files (`git checkout <old
// commit> -- .`) or a change to a row someone else wrote is no proof of a
// decision, and adopted it is pushed to everyone (bug hunt H-325).
func (st *state) guardHandChanges(ctx context.Context, co *handCheckout, rows []gitbackend.HandChange, say func(string)) ([]gitbackend.HandChange, bool) {
	ask := handAskOf(ctx)
	if ask.mode() == handAccept {
		return rows, true // asked for: each row still passes the engine's edit and delete rules
	}
	var changed []handHeldChange
	mine := map[store.Source]map[ids.ID[ids.Actor]]bool{}
	foreign := 0
	for _, c := range rows {
		if c.Kind == gitbackend.HandAdded {
			continue
		}
		src, open := co.places[c.Folder]
		if !open {
			continue // not open here: the pick-up says it waits
		}
		h := handHeldChange{c: c}
		if c.Kind != gitbackend.HandDeleted {
			var is bool
			if h.fields, is = handEditFields(c); !is {
				continue // no field changed: put back by the pick-up, no hand change
			}
		}
		if _, read := mine[src]; !read {
			mine[src] = st.ownActors(ctx, src)
		}
		base, err := row.Decode(c.Base)
		h.own = err == nil && mine[src][base.CreatedBy]
		if !h.own {
			foreign++
		}
		changed = append(changed, h)
	}
	if len(changed) == 0 {
		return rows, true
	}
	if ask.mode() == handDrop {
		return st.dropHandChanges(ctx, co, rows, changed, say), true
	}
	if foreign == 0 && len(changed) <= handChangeLimit {
		return rows, true
	}
	ask.hold(co.dir, changed)
	say(handHeldLine(co.dir, changed, foreign))
	return nil, false
}

// handEditFields names the fields the edited file c changes against the
// last commit; changed is false only when both read as rows and no field
// differs (a file that does not read counts as changed).
func handEditFields(c gitbackend.HandChange) (fields []string, changed bool) {
	b, err := os.ReadFile(c.Abs)
	if err != nil {
		return nil, true
	}
	h, err := decodeHand(c, b)
	if err != nil {
		return nil, true
	}
	base, err := row.Decode(c.Base)
	if err != nil {
		return nil, true
	}
	fields = engine.PickUpChanged(base, h)
	return fields, len(fields) > 0
}

// dropHandChanges puts every edited or deleted row file of changed back as
// the last commit holds it (`lore sync --drop-hand`) and says so; the
// changes it did not touch (files added by hand) are returned.
func (st *state) dropHandChanges(ctx context.Context, co *handCheckout, rows []gitbackend.HandChange, changed []handHeldChange, say func(string)) []gitbackend.HandChange {
	dropped := map[string]bool{}
	var failed []string
	for _, h := range changed {
		if err := co.gb.RestoreHead(ctx, h.c); err != nil {
			failed = append(failed, h.c.Abs+": "+err.Error())
			continue
		}
		dropped[h.c.Path] = true
	}
	line := handLinePrefix + "dropped " + handChangeCount(len(dropped)) + " made by hand in store clone " + co.dir + ": each row file is as commit " + shortCommit(co.gb.HeadCommit(ctx)) + " holds it again; no row was edited, deleted or pushed from them"
	for _, f := range failed {
		line += "\n  could not put back " + f
	}
	say(line)
	rest := make([]gitbackend.HandChange, 0, len(rows))
	for _, c := range rows {
		if !dropped[c.Path] {
			rest = append(rest, c)
		}
	}
	return rest
}

// handChangeCount is "1 change" / "N changes".
func handChangeCount(n int) string {
	if n == 1 {
		return "1 change"
	}
	return strconv.Itoa(n) + " changes"
}

// ownActors is the set of actors whose rows in store src count as the
// person's own: the open's actor, the person's identity in that store's
// org, the owner of the running agent, and every agent the roster of src
// records as owned by one of them.
func (st *state) ownActors(ctx context.Context, src store.Source) map[ids.ID[ids.Actor]]bool {
	own := map[ids.ID[ids.Actor]]bool{}
	add := func(id ids.ID[ids.Actor]) {
		if !id.IsZero() {
			own[id] = true
		}
	}
	add(st.actor)
	add(st.agentOwner)
	if w, ok := st.storeWho[src]; ok {
		add(w.id)
	}
	actors, err := st.eng.List(ctx, src, schema.TableActors)
	if err != nil {
		return own // no roster to read: only the person's own ids count
	}
	for _, r := range actors {
		if r.Deleted {
			continue
		}
		owner, perr := ids.Parse[ids.Actor](fieldText(r, rosterFieldOwner))
		if perr != nil || !own[owner] {
			continue
		}
		if id, ierr := ids.As[ids.Actor](r.ID); ierr == nil {
			add(id)
		}
	}
	return own
}

// handHeldLine is the line of the hand edits and hand deletes of the clone
// at dir that were held: the count, why, the first files, where all are
// listed, and the command that accepts them and the one that drops them.
func handHeldLine(dir string, held []handHeldChange, foreign int) string {
	n := len(held)
	edited := 0
	for _, h := range held {
		if h.c.Kind != gitbackend.HandDeleted {
			edited++
		}
	}
	why := "more than " + strconv.Itoa(handChangeLimit) + " at once"
	switch {
	case foreign > 0 && n > handChangeLimit:
		why += ", " + strconv.Itoa(foreign) + " of them written by someone else"
	case foreign == n && n == 1:
		why = "written by someone else"
	case foreign > 0:
		why = strconv.Itoa(foreign) + " of them written by someone else"
	}
	line := handLinePrefix + "hand changes held: " + handRowFileCount(n) + " changed by hand in store clone " + dir + " (" + strconv.Itoa(edited) + " edited, " + strconv.Itoa(n-edited) + " deleted; " + why + "); no row was edited, deleted, moved to the trash or pushed, and the files are as you left them. A change made by hand is taken on its own only for rows you wrote yourself, at most " + strconv.Itoa(handChangeLimit) + " at a time"
	for i, h := range held {
		if i == handListMax {
			break
		}
		what := h.what() + " " + rowName(h.c)
		if len(h.fields) > 0 {
			what += " (" + strings.Join(h.fields, ", ") + ")"
		}
		line += "\n  " + what + ": " + h.c.Abs
	}
	if n > handListMax {
		line += "\n  … and " + strconv.Itoa(n-handListMax) + " more (git -C " + dir + " status --short lists them; " + HandListCommand + " carries every one in " + handListField + ")"
	}
	line += "\n  next: accept " + oneOrMany(n, "it", "them") + ", each through lore's own edit and delete rules for that row: " + HandAcceptCommand
	return line + "\n  or drop " + oneOrMany(n, "it", "them") + ", each row file put back as the last commit holds it: " + HandDropCommand
}

// handRowFileCount is "1 row file was" / "N row files were".
func handRowFileCount(n int) string {
	if n == 1 {
		return "1 row file was"
	}
	return strconv.Itoa(n) + " row files were"
}

// oneOrMany is one for n == 1, else many.
func oneOrMany(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

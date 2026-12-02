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
//	   ─▶ guardHandDeletes over the files still missing (moves taken out):
//	        every row written by the person (or an agent of theirs) and at
//	        most handDeleteLimit of them ─▶ lore's delete, as documented
//	        a row someone else wrote, or more than the limit ─▶ none is
//	        deleted: one refusal naming the count, the files and both ways
//	        on (bring them back with git, or lore's own delete command,
//	        which asks the store's delete rules)
//
// A missing file alone is never enough to delete a row someone else wrote.

import (
	"context"
	"strconv"
	"strings"

	gitbackend "github.com/thesatellite-ai/lore/adapters/backend/git"
	"github.com/thesatellite-ai/lore/model/ids"
	"github.com/thesatellite-ai/lore/model/row"
	"github.com/thesatellite-ai/lore/schema"
	"github.com/thesatellite-ai/lore/store"
)

const (
	// handDeleteLimit is how many row files deleted by hand in one store
	// clone the pick-up turns into deletes at once; more is a bulk loss of
	// files (a reset, a checkout, an `rm -r`), never taken for a decision.
	handDeleteLimit = 3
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

// guardHandDeletes takes the deleted files out of rows when they must not
// become deletes (see the file comment) and says why; the other changes
// are returned as they are. Why: a file missing from the working tree is
// no proof a person decided to delete someone else's row.
func (st *state) guardHandDeletes(ctx context.Context, co *handCheckout, rows []gitbackend.HandChange, say func(string)) []gitbackend.HandChange {
	var deleted []gitbackend.HandChange
	for _, c := range rows {
		if c.Kind == gitbackend.HandDeleted {
			deleted = append(deleted, c)
		}
	}
	if len(deleted) == 0 {
		return rows
	}
	mine := map[store.Source]map[ids.ID[ids.Actor]]bool{}
	foreign := 0
	for _, c := range deleted {
		src, open := co.places[c.Folder]
		if !open {
			continue // not open here: the pick-up says it waits
		}
		if _, read := mine[src]; !read {
			mine[src] = st.ownActors(ctx, src)
		}
		if base, err := row.Decode(c.Base); err != nil || !mine[src][base.CreatedBy] {
			foreign++
		}
	}
	if foreign == 0 && len(deleted) <= handDeleteLimit {
		return rows
	}
	say(handDeleteRefusal(co.dir, deleted, foreign))
	rest := make([]gitbackend.HandChange, 0, len(rows)-len(deleted))
	for _, c := range rows {
		if c.Kind != gitbackend.HandDeleted {
			rest = append(rest, c)
		}
	}
	return rest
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

// handDeleteRefusal is the line of row files missing from the clone at dir
// that were not taken as deletes: the count, how many are other people's,
// the files, and both next steps.
func handDeleteRefusal(dir string, deleted []gitbackend.HandChange, foreign int) string {
	n := len(deleted)
	why := "more than " + strconv.Itoa(handDeleteLimit) + " at once"
	switch {
	case foreign > 0 && n > handDeleteLimit:
		why += ", " + strconv.Itoa(foreign) + " of them written by someone else"
	case foreign == n && n == 1:
		why = "written by someone else"
	case foreign > 0:
		why = strconv.Itoa(foreign) + " of them written by someone else"
	}
	line := handLinePrefix + "hand delete refused: " + handRowFileCount(n) + " missing from store clone " + dir + " (" + why + "); no row was deleted, moved to the trash or pushed. A file deleted by hand deletes its row only for rows you wrote yourself, at most " + strconv.Itoa(handDeleteLimit) + " at a time"
	paths := make([]string, 0, n)
	for i, c := range deleted {
		if i < handListMax {
			line += "\n  missing " + rowName(c) + ": " + c.Abs
		}
		paths = append(paths, c.Path)
	}
	if n > handListMax {
		line += "\n  … and " + strconv.Itoa(n-handListMax) + " more (git -C " + dir + " ls-files --deleted lists them)"
	}
	back := "git -C " + dir + " checkout -- " + strings.Join(paths, " ")
	if n > handListMax {
		back = "git -C " + dir + " checkout -- . (that also drops every other change in the clone that is not committed)"
	}
	line += "\n  next: bring the " + oneOrMany(n, "file", "files") + " back: " + back
	del := "the delete command of its kind"
	if noun := tableNoun(deleted[0].Table); noun != "" {
		del = "lore " + noun + " delete --id " + deleted[0].ID.String()
	}
	return line + "\n  or delete a row with lore, which checks who may delete it: " + del
}

// handRowFileCount is "1 row file is" / "N row files are".
func handRowFileCount(n int) string {
	if n == 1 {
		return "1 row file is"
	}
	return strconv.Itoa(n) + " row files are"
}

// oneOrMany is one for n == 1, else many.
func oneOrMany(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

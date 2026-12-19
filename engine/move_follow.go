package engine

// Rows that belong to a row move with it (devco:D-1161, hunt H-422).
// `lore move` took a note to its new place and left behind the rows that
// exist only for it: the secret_allows that approve a key-shaped value in
// it, its comments, the commits linked to it and the links it starts. The
// new place then held no allow for the note (its hook and lore lint
// flagged a value already answered), and the old place kept allows and
// comments of a row it no longer had.
//
//	MoveWith(owner) one row
//	  copy written at to ─► the followers in the owner's old place as one
//	  batch: MoveMany (same ids, same checks, tombstones where they were;
//	  their own followers with them) ─► the owner's old copy tombstoned
//	MoveMany(owners) bulk
//	  the followers join the batch after their owners (one write at to,
//	  one per source, the secret pre-scan covers them too)
//
// A follower is a row of a followRule table whose owner field holds the
// moved row's id, live in the owner's old place. Into a client repo only
// the secret allows follow (the row's value needs its approval there, as
// a create there records one); comments, commit links and links are our
// side's notes about the row and stay where they are, and the move says
// so (W_FOLLOWERS_KEPT). A file allow (`secrets allow --file`, path set)
// approves a repo file, not the row: it stays. An allow names one row, so
// it never covers both a moved and a kept row.

import (
	"context"
	"slices"
	"strconv"
	"strings"

	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/model/ids"
	"github.com/thesatellite-ai/lore/model/row"
	"github.com/thesatellite-ai/lore/schema"
	"github.com/thesatellite-ai/lore/store"
)

// Warning codes of the rows that follow a moved row (devco:D-1161).
const (
	// WarnFollowersMoved names the rows that moved with a moved row.
	WarnFollowersMoved WarnCode = "W_FOLLOWERS_MOVED"
	// WarnFollowersKept names the rows that stayed in the old place
	// because a client repo does not take them.
	WarnFollowersKept WarnCode = "W_FOLLOWERS_KEPT"
)

// allowPath is secret_allows.path, set only on a file entry.
const allowPath = "path"

// followRule is one kind of row that exists for another row.
type followRule struct {
	table row.Table
	// field holds the owner's id.
	field string
	// noun is how a move's line names such rows (singular).
	noun string
	// client: the rows follow into a client repo too.
	client bool
}

// followRules are the kinds that follow their owner, in the order they
// move (after the owner).
var followRules = []followRule{
	{table: schema.TableSecretAllows, field: allowRowID, noun: "secret allow", client: true},
	{table: schema.TableComments, field: schema.FieldEntityID, noun: "comment"},
	{table: schema.TableCommitLinks, field: schema.FieldEntityID, noun: "commit link"},
	{table: schema.TableKnowledgeRefs, field: "src_id", noun: "link"},
}

// follows reports whether r is a follower under rule (a file allow is
// not: it approves a repo file).
func (f followRule) follows(r row.Row) bool {
	return f.table != schema.TableSecretAllows || fieldString(r, allowPath) == ""
}

// fieldString is r's field f as text ("" when absent or nil).
func fieldString(r row.Row, f string) string {
	if v, ok := r.Fields[f]; ok && v != nil {
		return v.String()
	}
	return ""
}

// follower is one row that follows an owner.
type follower struct {
	ref  Ref
	rule followRule
}

// followersIn maps each owner id in owners to the live rows of src that
// follow it, rule by rule (only the rules into client when client). A
// table this engine does not register has no followers.
func (e *Engine) followersIn(ctx context.Context, src store.Source, owners map[ids.AnyID]bool, client bool) (map[ids.AnyID][]follower, error) {
	out := map[ids.AnyID][]follower{}
	for _, rule := range followRules {
		if client && !rule.client {
			continue
		}
		if _, err := e.tableDef(rule.table); err != nil {
			continue
		}
		rs, err := e.List(ctx, src, rule.table)
		if err != nil {
			return nil, errs.Prefix("the rows that move with the moved rows ("+string(rule.table)+" in "+string(src)+")", err)
		}
		for _, r := range rs {
			id, perr := ids.ParseAny(fieldString(r, rule.field))
			if perr != nil || !owners[id] || id == r.ID || !rule.follows(r) {
				continue
			}
			out[id] = append(out[id], follower{ref: Ref{Store: src, Table: r.Table, ID: r.ID}, rule: rule})
		}
	}
	return out, nil
}

// keptFollowers counts, for a move into a client repo, the rows of src
// that follow owner in every other place but stay here (the rules that do
// not follow into a client), by noun.
func (e *Engine) keptFollowers(ctx context.Context, src store.Source, owner ids.AnyID) ([]string, error) {
	all, err := e.followersIn(ctx, src, map[ids.AnyID]bool{owner: true}, false)
	if err != nil {
		return nil, err
	}
	var kept []follower
	for _, f := range all[owner] {
		if !f.rule.client {
			kept = append(kept, f)
		}
	}
	return followerCounts(kept), nil
}

// followerCounts are "2 comments", "1 secret allow" … of fs, in rule order.
func followerCounts(fs []follower) []string {
	var out []string
	for _, rule := range followRules {
		n := 0
		for _, f := range fs {
			if f.rule.table == rule.table {
				n++
			}
		}
		if n > 0 {
			noun := rule.noun
			if n > 1 {
				noun += "s"
			}
			out = append(out, strconv.Itoa(n)+" "+noun)
		}
	}
	return out
}

// moveFollowers moves the followers of cur (just copied from src to to)
// to to, before cur's old copy is removed, so an interrupted move leaves
// them beside cur's old copy, where the same move run again finds them.
// They move as one batch (MoveMany: each row's one-row move, same ids,
// the checks of a write at to, one write at to and one tombstone write
// in src), their own followers with them. The moved rows land in w.Also;
// one line says what moved or, into a client repo, what stayed. In a bulk
// move (MoveMany) the followers are in the batch already: nothing to do.
func (e *Engine) moveFollowers(ctx context.Context, src, to store.Source, client bool, cur row.Row, opt MoveOptions, w *Written) error {
	if tombStageOf(ctx) != nil {
		return nil
	}
	fs, err := e.followersIn(ctx, src, map[ids.AnyID]bool{cur.ID: true}, client)
	if err != nil {
		return err
	}
	if len(fs[cur.ID]) > 0 {
		refs := make([]Ref, len(fs[cur.ID]))
		for i, f := range fs[cur.ID] {
			refs[i] = f.ref
		}
		got, merr := e.MoveMany(ctx, refs, to, MoveOptions{DropInternal: opt.DropInternal})
		if merr != nil {
			return errs.Prefix(""+cur.ID.String()+" is in "+string(to)+" now, but the rows that belong to it (its "+strings.Join(followerCounts(fs[cur.ID]), ", ")+") did not move with it", merr).
				WithHint("fix the cause, then run the same move again: it moves them and removes the old copy")
		}
		for _, fw := range got.Rows {
			w.Also = append(w.Also, Changed{Store: to, Row: fw.Row})
			for _, wn := range fw.Warnings {
				if wn.Code == WarnFollowersMoved {
					continue // a follower's own followers: in Also already
				}
				wn.Message = fw.Row.ID.String() + ": " + wn.Message
				w.Warnings = append(w.Warnings, wn)
			}
		}
		w.Warnings = append(w.Warnings, followersMovedLine(fs[cur.ID], to))
	}
	if client {
		kept, kerr := e.keptFollowers(ctx, src, cur.ID)
		if kerr != nil {
			return kerr
		}
		if len(kept) > 0 {
			w.Warnings = append(w.Warnings, Warning{Code: WarnFollowersKept, Message: keptLine(kept, src, to)})
		}
	}
	return nil
}

// keptLine is the line naming the rows of a row moved into client repo
// to that stay in src (counts as followerCounts gives them).
func keptLine(counts []string, src, to store.Source) string {
	return strings.Join(counts, ", ") + " of it stay in " + string(src) +
		": a client repo gets no comments, commit links or links from our side (lore move --id <id> --to " + string(to) + " moves one on purpose)"
}

// keptInBulk is, for a bulk move into a client repo, the line of each row
// of refs whose comments, commit links or links stay in its old place
// (they are not in refs and do not follow into a client repo), by row id.
// Outside a client repo nothing stays: nil.
func (e *Engine) keptInBulk(ctx context.Context, refs []Ref, to store.Source, client bool) (map[ids.AnyID]string, error) {
	if !client {
		return nil, nil
	}
	_, added, ownerOf, err := e.withFollowers(ctx, refs, to, false)
	if err != nil {
		return nil, err
	}
	byOwner := map[ids.AnyID][]follower{}
	for id, f := range added {
		if !f.rule.client {
			byOwner[ownerOf[id]] = append(byOwner[ownerOf[id]], f)
		}
	}
	out := map[ids.AnyID]string{}
	for _, r := range refs {
		if fs := byOwner[r.ID]; len(fs) > 0 {
			src := r.Store
			if src == "" {
				src = fs[0].ref.Store
			}
			out[r.ID] = keptLine(followerCounts(fs), src, to)
		}
	}
	return out, nil
}

// followersMovedLine is the line naming the rows that moved with a row.
func followersMovedLine(fs []follower, to store.Source) Warning {
	return Warning{Code: WarnFollowersMoved, Message: strings.Join(followerCounts(fs), ", ") + " moved with it to " + string(to) + " (same ids)"}
}

// withFollowers is refs with every row that follows one of them (and the
// rows that follow those) appended after them, each once: a bulk move
// writes them in its one batch (devco:D-1161). refs the caller named
// keep their place; a follower already in refs is not added again. The
// second result maps each added follower's id to its owner's, for the
// line the owner gets. Followers are looked up in each owner's place; a
// ref without a store is located first (a ref MoveWith will refuse is
// skipped here and refused there).
func (e *Engine) withFollowers(ctx context.Context, refs []Ref, to store.Source, client bool) ([]Ref, map[ids.AnyID]follower, map[ids.AnyID]ids.AnyID, error) {
	in := map[ids.AnyID]bool{}
	for _, r := range refs {
		in[r.ID] = true
	}
	out := slices.Clone(refs)
	added := map[ids.AnyID]follower{}
	owner := map[ids.AnyID]ids.AnyID{}
	next := refs
	for len(next) > 0 {
		bySrc := map[store.Source]map[ids.AnyID]bool{}
		var order []store.Source
		for _, r := range next {
			src := r.Store
			if src == "" {
				s, cur, err := e.locateExcept(ctx, r, to)
				if err != nil || cur.Deleted {
					continue
				}
				src = s
			}
			if src == to {
				continue
			}
			if bySrc[src] == nil {
				bySrc[src] = map[ids.AnyID]bool{}
				order = append(order, src)
			}
			bySrc[src][r.ID] = true
		}
		next = nil
		for _, src := range order {
			fs, err := e.followersIn(ctx, src, bySrc[src], client)
			if err != nil {
				return nil, nil, nil, err
			}
			for _, r := range refsInOrder(out, bySrc[src]) {
				for _, f := range fs[r] {
					if in[f.ref.ID] {
						continue
					}
					in[f.ref.ID] = true
					out = append(out, f.ref)
					next = append(next, f.ref)
					added[f.ref.ID], owner[f.ref.ID] = f, r
				}
			}
		}
	}
	return out, added, owner, nil
}

// refsInOrder are the ids of set in the order out lists them (so the
// followers are added in the batch's own order, run after run).
func refsInOrder(out []Ref, set map[ids.AnyID]bool) []ids.AnyID {
	var got []ids.AnyID
	for _, r := range out {
		if set[r.ID] {
			got = append(got, r.ID)
		}
	}
	return got
}

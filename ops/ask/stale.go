package ask

// stale.go — a row stating a fact about code whose evidence changed in git
// after it was verified (devco:D-941, bug hunt H-190): the answer marks it
// ("stale: evidence changed since <day> (<files>)") and ranks it below a
// fresh row with the same score, so an agent checks it before relying on
// it.
//
//	lens: factSQL ─► facts (row id → fact_evidence items, fact_verified_at)
//	after the lens: Env.FactChecker (optional, nil outside a git repo)
//	  └─ textRow.Stale for each row that names evidence ─► topRows order, Row.Stale

import (
	"context"

	"github.com/thesatellite-ai/lore/logic/factstale"
	"github.com/thesatellite-ai/lore/logic/meta"
	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/ops/internal/opclock"
	"github.com/thesatellite-ai/lore/store"
)

// FactEnv is the optional part of Env that answers git questions about
// the code repository the question is asked in (*wire.App implements it);
// FactChecker is nil outside a git repository.
type FactEnv interface {
	FactChecker(ctx context.Context) *factstale.Checker
}

// factSQL reads the fact keys of every row, one line per item: clock-free
// and input-free, so the read server keeps its answer (FileOnly).
const factSQL = "SELECT entity_id, key_name, value_text FROM row_meta_all WHERE key_name IN ('" + meta.KeyFactEvidence + "', '" + meta.KeyFactVerifiedAt + "', '" + meta.KeyFactState + "') AND item_idx >= 0 AND path = '' ORDER BY entity_id, key_name, item_idx"

// factItems is one row's fact keys as the cache holds them.
type factItems struct {
	evidence []string
	verified string
	state    string // fact_state (devco D-963)
}

// loadFacts reads every row's fact keys (row id → items).
func loadFacts(ctx context.Context, run Query) (map[string]factItems, error) {
	res, err := run(ctx, factSQL)
	if err != nil {
		return nil, err
	}
	out := map[string]factItems{}
	for _, r := range res.Rows {
		if len(r) < 3 || r[2] == nil {
			continue
		}
		id, f := cell(r[0]), out[cell(r[0])]
		switch cell(r[1]) {
		case meta.KeyFactEvidence:
			f.evidence = append(f.evidence, cell(r[2]))
		case meta.KeyFactVerifiedAt:
			f.verified = cell(r[2])
		case meta.KeyFactState:
			f.state = cell(r[2])
		}
		out[id] = f
	}
	return out, nil
}

// storeFlag is the --store a write of a row printed at place needs: none
// for the repo store.
func storeFlag(place string) string {
	if place == string(store.SourceRepo) {
		return ""
	}
	return place
}

// markFacts sets each row's FactState and Verified from its fact keys
// (devco D-963): ranking by them needs no git, only the keys loadFacts
// read.
func markFacts(rows []textRow, facts map[string]factItems) {
	if len(facts) == 0 {
		return
	}
	for i := range rows {
		if f, ok := facts[rows[i].ID]; ok {
			rows[i].FactState, rows[i].Verified = f.state, dayPart(f.verified)
		}
	}
}

// dayPart is the YYYY-MM-DD of a stored date ("" stays ""), so two
// verified days compare as days.
func dayPart(s string) string {
	if len(s) > 10 {
		return s[:10]
	}
	return s
}

// FactElsewhereEnv is the optional part of Env that checks a store
// folder's rows against a clone of the code repo the folder is linked to
// when the question is asked outside that repo (bug hunt H-327;
// *wire.App implements it). EvidenceRepo is the work tree --evidence-repo
// names, refused when it is no git repo.
type FactElsewhereEnv interface {
	FactCheckerFor(ctx context.Context, place, repo string) factstale.Elsewhere
	EvidenceRepo(ctx context.Context, path string) (string, error)
}

// evidenceRepo is the work tree in.EvidenceRepo names ("" when unset).
func evidenceRepo(ctx context.Context, env Env, in RunIn) (string, error) {
	if in.EvidenceRepo == "" {
		return "", nil
	}
	ee, ok := env.(FactElsewhereEnv)
	if !ok {
		return "", errs.New(errs.InvalidInput, factstale.EvidenceRepoFlag+" is not supported here")
	}
	return ee.EvidenceRepo(ctx, in.EvidenceRepo)
}

// markStale sets Stale (and Reverify, devco:D-953) on each row whose evidence changed after it was
// verified; nothing when env checks no facts. repo is the clone
// --evidence-repo names ("" for the repo the question is asked in; asked
// outside one, each row's store folder says which clone, bug hunt H-327).
func markStale(ctx context.Context, env Env, rows []textRow, facts map[string]factItems, repo string) {
	fe, ok := env.(FactEnv)
	if !ok || len(facts) == 0 {
		return
	}
	claims := map[int]factstale.Claim{}
	for i := range rows {
		f, ok := facts[rows[i].ID]
		if !ok {
			continue
		}
		cl, ok := factstale.ClaimOfItems(f.evidence, f.verified)
		if !ok || !cl.Checkable() {
			continue
		}
		claims[i] = cl
	}
	if len(claims) == 0 {
		return // no row names evidence: no git, no clone lookup
	}
	var here *factstale.Checker
	if repo == "" {
		here = fe.FactChecker(ctx)
	}
	ee, _ := env.(FactElsewhereEnv)
	if here == nil && ee == nil {
		return // no code repo here: nothing said (lint and doctor count it, bug hunt H-298)
	}
	// one answer per store folder (per clone when --evidence-repo names it)
	where := map[string]factstale.Elsewhere{}
	away := func(place string) factstale.Elsewhere {
		key := place
		if repo != "" {
			key = ""
		}
		e, ok := where[key]
		if !ok {
			e = ee.FactCheckerFor(ctx, place, repo)
			where[key] = e
		}
		return e
	}
	at := func(place string) factstale.Elsewhere {
		if here != nil {
			return factstale.Elsewhere{Checker: here}
		}
		return away(place)
	}
	// bug hunt H-209: one git log for every row's evidence, not one per
	// item (every row naming its evidence made each ask take ~15 s)
	lists := map[*factstale.Checker][]factstale.Claim{}
	for i, cl := range claims {
		if e := at(rows[i].Place); e.Checker != nil {
			lists[e.Checker] = append(lists[e.Checker], cl)
		}
	}
	for chk, list := range lists {
		chk.Prime(ctx, list)
	}
	now := opclock.Now(env)
	verdicts := map[int]factstale.Verdict{}
	used := map[int]factstale.Elsewhere{}
	again := map[*factstale.Checker][]factstale.Claim{}
	for i, cl := range claims {
		e := at(rows[i].Place)
		if e.Checker == nil {
			rows[i].Unchecked = e.Unchecked()
			continue
		}
		v := e.Checker.Check(ctx, cl)
		if v.Unreachable && here != nil && ee != nil {
			// asked in another repo, holding none of the row's files: the
			// clone of the repo its folder is linked to (bug hunt H-327)
			if e = away(rows[i].Place); e.Checker == nil {
				rows[i].Unchecked = e.Unchecked()
				continue
			}
			again[e.Checker] = append(again[e.Checker], cl)
			v = factstale.Verdict{}
		}
		verdicts[i], used[i] = v, e
	}
	for chk, list := range again {
		chk.Prime(ctx, list) // bug hunt H-209: one git log per clone
	}
	for i, e := range used {
		v := verdicts[i]
		if e.Checker != here {
			v = e.Checker.Check(ctx, claims[i])
		}
		rows[i].Stale, rows[i].Reverify, rows[i].Unchecked = e.Note(v), factstale.Reverify(rows[i].ID, storeFlag(rows[i].Place), v, now), v.Unchecked()
	}
}

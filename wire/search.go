package wire

// search.go — the core half of `lore search` (ops/search.Env), ported from
// the old binary's search_global.go (PASS3 ONE-PATH, P3-MISC-1).
//
//	per target table:
//	  key:value on a visible meta key   ─▶ row_meta conditions (METADATA 3.17)
//	  field:value on a resource field   ─▶ resources only (RES 3.12)
//	  otherwise                         ─▶ FTS5 over every store's cache (retry quoted on a syntax error);
//	                                       plain words: any topic word matches (searchrank.go, D-435)
//	─▶ scope filters (repo rows: project / repo / archived; store rows: archived)
//	─▶ one relevance score across kinds (searchrank.go, D-436), cut to --limit ─▶ trash tail (--include-deleted)
//
// Rows outside this checkout are the attached stores' rows (r2-source):
// each such hit carries its FLAG1 `_source`. v0.1.17's second listing of
// store clones from its own cache is gone with lore.db (P3-MISC-1).

import (
	"context"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/thesatellite-ai/lore/adapters/cache/sqlite"
	"github.com/thesatellite-ai/lore/engine"
	"github.com/thesatellite-ai/lore/logic/dates"
	"github.com/thesatellite-ai/lore/logic/factstale"
	"github.com/thesatellite-ai/lore/logic/meta"
	"github.com/thesatellite-ai/lore/logic/metaquery"
	"github.com/thesatellite-ai/lore/logic/querywords"
	"github.com/thesatellite-ai/lore/logic/searchrank"
	"github.com/thesatellite-ai/lore/logic/staleclaim"
	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/model/ids"
	"github.com/thesatellite-ai/lore/model/row"
	"github.com/thesatellite-ai/lore/model/value"
	opsmemory "github.com/thesatellite-ai/lore/ops/memory"
	opssearch "github.com/thesatellite-ai/lore/ops/search"
	opssql "github.com/thesatellite-ai/lore/ops/sql"
	"github.com/thesatellite-ai/lore/schema"
	"github.com/thesatellite-ai/lore/store"
)

var _ opssearch.Env = (*App)(nil)

// Search tuning.
const (
	// searchFetch is how many cache hits one table may return before the
	// scope filters (v0.1.17 filtered in SQL before its LIMIT; the cache
	// cannot, so it over-fetches and cuts after filtering).
	searchFetch = 1000
	// searchMask prints in place of a sensitive value a term matched on
	// (OV34/OV39-SENSCOND; same mark as logic/meta.Show).
	searchMask = "•••"
)

// Row fields the scope filters read.
const (
	searchFieldProject  = "project_id"
	searchFieldRepo     = "repo_id"
	searchFieldArchived = "archived_at"
	searchFieldKind     = "kind"
)

// searchScope is the resolved scope of one search.
type searchScope struct {
	projectID       string
	repoID          string
	allRepos        bool
	masterOnly      bool
	includeArchived bool
	// only is --store: the one store whose hits are kept ("" = every
	// store).
	only store.Source
	// born is --born-branch (D-392): only rows created on that branch.
	born string
	// window is --since / --until (P-9): only rows whose date
	// (schema.RowDate: valid_at, else created_at) falls in it.
	window dates.Window
}

// rowOK reports whether r passes --born-branch and --since / --until
// (always without them): the filters every kind and store share.
func (sc searchScope) rowOK(r row.Row) bool {
	return (sc.born == "" || engine.BornOn(r, sc.born)) && sc.window.Keeps(schema.RowDate(r))
}

// fromStore reports whether a hit from src passes --store.
func (sc searchScope) fromStore(src store.Source) bool { return opsmemory.FromStore(sc.only, src) }

// keeps reports whether repo row r passes t's v0.1.17 filters under sc.
func (sc searchScope) keeps(t opssearch.Target, r row.Row) bool {
	if r.Deleted || !sc.rowOK(r) {
		return false
	}
	if t.HasProject && sc.projectID != "" {
		if p := searchField(r, searchFieldProject); p != "" && p != sc.projectID {
			return false
		}
	}
	if t.HasRepo && !sc.allRepos {
		repo := searchField(r, searchFieldRepo)
		switch {
		case sc.masterOnly:
			if repo != "" {
				return false
			}
		case sc.repoID != "":
			if repo != "" && repo != sc.repoID {
				return false
			}
		}
	}
	return !t.HasArchived || sc.includeArchived || searchField(r, searchFieldArchived) == ""
}

// keepsStoreRow is keeps for a row of an attached store: the repo's
// project/repo scope does not apply to another store's rows; the deleted
// and archived filters do.
func (sc searchScope) keepsStoreRow(t opssearch.Target, r row.Row) bool {
	if r.Deleted || !sc.rowOK(r) {
		return false
	}
	return !t.HasArchived || sc.includeArchived || searchField(r, searchFieldArchived) == ""
}

// searchField is the text form of a row field ("" when absent or null).
func searchField(r row.Row, name string) string {
	v, ok := r.Fields[name]
	if !ok || v == nil || v.Kind() == value.KindNull {
		return ""
	}
	return v.String()
}

// GlobalSearch implements opssearch.Env.
func (a *App) GlobalSearch(ctx context.Context, r opssearch.Request) (opssearch.Result, error) {
	eng, err := a.Engine(ctx)
	if err != nil {
		return opssearch.Result{}, err
	}
	sc, err := a.searchScope(ctx, r)
	if err != nil {
		return opssearch.Result{}, err
	}
	evRepo := ""
	if r.EvidenceRepo != "" { // bug hunt H-327: refused before any work when it is no git repo
		if evRepo, err = a.EvidenceRepo(ctx, r.EvidenceRepo); err != nil {
			return opssearch.Result{}, err
		}
	}
	// METADATA 3.17: key:value / key=value / key? on a visible meta key are
	// exact conditions; then field:value terms naming a resource field
	// (RES 3.12); the rest is free text.
	mconds, rest, msens, err := a.metaSearchTerms(ctx, r.Query)
	if err != nil {
		return opssearch.Result{}, err
	}
	var conds []resourceCond
	text := rest
	if len(mconds) == 0 {
		// OV39-META-FIRST: with meta conditions the resource field path is
		// not taken (a name that is both is a meta key here)
		if conds, text, err = a.resourceFieldTerms(ctx, rest); err != nil {
			return opssearch.Result{}, err
		}
	}
	textTerms := metaquery.Parse(text, func(string) bool { return false })
	words := searchrank.Plan(text, textTerms)
	ftsText := words.FTS
	// only negated words ("status:open -friday"): no full-text match of
	// its own, it only drops rows from the conditions' hits
	narrow := ftsFilter{match: ftsText}
	if plain, ok := words.Plain(); ok {
		narrow.plain = plain.FTS // `status:open alice (person)` (P-14)
	}
	if ftsText == "" {
		narrow.exclude = metaquery.Excluded(textTerms)
	}

	var res opssearch.Result
	// D-767: each kind is asked for one hit past its cut, so a cut kind is
	// known (Result.More) and the list can say more rows match
	perTable := r.PerTable
	r.PerTable++
	// devco:D-1007: how many knowledge rows each topic word's own search
	// found, over every kind but the cards (their words are what is
	// weighed), for each word's rarity (searchrank.Share, Rerank). Sized
	// by the words the tables ran with (devco:D-1034): a question FTS5
	// refused as syntax runs as its plain words (opsmemory.MatchWords),
	// which are natural although the text as written is not.
	var df []int
	// devco:D-1034 (bug hunt H-299): the roster matches words, never FTS5
	// syntax, so it ranks by the query's plain words. Read as syntax, a
	// question holding a parenthesis or a quote was not natural there, and
	// searchrank.Order counted every person and team holding one word of
	// twenty as holding all twenty: the first results were all cards.
	roster := words
	if plain, ok := words.Plain(); ok {
		roster = plain
	}
	for _, t := range r.Targets {
		var hits []opssearch.Hit
		switch {
		case t.Roster && (len(mconds) > 0 || len(conds) > 0 || r.Store != "" || r.Repo != "" || r.BornBranch != "" || !r.Window.IsZero()):
			continue // people and teams carry no metadata, fields, store, repo, branch or date
		case t.Roster:
			hits, err = a.searchRoster(ctx, t, roster, r.PerTable)
		case len(mconds) > 0:
			hits, err = a.searchMetaTable(ctx, eng, t, mconds, msens, narrow, sc, r.PerTable)
			scoreInOrder(hits, words.Terms)
		case len(conds) > 0 && t.Entity == opssearch.EntityResource:
			hits, err = a.searchResourceFields(ctx, eng, t, conds, text, sc, r.PerTable)
			scoreInOrder(hits, words.Terms)
		case len(conds) > 0 && ftsText == "":
			continue // only field conditions (and negated words): nothing for other tables
		default:
			var tdf []int
			hits, tdf, err = a.searchCoreTable(ctx, eng, t, words, sc, r.PerTable)
			if df == nil && len(tdf) > 0 && !opssearch.Card(t.Entity) {
				df = make([]int, len(tdf))
			}
			if len(tdf) == len(df) && !opssearch.Card(t.Entity) {
				for k := range df {
					df[k] += tdf[k]
				}
			}
		}
		if err != nil {
			return opssearch.Result{}, err
		}
		if len(hits) == 0 {
			continue
		}
		if len(hits) > perTable {
			res.More, hits = true, hits[:perTable]
		}
		res.MatchedTables++
		res.Hits = append(res.Hits, hits...)
	}
	if err := a.nameResourceKinds(ctx, res.Hits); err != nil {
		return opssearch.Result{}, err
	}
	// D-436: one score across kinds, best first. Stable: equal scores keep
	// table order (deterministic output). A hit that is history (superseded,
	// past valid_until) comes after every current one (devco D-820): the
	// first hit is what an agent takes as the answer.
	// devco:D-941: a stale fact ranks below a fresh hit with the same match
	a.markStaleHits(ctx, res.Hits, evRepo)
	// devco:D-1027: a row saying something is planned that a newer hit on
	// the same subject says is done is marked stale too, never dropped
	opssearch.MarkContradicted(res.Hits)
	// devco:D-1007: a stale fact's and a card's description words count
	// by their rarity, and a card follows a knowledge row of equal rank,
	// so neither leads on the question's common words
	opssearch.Rerank(res.Hits, len(df), searchrank.Share(df))
	// devco:D-1034: in a long question that does not ask about people, a
	// person or team its name does not answer follows every knowledge row
	if roster.Natural {
		opssearch.CardsFollow(res.Hits, len(roster.Terms), searchrank.AsksAboutPeople(text))
	}
	sort.SliceStable(res.Hits, func(i, j int) bool {
		if hi, hj := res.Hits[i].History != "", res.Hits[j].History != ""; hi != hj {
			return hj
		}
		return opssearch.Before(res.Hits[i], res.Hits[j]) < 0
	})
	// D-942: a comment is history, listed under the row it is on (that row
	// listed first when only the comment matched), before the cut so a
	// comment never takes the place of its row
	res.Hits = opssearch.GroupComments(res.Hits, func(c opssearch.CommentOn) (opssearch.Hit, bool, bool) {
		h, found, inScope := a.commentParent(ctx, eng, r.Targets, sc, c)
		if found {
			// devco:D-941: a row listed for its comment is marked (and
			// ranked) stale like a row that matched itself
			one := []opssearch.Hit{h}
			a.markStaleHits(ctx, one, evRepo)
			h = one[0]
		}
		return h, found, inScope
	})
	if len(res.Hits) > r.Limit {
		res.More, res.Hits = true, res.Hits[:r.Limit]
	}
	if r.IncludeDeleted {
		// DELETION 2.9 (FA-META-4): the cache holds no trashed row, so rows
		// in the trash are matched as plain text and listed after the live
		// hits, marked.
		trashed, terr := a.searchTrashed(ctx, eng, r.Targets, rest, sc, r.Limit)
		if terr != nil {
			return opssearch.Result{}, terr
		}
		res.Hits = append(res.Hits, trashed...)
	}
	return res, nil
}

// commentParent reads the row comment c is on as a hit of its kind
// (opssearch.CommentParent, devco D-942). inScope is true only when the
// row's kind is among targets (--tables) and the search's scope keeps it,
// as searchCoreTable keeps a hit: a row the search would leave out is not
// listed for its comment, its title only labels the comment.
func (a *App) commentParent(ctx context.Context, eng *engine.Engine, targets []opssearch.Target, sc searchScope, c opssearch.CommentOn) (opssearch.Hit, bool, bool) {
	id, err := ids.ParseAny(c.ID)
	if err != nil || c.Table == "" {
		return opssearch.Hit{}, false, false
	}
	t, searched := opssearch.Target{}, false
	for _, x := range targets {
		if x.Table.String() == c.Table && !x.Roster {
			t, searched = x, true
		}
	}
	if !searched {
		for _, x := range opssearch.Targets() {
			if x.Table.String() == c.Table && !x.Roster {
				t = x
			}
		}
	}
	if t.Entity == "" {
		return opssearch.Hit{}, false, false // a kind search does not list
	}
	src, r, err := eng.Get(ctx, engine.Ref{Table: t.Table, ID: id})
	if err != nil || r.Deleted {
		return opssearch.Hit{}, false, false
	}
	h := hitOf(t, id.String(), "", r, a.Now())
	h.Text = "" // listed for its comment: --full prints the row's text only for a row that matched
	kept := sc.fromStore(src)
	if src == store.SourceRepo {
		kept = kept && sc.keeps(t, r)
	} else {
		h.Source = a.DescribeSource(src)
		kept = kept && sc.keepsStoreRow(t, r)
	}
	return h, true, searched && kept
}

// searchScope resolves the project (the repo's one project) and --repo
// (a rep_ id or mount name).
func (a *App) searchScope(ctx context.Context, r opssearch.Request) (searchScope, error) {
	sc := searchScope{allRepos: r.AllRepos, masterOnly: r.MasterOnly, includeArchived: r.IncludeArchived}
	born, err := engine.ParseBornBranch(r.BornBranch)
	if err != nil {
		return searchScope{}, err
	}
	sc.born = born
	sc.window = r.Window
	only, err := opsmemory.SearchStore(a, "search", r.Store)
	if err != nil {
		return searchScope{}, err
	}
	sc.only = only
	pid, err := a.Project(ctx)
	switch {
	case err == nil:
		sc.projectID = pid.String()
	case errs.Has(err, errs.NotFound):
		// a store-only checkout has no project: no project filter
	default:
		return searchScope{}, err
	}
	if r.Repo != "" {
		rid, err := a.RepoID(ctx, r.Repo)
		if err != nil {
			return searchScope{}, errs.New(errs.NotFound, "no repo with mount_name "+quoteSearch(r.Repo)+" in current project").
				WithHint("lore repo list")
		}
		sc.repoID = rid.String()
	}
	return sc, nil
}

// quoteSearch is s in double quotes.
func quoteSearch(s string) string { return `"` + s + `"` }

// searchCoreTable runs w over t in every store's cache and returns t's
// in-scope hits, scored and best first (searchrank.go), at most perTable.
// A query written in FTS5 syntax that FTS5 rejects is searched as its
// plain words when it holds a topic word (`alice (person)`, P-14), plain
// words FTS5 rejects are retried once with every word quoted (v0.1.17's
// fallback); both in opsmemory.Match, as in every `<kind> search`.
// Syntax with no topic word left (`"`, `(`, `AND`) is E_INVALID_INPUT.
//
// df is how many rows each topic word's own search found in t (nil for
// a query that is not Natural), for the words' rarity (devco:D-1007).
func (a *App) searchCoreTable(ctx context.Context, eng *engine.Engine, t opssearch.Target, w searchrank.Words, sc searchScope, perTable int) ([]opssearch.Hit, []int, error) {
	// D-435: how many topic words each row holds, by each word's own
	// search (the index's stemming and segmentation, so a word counts
	// exactly where the any-word search found it); a row only a word's
	// search finds (the filled-in text of row_expanded) is a hit too.
	// devco:D-808: each word's own search runs without snippets
	// (MatchCounting) when the any-word search holds every row it finds.
	hits, byWord, w, err := opsmemory.MatchWords(ctx, func(ctx context.Context, m string, n int) ([]opsmemory.Hit, error) {
		return a.Search(ctx, t.Table, m, n)
	}, func(ctx context.Context, m string, n int) ([]opsmemory.Hit, error) {
		return a.SearchBare(ctx, t.Table, m, n)
	}, w, searchFetch)
	if err != nil {
		// a refused query keeps the cache's message (the query and FTS5's
		// reason) and hint: the same error as every `<kind> search` (D-475)
		return nil, nil, err
	}
	// The words a row's own text holds count too (opsmemory.Held).
	// Resources are left to the index: their text is field values,
	// sensitive ones never indexed, and a sensitive value must not move a
	// hit up.
	var ftsFields []string
	if def, ok := eng.Registry().Table(t.Table); ok && t.Entity != opssearch.EntityResource {
		ftsFields = def.FTS
	}
	textOf := func(r row.Row) string {
		var text strings.Builder
		for _, f := range ftsFields {
			text.WriteString(searchField(r, f) + "\n")
		}
		return text.String()
	}
	held := func(id ids.AnyID, r row.Row) int {
		n := 0
		for _, h := range byWord.Held[id] {
			if h {
				n++
			}
		}
		return opsmemory.Held(w, n, textOf(r))
	}
	// wordsOf marks the hit's words (devco:D-1007): those its words' own
	// searches found, or its text covers (as held counts them); and for a
	// resource the words its name holds, which count in full
	wordsOf := func(h *opssearch.Hit, id ids.AnyID, r row.Row) {
		if !w.Natural {
			return
		}
		h.Held = slices.Clone(byWord.Held[id])
		if h.Held == nil {
			h.Held = make([]bool, len(w.Terms))
		}
		text := textOf(r)
		for k, term := range w.Terms {
			if !h.Held[k] && text != "" && querywords.Coverage(text, []string{term}) == 1 {
				h.Held[k] = true
			}
		}
		if t.Entity == opssearch.EntityResource {
			h.NameHeld = make([]bool, len(w.Terms))
			for k, term := range w.Terms {
				h.NameHeld[k] = querywords.Coverage(h.Title, []string{term}) == 1
			}
		}
	}
	// devco:D-797: only the hit rows are read (eng.ListIDs), per store,
	// never the whole table: a 5,000-row folder read every row file here
	want := map[store.Source][]ids.AnyID{}
	for _, h := range hits {
		if sc.fromStore(h.Source) {
			want[h.Source] = append(want[h.Source], h.ID)
		}
	}
	rows := make(map[store.Source]map[ids.AnyID]row.Row, len(want))
	for src, idList := range want {
		list, err := eng.ListIDs(ctx, src, t.Table, idList)
		if err != nil {
			return nil, nil, err
		}
		byID := make(map[ids.AnyID]row.Row, len(list))
		for _, r := range list {
			byID[r.ID] = r
		}
		rows[src] = byID
	}
	var out []rankedHit
	for _, h := range hits {
		if !sc.fromStore(h.Source) {
			continue // --store: another store's hit, before the cut
		}
		r, ok := rows[h.Source][h.ID]
		if !ok {
			continue // gone since the cache was refreshed
		}
		if h.Source == store.SourceRepo {
			if sc.keeps(t, r) {
				hit := hitOf(t, h.ID.String(), h.Snippet, r, a.Now())
				wordsOf(&hit, h.ID, r)
				out = append(out, rankedHit{hit: hit, matched: held(h.ID, r), at: schema.RowDate(r)})
			}
			continue
		}
		// r2-source: a row of an attached store is a hit too, labelled with
		// its FLAG1 _source.
		if !sc.keepsStoreRow(t, r) {
			continue
		}
		hit := hitOf(t, h.ID.String(), h.Snippet, r, a.Now())
		hit.Source = a.DescribeSource(h.Source)
		wordsOf(&hit, h.ID, r)
		out = append(out, rankedHit{hit: hit, matched: held(h.ID, r), at: schema.RowDate(r)})
	}
	// devco:D-929: one copy per row id: eng.ListIDs lists a row two stores
	// hold (store adopt keeps ids) at its newest copy only (stale_copy.go)
	return rankTable(out, w, perTable), byWord.DF, nil
}

// hitLabel is what names a hit for ranking (searchrank.Label): its title,
// else the start of its body (a memory's body, as the listing prints it).
func hitLabel(h opssearch.Hit) string {
	body := h.Body
	if body == "" {
		body = h.Fallback
	}
	return searchrank.Label(h.Title, body)
}

// rankedHit is one in-scope hit of a table before scoring: matched is how
// many topic words it holds (natural queries only), at the day the row is
// about (schema.RowDate; zero for a roster hit), so rows naming the words
// equally come newest first (searchrank.Words.Order, D-791).
type rankedHit struct {
	hit     opssearch.Hit
	matched int
	at      time.Time
}

// rankTable orders one table's hits (searchrank.Words.Order), cut to
// perTable, each scored and marked partial.
func rankTable(in []rankedHit, w searchrank.Words, perTable int) []opssearch.Hit {
	items := make([]searchrank.Item, len(in))
	for i, x := range in {
		items[i] = searchrank.Item{Label: hitLabel(x.hit), Matched: x.matched, At: x.at}
	}
	ranked := w.Order(items, perTable)
	out := make([]opssearch.Hit, len(ranked))
	for i, rk := range ranked {
		out[i] = in[rk.Index].hit
		out[i].Score, out[i].Partial = rk.Score, rk.Partial
	}
	return out
}

// nameResourceKinds gives every resource hit its kind's name (D-436): a
// hit on a field value then says what the row is. The kinds are read only
// when there is a resource hit.
func (a *App) nameResourceKinds(ctx context.Context, hits []opssearch.Hit) error {
	var names map[string]string
	for i := range hits {
		if hits[i].Entity != opssearch.EntityResource || hits[i].ResourceKind == "" {
			continue
		}
		if names == nil {
			var err error
			if names, err = a.resourceKindNames(ctx); err != nil {
				return err
			}
		}
		if name := names[hits[i].ResourceKind]; name != "" {
			hits[i].ResourceKind = name // hitOf set the kind's id
		}
	}
	return nil
}

// searchTrashed matches the rows in the trash of every attached store
// against text (every word, case-insensitive, in the table's full-text
// fields, stop words dropped; resources left out, their values may be sensitive) under the
// same scope filters, at most limit, each marked InTrash (FA-META-4).
func (a *App) searchTrashed(ctx context.Context, eng *engine.Engine, targets []opssearch.Target, text string, sc searchScope, limit int) ([]opssearch.Hit, error) {
	// the query's words as plain text; a negated one ("-friday") must not
	// occur, as in the live search
	var words, without []string
	for _, t := range metaquery.Parse(text, func(string) bool { return false }) {
		if n, ok := metaquery.Negated(t.Word); ok {
			without = append(without, strings.Fields(strings.ToLower(searchrank.PlainText(n)))...)
			continue
		}
		for _, p := range metaquery.ColonParts(t.Word) { // lint:x is lint and x, as in the live search (H-223)
			words = append(words, strings.Fields(strings.ToLower(searchrank.PlainText(p)))...)
		}
	}
	// D-435: a question's stop words ("how do we") are no words a trashed
	// row must hold
	words = querywords.Terms(strings.Join(words, " "))
	if len(words) == 0 {
		return nil, nil
	}
	byTable := map[row.Table]opssearch.Target{}
	for _, t := range targets {
		if t.Entity != opssearch.EntityResource && !t.Roster {
			byTable[t.Table] = t
		}
	}
	all, err := a.Trashed(ctx)
	if err != nil {
		return nil, err
	}
	var out []opssearch.Hit
	for _, tr := range all {
		if len(out) == limit {
			break
		}
		t, ok := byTable[tr.Row.Table]
		if !ok {
			continue
		}
		def, ok := eng.Registry().Table(tr.Row.Table)
		if !ok {
			continue
		}
		if !sc.fromStore(tr.Store) {
			continue
		}
		live := tr.Row
		live.Deleted = false // the scope filters, minus the deleted test
		if tr.Store == store.SourceRepo && !sc.keeps(t, live) || tr.Store != store.SourceRepo && !sc.keepsStoreRow(t, live) {
			continue
		}
		var hay strings.Builder
		for _, f := range def.FTS {
			hay.WriteString(strings.ToLower(searchField(live, f)) + "\n")
		}
		if !allWords(hay.String(), words) || anyWord(hay.String(), without) {
			continue
		}
		hit := hitOf(t, live.ID.String(), "", live, a.Now())
		hit.InTrash = true
		if tr.Store != store.SourceRepo {
			hit.Source = a.DescribeSource(tr.Store)
		}
		out = append(out, hit)
	}
	return out, nil
}

// allWords reports whether every word occurs in hay.
func allWords(hay string, words []string) bool {
	for _, w := range words {
		if !strings.Contains(hay, w) {
			return false
		}
	}
	return true
}

// anyWord reports whether any word occurs in hay.
func anyWord(hay string, words []string) bool {
	for _, w := range words {
		if strings.Contains(hay, w) {
			return true
		}
	}
	return false
}

// hitOf is a hit labelled like v0.1.17's hydrateGlobalHits: pretty = the
// id, Body = the table's label field (body-labelled ones cut). A title or
// name label is the hit's Title too, and a resource hit carries its kind
// id in ResourceKind until nameResourceKinds names it (D-436).
func hitOf(t opssearch.Target, id, snippet string, r row.Row, now time.Time) opssearch.Hit {
	h := opssearch.Hit{EntityTable: t.Table.String(), Entity: t.Entity, ID: id, Pretty: id, Snippet: snippet, History: schema.RowHistory(r, now)}
	if t.Label.Field != "" {
		h.Body = searchField(r, t.Label.Field)
		if t.Label.Trunc {
			h.Body = opssearch.TruncBody(h.Body, opssearch.BodyMax)
		} else {
			h.Title = strings.Join(strings.Fields(h.Body), " ")
		}
	}
	if t.Entity == opssearch.EntityResource {
		h.ResourceKind = searchField(r, searchFieldKind)
	}
	if t.Table == schema.TableComments {
		// D-942: a comment names the row it is on (placeComments reads its
		// kind and title)
		h.CommentOn = opssearch.CommentOn{Table: searchField(r, schema.FieldEntityTable), ID: searchField(r, schema.FieldEntityID)}
	}
	if cl, ok := factstale.ClaimOf(r); ok && cl.Checkable() {
		h.Fact = &cl // devco:D-941: GlobalSearch checks it against git
	}
	h.Fallback = opssearch.TruncBody(strings.Join(strings.Fields(searchField(r, "body")), " "), opssearch.BodyMax)
	// D-758: the whole text for --full (search.run drops it without
	// the flag). A resource's text is its field values, some
	// sensitive: resource show prints those, masked.
	if t.Entity != opssearch.EntityResource && !t.Roster {
		h.Text = opssearch.FullText(func(n string) string { return searchField(r, n) }, searchedFields(t.Table), t.Label.Field)
		if t.Table != schema.TableComments && h.History == "" {
			// devco:D-1027: a planned claim a newer hit says is done
			h.Claim = &staleclaim.Doc{ID: id, Title: h.Title, Body: h.Text, At: schema.RowDate(r), State: staleclaim.StateOf(r)}
		}
	}
	return h
}

// searchedFields is the full-text fields of a built-in table, by table.
var searchedFields = func() func(row.Table) []string {
	by := map[row.Table][]string{}
	for _, d := range schema.Builtin() {
		by[d.Name] = d.FTS
	}
	return func(t row.Table) []string { return by[t] }
}()

// resourceCond is one field:value term: a resource field name and the
// value it must equal (case-insensitive). sensitive is set when any kind
// marks the field sensitive (fail closed): the term matches the real
// value, which is never printed (OV34/OV39-SENSCOND).
type resourceCond struct {
	field, value string
	sensitive    bool
}

// saidValue is "name: value" for a hit's label, masked when sensitive.
func saidValue(name, v string, sensitive bool) string {
	if sensitive {
		v = searchMask
	}
	return name + ": " + v
}

// resourceFieldTerms splits query (RES 3.12) into conditions on resource
// field names known to this repo's lens and the remaining free text.
func (a *App) resourceFieldTerms(ctx context.Context, query string) ([]resourceCond, string, error) {
	rest := quotedFields(query)
	if !slices.ContainsFunc(rest, func(w string) bool { i := strings.IndexAny(w, ":="); return i > 0 && i < len(w)-1 }) {
		return nil, query, nil
	}
	known, err := a.resourceFieldNames(ctx)
	if err != nil {
		return nil, "", err
	}
	var conds []resourceCond
	text := rest[:0:0]
	for _, w := range rest {
		i := strings.IndexAny(w, ":=")
		if sens, ok := known[w[:max(i, 0)]]; i > 0 && i < len(w)-1 && ok {
			conds = append(conds, resourceCond{field: w[:i], value: strings.Trim(w[i+1:], `"'`), sensitive: sens})
			continue
		}
		text = append(text, w)
	}
	return conds, strings.Join(text, " "), nil
}

// quotedFields is strings.Fields that keeps a double-quoted part whole:
// `provider:"hetzner cloud" web` is two words, so a quoted field value
// with a space stays one condition (strings.Fields cut it in two and left
// a stray quote in the free text).
func quotedFields(s string) []string {
	var out []string
	var cur strings.Builder
	in := false
	for _, r := range s {
		switch {
		case r == '"':
			in = !in
			cur.WriteRune(r)
		case !in && (r == ' ' || r == '\t' || r == '\n'):
			if cur.Len() > 0 {
				out = append(out, cur.String())
				cur.Reset()
			}
		default:
			cur.WriteRune(r)
		}
	}
	if cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}

// resourceFieldNames is every kind field name in this repo's lens, mapped
// to whether any kind marks it sensitive.
func (a *App) resourceFieldNames(ctx context.Context) (map[string]bool, error) {
	res, err := a.SQL(ctx, opssql.Request{Query: `SELECT name, MAX(COALESCE(sensitive, 0)) FROM kind_fields_all GROUP BY name`, Timeout: opssql.DefaultTimeout})
	if err != nil {
		if errs.Has(err, errs.InvalidInput) {
			return map[string]bool{}, nil // no kinds table in this cache yet
		}
		return nil, err
	}
	out := map[string]bool{}
	for _, r := range res.Rows {
		if len(r) > 1 {
			out[r[0].String()] = r[1].String() != "0" // MAX(COALESCE(sensitive, 0)): 0 or 1
		}
	}
	return out, nil
}

// sqlText is s as a SQL string literal.
func sqlText(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

// ftsFilter narrows a condition search by full text: match is the FTS5
// text a row must match ("" = no narrowing; it carries its own NOTs),
// plain the same text read as plain words, searched when FTS5 refuses
// match (searchrank.Words.Plain, P-14; "" = keep the refusal), exclude
// the FTS5 text of the negated words a row must not match, used only
// when match is "" (FTS5's NOT needs a left side).
type ftsFilter struct{ match, plain, exclude string }

// ftsOnly is f as a test on t's row ids: keep(id) is false for a row the
// filter leaves out. An empty filter keeps every row.
func (a *App) ftsOnly(ctx context.Context, t opssearch.Target, f ftsFilter) (func(id string) bool, error) {
	hitIDs := func(text string) (map[string]bool, error) {
		ft, err := a.Search(ctx, t.Table, text, searchFetch)
		if err != nil {
			return nil, err
		}
		set := make(map[string]bool, len(ft))
		for _, h := range ft {
			set[h.ID.String()] = true
		}
		return set, nil
	}
	switch {
	case f.match != "":
		only, err := hitIDs(f.match)
		if errs.Has(err, errs.InvalidInput) && f.plain != "" {
			only, err = hitIDs(f.plain)
		}
		if err != nil {
			return nil, err
		}
		return func(id string) bool { return only[id] }, nil
	case f.exclude != "":
		drop, err := hitIDs(f.exclude)
		if err != nil {
			return nil, err
		}
		return func(id string) bool { return !drop[id] }, nil
	}
	return func(string) bool { return true }, nil
}

// condHit is one row a condition query over a `<table>_all` view found,
// loaded from its own store and kept by the search scope.
type condHit struct {
	id  string
	src store.Source
	r   row.Row
}

// condHits turns the (source, id) cells of a condition query (search's
// metadata and resource field conditions) into rows of t, each read from
// the store the lens labelled it with and kept by sc: --store, then the
// repo's project/repo scope for repo rows and the archived/date filters
// for every row. Why every store: the conditions read the repo's rows
// only, so `day:2026-11-20` or `status:open` found nothing in a store
// folder (a personal store's adopted journal) while the same words did
// (devco D-796). Only the hit rows are read, per store (eng.ListIDs),
// never the store's whole table (devco D-797).
func (a *App) condHits(ctx context.Context, eng *engine.Engine, t opssearch.Target, sc searchScope, cells [][]value.Value) ([]condHit, error) {
	names := a.lensSourceNames(eng)
	type cell struct {
		src store.Source
		id  string
	}
	var kept []cell
	want := map[store.Source][]ids.AnyID{}
	for _, c := range cells {
		if len(c) < 2 {
			continue
		}
		src, ok := names[c[0].String()]
		if !ok || !sc.fromStore(src) {
			continue // a label of no attached store (a deleted-rows copy), or --store
		}
		id, err := ids.ParseAny(c[1].String())
		if err != nil {
			continue // no row id: no row of t
		}
		kept = append(kept, cell{src: src, id: id.String()})
		want[src] = append(want[src], id)
	}
	rows := make(map[store.Source]map[string]row.Row, len(want))
	for src, idList := range want {
		list, err := eng.ListIDs(ctx, src, t.Table, idList)
		if err != nil {
			return nil, err
		}
		byID := make(map[string]row.Row, len(list))
		for _, r := range list {
			byID[r.ID.String()] = r
		}
		rows[src] = byID
	}
	out := make([]condHit, 0, len(kept))
	for _, c := range kept {
		src, id := c.src, c.id
		r, ok := rows[src][id]
		if !ok {
			continue // gone since the cache was refreshed
		}
		if (src == store.SourceRepo && !sc.keeps(t, r)) || (src != store.SourceRepo && !sc.keepsStoreRow(t, r)) {
			continue
		}
		out = append(out, condHit{id: id, src: src, r: r})
	}
	return out, nil
}

// condHitOf is the search hit of h, labelled with its store when it is
// not the repo's (as a full-text hit of a store row is).
func (a *App) condHitOf(t opssearch.Target, h condHit) opssearch.Hit {
	hit := hitOf(t, h.id, "", h.r, a.Now())
	if h.src != store.SourceRepo {
		hit.Source = a.DescribeSource(h.src)
	}
	return hit
}

// searchResourceFields is the resources entry when the query has field
// conditions: the resources of every attached store (--store: that one)
// whose fields equal every condition, narrowed to the full-text hits of
// text when not empty.
func (a *App) searchResourceFields(ctx context.Context, eng *engine.Engine, t opssearch.Target, conds []resourceCond, text string, sc searchScope, perTable int) ([]opssearch.Hit, error) {
	q := `SELECT DISTINCT r.source, r.id, r.name FROM resources_all r WHERE 1`
	var said []string
	for _, c := range conds {
		q += ` AND EXISTS (SELECT 1 FROM kind_fields_all f WHERE f.kind_id = r.kind AND f.name = ` + sqlText(c.field) +
			` AND lower(CAST(json_extract(r.fields, '$."' || f.id || '".v') AS TEXT)) = lower(` + sqlText(c.value) + `))`
		said = append(said, saidValue(c.field, c.value, c.sensitive))
	}
	q += ` ORDER BY r.name, r.id, r.source`
	// OV34/OV39-SENSCOND: match on the real value (unmasked lens); only the
	// id comes back and the label masks a sensitive term's value.
	res, err := a.SQL(ctx, opssql.Request{Query: q, ShowSensitive: true, Timeout: opssql.DefaultTimeout})
	if err != nil {
		return nil, err
	}
	only, err := a.ftsOnly(ctx, t, quotedFilter(text))
	if err != nil {
		return nil, err
	}
	found, err := a.condHits(ctx, eng, t, sc, res.Rows)
	if err != nil {
		return nil, err
	}
	out := make([]opssearch.Hit, 0, perTable)
	for _, f := range found {
		if len(out) == perTable {
			break
		}
		if !only(f.id) {
			continue
		}
		h := a.condHitOf(t, f)
		h.Body = searchField(f.r, "name") + "  (field " + strings.Join(said, ", ") + ")"
		out = append(out, h)
	}
	return out, nil
}

// quotedFilter is the full-text filter of a field search's free text:
// every word quoted (a field value's punctuation is no FTS5 syntax), a
// word with a ':' cut into its words as in the live search
// (metaquery.ColonParts, H-223), a negated word ("-friday",
// metaquery.Negated) left out of the hits.
func quotedFilter(text string) ftsFilter {
	var pos, neg []string
	for _, w := range strings.Fields(text) {
		if n, ok := metaquery.Negated(w); ok {
			neg = append(neg, searchrank.Quoted(n))
			continue
		}
		pos = append(pos, metaquery.ColonParts(w)...)
	}
	f := ftsFilter{match: searchrank.Quoted(strings.Join(pos, " "))}
	switch {
	case f.match == "":
		f.exclude = strings.Join(neg, " OR ")
	case len(neg) > 0:
		f.match = "(" + f.match + ") NOT " + strings.Join(neg, " NOT ")
	}
	return f
}

// metaSearchTerms splits query into metadata conditions (METADATA 3.17:
// terms whose key is a metadata key name this lens can see) and the other
// words, plus the set of keys marked sensitive anywhere. A query without
// any condition character is not looked at (no lens query).
func (a *App) metaSearchTerms(ctx context.Context, query string) ([]metaquery.Term, string, map[string]bool, error) {
	if !strings.ContainsAny(query, ":=?<>~!") { // OV39-CMP: comparisons too
		return nil, query, nil, nil
	}
	known := map[string]bool{}
	sensitive := map[string]bool{}
	for _, q := range []string{
		`SELECT key_name, MAX(COALESCE(sensitive, 0)) FROM row_meta_all WHERE item_idx = -1 GROUP BY key_name`,
		`SELECT name, MAX(COALESCE(sensitive, 0)) FROM meta_keys_all GROUP BY name`,
		// METADATA 3.20: by key id too, so an old label of a
		// registry-sensitive key is sensitive as well
		`SELECT r.key_name, 1 FROM row_meta_all r JOIN meta_keys_all k ON k.id = r.key_id WHERE r.item_idx = -1 AND COALESCE(k.sensitive, 0) <> 0 GROUP BY r.key_name`,
	} {
		res, err := a.SQL(ctx, opssql.Request{Query: q, Timeout: opssql.DefaultTimeout})
		if err != nil {
			if errs.Has(err, errs.InvalidInput) {
				continue // no such view in this cache yet
			}
			return nil, "", nil, err
		}
		for _, r := range res.Rows {
			if len(r) > 1 {
				known[r[0].String()] = true
				if r[1].String() != "0" { // MAX(COALESCE(sensitive, 0)): 0 or 1
					sensitive[r[0].String()] = true
				}
			}
		}
	}
	var conds []metaquery.Term
	var words []string
	for _, t := range metaquery.Parse(query, func(n string) bool { return known[n] }) {
		if t.Kind == metaquery.Text {
			words = append(words, t.Word)
			continue
		}
		conds = append(conds, t)
	}
	return conds, strings.Join(words, " "), sensitive, nil
}

// searchKeySensitive tells whether a meta term's name (key or key.path) is
// sensitive by itself or by its top-level key (fail closed).
func searchKeySensitive(name string, sensitive map[string]bool) bool {
	if sensitive[name] {
		return true
	}
	top, _, ok := strings.Cut(name, ".")
	return ok && sensitive[top]
}

// searchMetaTable is one table's entry when the query has metadata
// conditions: the rows of every attached store (--store: that one)
// matching every condition through row_meta, narrowed by the query's free
// text (narrow; negated words leave rows out).
func (a *App) searchMetaTable(ctx context.Context, eng *engine.Engine, t opssearch.Target, conds []metaquery.Term, sensitive map[string]bool, narrow ftsFilter, sc searchScope, perTable int) ([]opssearch.Hit, error) {
	// every attached store's rows (condHits keeps --store and the scope)
	q := `SELECT DISTINCT r.source, r.entity_id FROM row_meta_all r WHERE r.entity_table = ` + sqlText(t.Table.String()) +
		` AND r.item_idx = -1`
	for _, c := range conds {
		// P2-META-9: repo:<name>:… names a repo; search reads only this
		// repo's rows, so another repo's name matches nothing here.
		if c.Level == metaquery.LevelRepo && c.Place != "" {
			if dir, derr := a.RepoDirName(ctx); derr != nil || dir != c.Place {
				return nil, nil
			}
		}
	}
	var said []string
	for _, c := range conds {
		cc := c
		exists := "EXISTS"
		if c.Kind == metaquery.Cmp && c.Op == meta.OpNe {
			// != : the row has the key and no leaf equals the value
			cc.Kind, exists = metaquery.Cond, "NOT EXISTS"
			q += ` AND EXISTS (SELECT 1 FROM row_meta_all h WHERE h.source = r.source AND h.entity_table = r.entity_table` +
				` AND h.entity_id = r.entity_id AND h.key_name = ` + sqlText(c.Name()) + ` AND h.item_idx = -1)`
		}
		match, err := sqlite.RowMetaCond("x", cc)
		if err != nil {
			return nil, err
		}
		switch c.Kind {
		case metaquery.Has:
			said = append(said, c.Name()+"?")
		case metaquery.Cmp:
			v := c.Value
			if searchKeySensitive(c.Name(), sensitive) {
				v = searchMask
			}
			said = append(said, c.Name()+" "+string(c.Op)+" "+v)
		default:
			said = append(said, saidValue(c.Name(), c.Value, searchKeySensitive(c.Name(), sensitive)))
		}
		q += ` AND ` + exists + ` (SELECT 1 FROM row_meta_all x WHERE x.source = r.source AND x.entity_table = r.entity_table` +
			` AND x.entity_id = r.entity_id AND x.key_name = ` + sqlText(c.Name()) + ` AND ` + match + `)`
	}
	q += ` ORDER BY r.entity_id, r.source`
	res, err := a.SQL(ctx, opssql.Request{Query: q, ShowSensitive: true, Timeout: opssql.DefaultTimeout})
	if err != nil {
		if errs.Has(err, errs.InvalidInput) {
			return nil, nil // no row_meta view in this cache yet
		}
		return nil, err
	}
	if len(res.Rows) == 0 {
		return nil, nil
	}
	only, err := a.ftsOnly(ctx, t, narrow)
	if err != nil {
		return nil, err
	}
	found, err := a.condHits(ctx, eng, t, sc, res.Rows)
	if err != nil {
		return nil, err
	}
	out := make([]opssearch.Hit, 0, perTable)
	for _, f := range found {
		if len(out) == perTable {
			break
		}
		if !only(f.id) {
			continue
		}
		h := a.condHitOf(t, f)
		label := h.Body
		if label == "" {
			label = h.Fallback
		}
		h.Body = strings.TrimSpace(label + "  (" + strings.Join(said, ", ") + ")")
		out = append(out, h)
	}
	return out, nil
}

// SearchStatus implements opssearch.Env: per target table, the rows and
// the full-text rows summed over every store's cache.
func (a *App) SearchStatus(ctx context.Context, targets []opssearch.Target) ([]opssearch.TableStatus, error) {
	st, err := a.state(ctx)
	if err != nil {
		return nil, err
	}
	st.caches.mu.Lock()
	order := append([]store.Source(nil), st.caches.order...)
	st.caches.mu.Unlock()
	out := make([]opssearch.TableStatus, 0, len(targets))
	for _, t := range targets {
		ts := opssearch.TableStatus{Entity: t.Entity, Table: t.Table.String()}
		for _, s := range order {
			c, err := st.caches.of(s)
			if err != nil {
				return nil, err
			}
			n, err := c.FTSCounts(ctx, st.caches.keyOf(s), t.Table)
			if errs.Has(err, errs.NotFound) {
				continue // a cache without this table (kinds only)
			}
			if err != nil {
				return nil, err
			}
			ts.FTSTable = n.FTSTable
			ts.SourceRows += n.Rows
			if n.HasFTS {
				ts.FTSRows += n.Indexed
			} else {
				ts.FTSRows += n.Rows // nothing to index: never drift
			}
		}
		out = append(out, ts)
	}
	return out, nil
}

// RebuildSearch implements opssearch.Env: every attached store's cache (or
// only the store only names and its folders, checked as search --store
// is) is emptied (Cache.Rebuild clears its rows, refs and cursor) and
// refilled from its row files (Engine.Refresh from the zero cursor). Rows
// are never touched: the files are the truth (STORE_SERVER_SPEC 3).
func (a *App) RebuildSearch(ctx context.Context, only string) ([]string, error) {
	st, err := a.state(ctx)
	if err != nil {
		return nil, err
	}
	want, err := opsmemory.SearchStore(a, "search rebuild", only)
	if err != nil {
		return nil, err
	}
	st.caches.mu.Lock()
	order := append([]store.Source(nil), st.caches.order...)
	st.caches.mu.Unlock()
	names := make([]string, 0, len(order))
	var rebuilt []store.Source
	for _, s := range order {
		if !opsmemory.FromStore(want, s) {
			continue
		}
		if err := st.caches.Rebuild(ctx, s); err != nil {
			return nil, err
		}
		rebuilt = append(rebuilt, s)
		names = append(names, string(s))
	}
	// each store's rows read while the one before is applied (RefreshAll)
	if _, err := st.eng.RefreshAll(ctx, rebuilt); err != nil {
		return nil, err
	}
	return names, nil
}

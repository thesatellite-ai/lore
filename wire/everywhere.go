package wire

// everywhere.go — `--everywhere` on task list, search and ask
// (devco:D-1070, bug hunt H-333): one view over every store this machine
// knows, the same from any folder.
//
//	App.Run ─▶ input asks --everywhere (op.Input.Everywhere)
//	        ─▶ everywherePlaces: the personal store (--store me), then each
//	           enabled org setup, one per org (--setup <setup>)
//	        ─▶ per place, in parallel: a fresh App in a folder no repo or
//	           setup covers, the same read with --everywhere off, through
//	           the usual --store / --setup resolver (runOutsideRepo), so
//	           audiences, read access and the fetch of each store are the
//	           ones its own read has
//	        ─▶ op.Gatherer: the operation merges the answers, each row
//	           naming its place; a place whose read failed is named on one
//	           line ("skipped widgets (setup widgets-admin): …") and in
//	           --json's "skipped", never failing the whole command
//
// Why: a person who wanted every task assigned to them listed them per
// setup and again with --store me, and from a folder no setup covers
// `lore task list --mine` was refused E_NOT_A_STORE. A code repo's own
// tasks (its .lore/) are not a place: they are that repo's, and the view
// must be the same from every folder.

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync"

	gitbackend "github.com/thesatellite-ai/lore/adapters/backend/git"
	"github.com/thesatellite-ai/lore/engine/attach"
	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/op"
	opscoord "github.com/thesatellite-ai/lore/ops/coord"
)

// everywherePlace is one place an --everywhere read runs on.
type everywherePlace struct {
	// name is the place as the output names it: me, or the org.
	name string
	// setup is the org setup the place's read runs under ("" for me).
	setup string
	// store is the --store the place's read names ("" for an org setup,
	// whose read with no --store covers every folder of the org's stores).
	store string
}

// label is the place as a skipped line names it.
func (p everywherePlace) label() string {
	if p.setup == "" {
		return p.name + " (your personal store)"
	}
	return p.name + " (setup " + p.setup + ")"
}

// everywhereSkipped is one place an --everywhere read could not read.
type everywhereSkipped struct {
	Place string `json:"place"`
	Setup string `json:"setup,omitempty"`
	Code  string `json:"code,omitempty"`
	Why   string `json:"why"`
}

// everywhereSkippedField is the top-level --json field listing the places
// an --everywhere read skipped (absent when it read every place).
const everywhereSkippedField = "skipped"

// everywhereSkippedInfo declares everywhereSkippedField for the OpenAPI
// document.
var everywhereSkippedInfo = op.FieldInfo{
	Name: everywhereSkippedField,
	Type: op.TypeString,
	Desc: "with --everywhere: the places (a personal store, an org setup's stores) that could not be read, each with its place, setup, error code and why; absent when every place was read",
}

// everywhereTopFields declares everywhereSkippedInfo on every read that
// can run --everywhere (op.Registry.WithTopFields).
func everywhereTopFields(e op.Entry) []op.FieldInfo {
	if e == nil || !takesEverywhere(e) {
		return nil
	}
	return []op.FieldInfo{everywhereSkippedInfo}
}

// takesEverywhere reports whether e has an --everywhere flag and a merge.
func takesEverywhere(e op.Entry) bool {
	if _, ok := e.(op.Gatherer); !ok {
		return false
	}
	for _, f := range e.InputFields() {
		if f.Name == "everywhere" {
			return true
		}
	}
	return false
}

// takesStoreField reports whether e's input has the --store field
// PlaceDecoder sets for the personal store's place.
func takesStoreField(e op.Entry) bool {
	for _, f := range e.InputFields() {
		if f.Name == "store" {
			return true
		}
	}
	return false
}

// everywhereAsked reports whether the read e asks for --everywhere.
func everywhereAsked(e op.Entry, d op.Decoder) bool {
	if !e.Spec().OnlyReads() || !takesEverywhere(e) {
		return false
	}
	in, err := e.Decode(d)
	return err == nil && in.Everywhere()
}

// everywherePlaces are the places of this machine an --everywhere read
// covers, in output order: the personal store when one is set up and e
// can name it (--store me; the inbox cannot: its items are what an org's
// people need from you), then
// each enabled setup working in an org, the first setup of each org only
// (two setups of one org read the same stores).
func (a *App) everywherePlaces(ctx context.Context, e op.Entry) []everywherePlace {
	var out []everywherePlace
	if a.hasPersonalStore(ctx) && takesStoreField(e) {
		out = append(out, everywherePlace{name: attach.ReservedMe, store: attach.ReservedMe})
	}
	cfg, err := ReadSetupsConfig(a.opts.Home)
	if err != nil {
		return out
	}
	seen := map[string]bool{}
	for _, name := range a.orgSetups() { // sorted by name: a stable order
		for _, s := range cfg.Setups {
			if s.Name != name {
				continue
			}
			org := strings.TrimSpace(s.Org)
			if seen[org] {
				continue
			}
			seen[org] = true
			out = append(out, everywherePlace{name: org, setup: s.Name})
		}
	}
	return out
}

// everywhereDir is the folder each place's read runs in: the lore home,
// which no setup's folders cover and which is no code repo, so the read
// is the one `--store` / `--setup` gives from the home folder whatever
// folder the person ran the command in. A lore home inside a git work tree
// (a home folder kept in git) falls back to the system's temp folder.
func (a *App) everywhereDir(ctx context.Context) string {
	if dir := a.opts.Home; dir != "" && !insideWorkTree(ctx, dir) && !inStore(dir) {
		return dir
	}
	return os.TempDir()
}

// refuseEverywhereNarrowed refuses --everywhere beside a flag that names
// one place: the two ask for different reads.
func refuseEverywhereNarrowed(ctx context.Context, e op.Entry, d op.Decoder) error {
	in, err := e.Decode(d)
	if err != nil {
		return err
	}
	named := ""
	if s, ok := in.String("store"); ok && s != "" {
		named = "--store " + s
	} else if s := strings.TrimSpace(op.SetupOf(ctx)); s != "" {
		named = "--setup " + s
	}
	if named == "" {
		return nil
	}
	cmd := "lore " + strings.ReplaceAll(e.Spec().Name, ".", " ")
	return errs.New(errs.InvalidInput, "--everywhere reads every store of this machine; "+named+" reads one place").
		WithHint("drop " + named + " to read every place (`" + cmd + " --everywhere`), or drop --everywhere to read that place alone")
}

// runEverywhere runs the --everywhere read e once per place and merges the
// answers (see the file comment). handled is false when e does not ask
// for --everywhere.
func (a *App) runEverywhere(ctx context.Context, e op.Entry, d op.Decoder, c op.Caller) (res op.Result, handled bool, err error) {
	if !everywhereAsked(e, d) {
		return op.Result{}, false, nil
	}
	if err := refuseEverywhereNarrowed(ctx, e, d); err != nil {
		return op.Result{}, true, err
	}
	places := a.everywherePlaces(ctx, e)
	if len(places) == 0 {
		return op.Result{}, true, errs.New(errs.NotAStore, "--everywhere found no store on this machine: no personal store and no org setup").
			WithHint("set one up with `lore setup`; `lore setup list` shows this machine's setups")
	}
	dir := a.everywhereDir(ctx)
	type answer struct {
		res op.Result
		err error
	}
	answers := make([]answer, len(places))
	// the Apps are made one after another (New tidies the lore home once
	// per process start: an old layout's move, foreign clones), then the
	// places read in parallel, each on its own App
	subs := make([]*App, len(places))
	for i := range places {
		subs[i], answers[i].err = a.placeApp(dir)
	}
	defer func() {
		for _, sub := range subs {
			if sub != nil {
				_ = sub.Close()
			}
		}
	}()
	var wg sync.WaitGroup
	for i, p := range places {
		if subs[i] == nil {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, rerr := runPlace(ctx, subs[i], e, d, c, p)
			answers[i] = answer{res: r, err: rerr}
		}()
	}
	wg.Wait()
	var parts []op.PlacedResult
	var skipped []everywhereSkipped
	var firstErr error
	for i, p := range places {
		if aerr := answers[i].err; aerr != nil {
			if firstErr == nil {
				firstErr = aerr
			}
			skipped = append(skipped, skippedOf(p, aerr))
			continue
		}
		parts = append(parts, op.PlacedResult{Place: p.name, Result: answers[i].res})
	}
	if len(parts) == 0 {
		// no place could be read: the command fails, naming each place and
		// its reason, with the first place's own way out
		out := errs.New(errs.CodeOf(firstErr), "--everywhere could not read any place: "+skippedSummary(skipped))
		var le *errs.Error
		if errors.As(firstErr, &le) && le.Hint != "" {
			out = out.WithHint(le.Hint)
		}
		return op.Result{}, true, out
	}
	g, ok := e.(op.Gatherer)
	if !ok {
		return op.Result{}, true, errs.New(errs.Unsupported, e.Spec().Name+": --everywhere is not supported by this command")
	}
	merged, err := g.Gather(parts)
	if err != nil {
		return op.Result{}, true, err
	}
	if len(skipped) > 0 {
		raw, jerr := json.Marshal(skipped)
		if jerr != nil {
			return op.Result{}, true, errs.Wrap(errs.Internal, "everywhere: encode skipped places", jerr)
		}
		merged = merged.WithTopJSON(everywhereSkippedField, raw)
		lines := skippedLines(skipped)
		merged = merged.WithTextEdit(func(s string) string {
			if s != "" && !strings.HasSuffix(s, "\n") {
				s += "\n"
			}
			return s + lines
		})
	}
	return merged, true, nil
}

// placeApp is a fresh App in dir for one place's read: the Options a
// command run there would get (Options.ForFolder), without the audit sink
// and the notices (a place's routing notices would repeat per place).
func (a *App) placeApp(dir string) (*App, error) {
	opts := a.opts
	opts.RepoDir, opts.WorkDir = dir, dir
	if a.opts.ForFolder != nil {
		opts = a.opts.ForFolder(dir)
	}
	opts = detachedOpts(opts)
	opts.Notice = nil
	return New(opts)
}

// runPlace is one place's run of the read on its own App sub: the read's
// input with --everywhere off and the place's --store, under the place's
// setup, through sub's own registry entry (an operation calls back into
// the App whose registry bound it, and the command's App is the folder's).
func runPlace(ctx context.Context, sub *App, e op.Entry, d op.Decoder, c op.Caller, p everywherePlace) (op.Result, error) {
	ctx, done := placeContext(ctx, p)
	defer done()
	placeEntry, ok := sub.Registry().Lookup(e.Spec().Name)
	if !ok {
		return op.Result{}, errs.New(errs.Internal, "everywhere: "+e.Spec().Name+" is not registered")
	}
	return sub.Run(ctx, placeEntry, op.PlaceDecoder{Inner: d, Store: p.store}, c)
}

// placeContext is the context of one place's run: a fresh one, since the
// command's own carries what its folder's open and hooks resolved (the
// fetches started for that folder's stores), which is not this place's.
// It keeps the cancellation and what the host runner marks every read
// with: no repo is set up or created (WithNoCreate, WithNoSetUp), and a CI
// run's no-clone and no-fetch. The place's setup is the --setup choice
// ("" for the personal store: the folder's own resolution).
func placeContext(parent context.Context, p everywherePlace) (context.Context, func()) {
	ctx, cancel := context.WithCancel(context.Background())
	stop := context.AfterFunc(parent, cancel)
	ctx = WithNoSetUp(WithNoCreate(ctx))
	if gitbackend.NoClone(parent) {
		ctx = gitbackend.WithNoClone(ctx)
	}
	if gitbackend.NoFetch(parent) {
		ctx = gitbackend.WithNoFetch(ctx)
	}
	ctx = op.WithSetup(ctx, p.setup)
	ctx = context.WithValue(ctx, everywherePlaceKey{}, true)
	return ctx, func() { stop(); cancel() }
}

// everywherePlaceKey marks the context of one place's run (placeContext).
type everywherePlaceKey struct{}

// everywhereStoreRead reports a place's run of a read whose data lives in
// each code repo (the inbox, repoonly.go): under --everywhere it reads the
// place's store (its tasks, claims and handoffs) instead of being refused
// for the folder it runs in, which is no code repo by design.
func everywhereStoreRead(ctx context.Context, e op.Entry) bool {
	marked, _ := ctx.Value(everywherePlaceKey{}).(bool)
	return marked && e.Spec().Name == opscoord.OpInbox
}

// skippedOf is the skipped entry of place p whose read failed with err.
func skippedOf(p everywherePlace, err error) everywhereSkipped {
	why := err.Error()
	var le *errs.Error
	if errors.As(err, &le) && le.Message != "" {
		why = le.Message
	}
	return everywhereSkipped{Place: p.name, Setup: p.setup, Code: string(errs.CodeOf(err)), Why: why}
}

// skippedLines are the text lines naming each skipped place.
func skippedLines(skipped []everywhereSkipped) string {
	var b strings.Builder
	for _, s := range skipped {
		p := everywherePlace{name: s.Place, setup: s.Setup}
		b.WriteString("skipped " + p.label() + ": " + s.Why + "\n")
	}
	return b.String()
}

// skippedSummary is the skipped places on one line, for the error of a
// read that could read none.
func skippedSummary(skipped []everywhereSkipped) string {
	parts := make([]string, 0, len(skipped))
	for _, s := range skipped {
		p := everywherePlace{name: s.Place, setup: s.Setup}
		parts = append(parts, p.label()+": "+s.Why)
	}
	return strings.Join(parts, "; ")
}

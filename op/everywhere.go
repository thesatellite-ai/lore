package op

// everywhere.go — `--everywhere` on a read (devco:D-1070, bug hunt H-333):
// one view over every store this machine knows, from any folder.
//
//	task list --everywhere ─▶ composition root: one run of the same read
//	                          per place (the personal store, each org
//	                          setup's stores), each through the usual
//	                          --store / --setup resolver
//	                       ─▶ Gather: the operation's own merge of those
//	                          answers into one, each row naming its place
//
// Why: a person who wanted every task assigned to them listed them per
// setup (`--setup acme`, `--setup widgets`) and again with `--store me`,
// and from a folder no setup covers `task list --mine` was refused. The
// read itself stays one store's read; only the operation knows how its
// answers combine (rows deduped, counts summed, sort kept), so an
// operation opts in with Gathers and the root does the per-place runs.

import (
	"reflect"

	"github.com/thesatellite-ai/lore/model/errs"
)

// EverywhereFlag is the --everywhere flag of a read an operation can
// gather (Gathers). An input embeds it.
type EverywhereFlag struct {
	Everywhere bool `json:"everywhere,omitempty" flag:"everywhere" desc:"read every store this machine knows, from any folder: your personal store and every org setup's stores; each row names its place, a store that cannot be read is named and skipped"`
}

// ReadsEverywhere implements EverywhereReader.
func (f EverywhereFlag) ReadsEverywhere() bool { return f.Everywhere }

// EverywhereReader is the method EverywhereFlag gives an input.
type EverywhereReader interface {
	ReadsEverywhere() bool
}

// Everywhere reports whether the input asks for --everywhere.
func (i Input) Everywhere() bool {
	if !i.v.IsValid() || !i.v.CanInterface() {
		return false
	}
	// reflect.Value.Interface returns the stdlib's untyped value; it is
	// narrowed to EverywhereReader on this line and never kept untyped.
	r, ok := i.v.Interface().(EverywhereReader)
	return ok && r.ReadsEverywhere()
}

// Placed is one place's answer of an --everywhere read: Place names it
// (me, acme, <org>), Out is the operation's own output there.
type Placed[Out any] struct {
	Place string
	Out   Out
}

// PlacedResult is Placed before the operation's type is known (the
// composition root's side of Gather).
type PlacedResult struct {
	Place  string
	Result Result
}

// Gatherer is the optional Entry upgrade of an operation whose reads can
// run --everywhere: it merges the answers of one run per place into one.
type Gatherer interface {
	Gather(parts []PlacedResult) (Result, error)
}

// Gathers sets the operation's merge of its per-place answers (Gatherer)
// and returns the operation, so a definition reads
// op.Define(spec, run).Gathers(g).
func (o *Op[In, Out]) Gathers(g func([]Placed[Out]) Out) *Op[In, Out] {
	o.gather = g
	return o
}

// Gather implements Gatherer: E_UNSUPPORTED when the operation set no
// merge (Gathers), so an input that takes --everywhere without one fails
// loudly instead of answering for one place.
func (o *Op[In, Out]) Gather(parts []PlacedResult) (Result, error) {
	if o.gather == nil {
		return Result{}, errs.New(errs.Unsupported, o.spec.Name+": --everywhere is not supported by this command")
	}
	typed := make([]Placed[Out], 0, len(parts))
	for _, p := range parts {
		if !p.Result.v.IsValid() || p.Result.v.Type() != reflect.TypeFor[Out]() {
			return Result{}, errs.New(errs.Internal, "op: output of another operation passed to "+o.spec.Name)
		}
		// the type check above makes this assertion total (as in Invoke)
		out, ok := p.Result.v.Interface().(Out)
		if !ok {
			return Result{}, errs.New(errs.Internal, "op: output type mismatch for "+o.spec.Name)
		}
		typed = append(typed, Placed[Out]{Place: p.Place, Out: out})
	}
	merged := o.gather(typed)
	return Result{v: reflect.ValueOf(&merged).Elem(), fields: o.outFields()}, nil
}

// everywhereField and storeField are the input fields PlaceDecoder sets.
const (
	everywhereField = "everywhere"
	storeField      = "store"
)

// PlaceDecoder is the decoder of one place's run of an --everywhere read:
// the caller's own input (every filter kept) with --everywhere turned off
// and, when Store is set, --store naming the place (--store me).
type PlaceDecoder struct {
	Inner Decoder
	Store string
}

// Decode implements Decoder.
func (p PlaceDecoder) Decode(dst reflect.Value, fields []FieldInfo) error {
	if err := p.Inner.Decode(dst, fields); err != nil {
		return err
	}
	for _, f := range fields {
		fv := dst.FieldByIndex(f.index)
		switch {
		case f.Name == everywhereField && fv.Kind() == reflect.Bool:
			fv.SetBool(false)
		case f.Name == storeField && p.Store != "" && fv.Kind() == reflect.String:
			fv.SetString(p.Store)
		}
	}
	return nil
}

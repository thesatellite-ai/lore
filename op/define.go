package op

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/model/ids"
)

// Entry is the type-erased view of an operation that surfaces, the runner
// and the docs generator hold. It never exposes an `any`.
type Entry interface {
	Spec() Spec
	InputFields() []FieldInfo
	OutputFields() []FieldInfo
	// Decode fills a fresh input struct through d.
	Decode(d Decoder) (Input, error)
	// Invoke runs the operation's function on a decoded input. Only a
	// Runner calls it, after its checks; a surface that called Invoke
	// directly would bypass the scanner and the audit log.
	Invoke(ctx context.Context, in Input) (Result, error)
}

// Op is one operation with typed input In and output Out.
type Op[In, Out any] struct {
	spec Spec
	run  func(context.Context, In) (Out, error)
	// in and page are read from In's tags on first use (inShape), not in
	// Define: a command line mounts and decodes one operation, and reading
	// every operation's input types was ~13 ms of every lore process
	// (devco:D-826). wire's TestRegistryShapes reads every registered
	// operation's input and output, so a bad tag still fails the build.
	inOnce sync.Once
	in     []FieldInfo
	// out is read from Out's tags on first use (outFields), not in Define:
	// only an invoked operation and the OpenAPI document need it, and
	// reading every operation's output types was ~half of the registry
	// build every lore process pays at startup (fastgate:G1a).
	outOnce sync.Once
	out     []FieldInfo
	// ask builds the operation's own confirm question (Asks); nil = the
	// Runner's generic question.
	ask func(context.Context, In) (string, error)
	// check refuses a bad input before anything opens (Checks); nil = none.
	check func(In) error
	// gather merges one answer per place of an --everywhere read
	// (Gathers, everywhere.go); nil = the operation cannot run so.
	gather func([]Placed[Out]) Out
	// page cuts a list's rows to --limit / --page (page.go); nil when In
	// does not embed PageFlags. Read with in (inShape).
	page *pageShape
}

var _ Entry = (*Op[struct{}, struct{}])(nil)

// Define builds an operation from its spec and typed run function. It
// panics on an invalid name or a nil run function at once. In's struct
// tags (arg, flag, json, desc, ui) and Out's are read on first use
// (InputFields, Decode, Invoke, OutputFields) and panic there on a bad
// tag: those are programmer errors, and wire's TestRegistryShapes reads
// every registered operation's input and output so a bad tag fails the
// build, never a user's run (devco:D-826: reading every operation's tags
// at startup cost every lore process ~13 ms for the one it runs).
func Define[In, Out any](spec Spec, run func(context.Context, In) (Out, error)) *Op[In, Out] {
	if !ValidName(spec.Name) {
		panic(tagError{fmt.Sprintf("op.Define: invalid operation name %q (want noun.verb, snake_case)", spec.Name)})
	}
	if run == nil {
		panic(tagError{"op.Define(" + spec.Name + "): nil run function"})
	}
	return &Op[In, Out]{spec: spec, run: run}
}

// inShape reads In's fields and paging shape on the first call.
func (o *Op[In, Out]) inShape() {
	o.inOnce.Do(func() {
		sh := shapeOf(o.spec.Name, reflect.TypeFor[In](), reflect.TypeFor[Out]())
		o.in, o.page = slices.Clone(sh.in), sh.page
	})
}

// opShape is what Define reads from an operation's In and Out types (the
// output fields are read later, by outShapeOf).
type opShape struct {
	in   []FieldInfo
	page *pageShape
}

// shapeKey names one Define shape: the operation and its two types.
type shapeKey struct {
	name    string
	in, out reflect.Type
}

// shapes keeps each shape read once per process. Why: every App builds
// the whole registry, and a command that opens a second App (lore check
// leaks, run from every commit's commit-msg hook) read every struct tag of
// every operation twice (D-16: about 20-40 ms per registry).
var shapes sync.Map // shapeKey → *opShape

// shapeOf is the shape of the operation name with input in and output
// out, read from the tags the first time (panicking on a bad tag, as
// Define documents) and from shapes after that.
func shapeOf(name string, in, out reflect.Type) *opShape {
	k := shapeKey{name: name, in: in, out: out}
	if v, ok := shapes.Load(k); ok {
		if sh, ok := v.(*opShape); ok {
			return sh
		}
	}
	fields := fieldsOf(name, in, dirInput)
	checkGroups(name, fields)
	namePositionals(name, fields)
	sh := &opShape{in: fields, page: pageShapeOf(name, in, out)}
	shapes.Store(k, sh)
	return sh
}

// outShapes keeps each operation's output fields read once per process,
// for the same reason as shapes.
var outShapes sync.Map // shapeKey → []FieldInfo

// outShapeOf is the output fields of the operation name with output out,
// read from the tags the first time (panicking on a bad tag) and from
// outShapes after that.
func outShapeOf(name string, out reflect.Type) []FieldInfo {
	k := shapeKey{name: name, out: out}
	if v, ok := outShapes.Load(k); ok {
		if fs, ok := v.([]FieldInfo); ok {
			return fs
		}
	}
	fs := fieldsOf(name, out, dirOutput)
	outShapes.Store(k, fs)
	return fs
}

// outFields is o's output fields, read on the first call.
func (o *Op[In, Out]) outFields() []FieldInfo {
	o.outOnce.Do(func() {
		o.out = slices.Clone(outShapeOf(o.spec.Name, reflect.TypeFor[Out]()))
	})
	return o.out
}

// Spec implements Entry.
func (o *Op[In, Out]) Spec() Spec { return o.spec }

// InputFields implements Entry.
func (o *Op[In, Out]) InputFields() []FieldInfo {
	o.inShape()
	return o.in
}

// OutputFields implements Entry.
func (o *Op[In, Out]) OutputFields() []FieldInfo { return o.outFields() }

// Decode implements Entry.
func (o *Op[In, Out]) Decode(d Decoder) (Input, error) {
	o.inShape()
	ptr := reflect.New(reflect.TypeFor[In]())
	if err := d.Decode(ptr.Elem(), o.in); err != nil {
		return Input{}, err
	}
	if err := checkRequired(ptr.Elem(), o.in); err != nil {
		return Input{}, err
	}
	return Input{v: ptr.Elem(), fields: o.in, op: o.spec.Name}, nil
}

// Invoke implements Entry.
func (o *Op[In, Out]) Invoke(ctx context.Context, in Input) (Result, error) {
	if in.op != o.spec.Name || in.v.Type() != reflect.TypeFor[In]() {
		return Result{}, errs.New(errs.Internal, "op: input of "+in.op+" passed to "+o.spec.Name)
	}
	// reflect.Value.Interface returns `any` (stdlib signature); the type
	// check above makes this assertion total, and the value never leaves
	// this line untyped.
	typed, ok := in.v.Interface().(In)
	if !ok {
		return Result{}, errs.New(errs.Internal, "op: input type mismatch for "+o.spec.Name)
	}
	o.inShape()
	var pf PageFlags
	if o.page != nil {
		var err error
		if pf, err = o.page.pageFlags(o.spec.Name, in.v); err != nil {
			return Result{}, err
		}
	}
	out, err := o.run(ctx, typed)
	if err != nil {
		return Result{}, err
	}
	res := Result{v: reflect.ValueOf(&out).Elem(), fields: o.outFields()}
	if o.page != nil {
		if line := o.page.cut(pf, res.v); line != "" {
			res = res.WithTextEdit(func(s string) string {
				if s != "" && !strings.HasSuffix(s, "\n") {
					s += "\n"
				}
				return s + line
			})
		}
	}
	return res, nil
}

// Questioner is the optional Entry upgrade an operation with a confirm
// rule uses to put its real question (a preview: what changes, where it
// goes, who will see it) into the confirm step, so a person at a terminal
// and an agent reading E_NEEDS_CONFIRM see the same text (CLI_REFERENCE
// 2.7). The Runner calls it with the call's context before it asks; ""
// keeps the generic question, an error is returned instead of asking (a
// row that does not exist is reported, not confirmed).
type Questioner interface {
	Question(ctx context.Context, in Input) (string, error)
}

// Asks sets the operation's own confirm question (Questioner) and returns
// the operation, so a definition reads op.Define(spec, run).Asks(q).
func (o *Op[In, Out]) Asks(q func(context.Context, In) (string, error)) *Op[In, Out] {
	o.ask = q
	return o
}

// Question implements Questioner: "" when the operation set no question.
func (o *Op[In, Out]) Question(ctx context.Context, in Input) (string, error) {
	if o.ask == nil {
		return "", nil
	}
	if in.op != o.spec.Name || in.v.Type() != reflect.TypeFor[In]() {
		return "", errs.New(errs.Internal, "op: input of "+in.op+" passed to "+o.spec.Name)
	}
	// the type check above makes this assertion total (as in Invoke)
	typed, ok := in.v.Interface().(In)
	if !ok {
		return "", errs.New(errs.Internal, "op: input type mismatch for "+o.spec.Name)
	}
	return o.ask(ctx, typed)
}

// Prechecker is the optional Entry upgrade an operation uses to refuse a
// bad input (an id that cannot be one, two flags that exclude each other)
// before the Runner opens the app, syncs or runs any hook: opening the app
// can take seconds in a big repo or an org store, and a typo deserves an
// answer at once (bug L-1). The check must need nothing but the input; the
// operation still runs it itself, so every surface refuses the same way.
type Prechecker interface {
	// Prechecks reports whether the operation set a check (Checks): only
	// then does the Runner decode the input early.
	Prechecks() bool
	Precheck(in Input) error
}

// Checks sets the operation's input check (Prechecker) and returns the
// operation, so a definition reads op.Define(spec, run).Checks(c).
func (o *Op[In, Out]) Checks(c func(In) error) *Op[In, Out] {
	o.check = c
	return o
}

// Prechecks implements Prechecker.
func (o *Op[In, Out]) Prechecks() bool { return o.check != nil }

// Precheck implements Prechecker: nil when the operation set no check.
func (o *Op[In, Out]) Precheck(in Input) error {
	if o.check == nil {
		return nil
	}
	if in.op != o.spec.Name || in.v.Type() != reflect.TypeFor[In]() {
		return errs.New(errs.Internal, "op: input of "+in.op+" passed to "+o.spec.Name)
	}
	// the type check above makes this assertion total (as in Invoke)
	typed, ok := in.v.Interface().(In)
	if !ok {
		return errs.New(errs.Internal, "op: input type mismatch for "+o.spec.Name)
	}
	return o.check(typed)
}

// IDArgs returns the input's positional argument values that are row ids
// (prefix_ + 32 hex), in order, plus the --to target when the input has
// one: the words of the Runner's generic confirm question ("memory delete
// mem_…?"). Only ids and a store name: free text never reaches a question,
// which E_NEEDS_CONFIRM carries in its message (no secret there).
func (i Input) IDArgs() []string {
	var pos []FieldInfo
	to := ""
	for _, f := range i.fields {
		fv := i.v.FieldByIndex(f.index)
		switch {
		case f.Arg != NoArg && (f.Type == TypeString || f.Type == TypeStrings):
			pos = append(pos, f)
		case f.Name == "to" && f.Type == TypeString:
			to = fv.String()
		}
	}
	slices.SortStableFunc(pos, func(a, b FieldInfo) int { return a.Arg - b.Arg })
	var out []string
	for _, f := range pos {
		fv := i.v.FieldByIndex(f.index)
		if f.Type == TypeString {
			out = appendID(out, fv.String())
			continue
		}
		for j := range fv.Len() {
			out = appendID(out, fv.Index(j).String())
		}
	}
	if t := strings.TrimSpace(to); t != "" && !strings.ContainsAny(t, " \t\n") {
		out = append(out, "--to "+t)
	}
	return out
}

// appendID appends s when it is a row id.
func appendID(out []string, s string) []string {
	s = strings.TrimSpace(s)
	if _, err := ids.ParseAny(s); err != nil {
		return out
	}
	return append(out, s)
}

// Input is a decoded input struct, read by the Runner (the scanner needs its
// text, the confirm rule its bool fields) without knowing its Go type.
type Input struct {
	v      reflect.Value
	fields []FieldInfo
	op     string
}

// TextValue is one piece of text in an input, for the secret scanner.
type TextValue struct {
	// Field is the json name; for a map entry, "name.key".
	Field string
	Text  string
}

// Texts returns every string the input carries: string fields, every item
// of a []string, every key and value of a map. The Runner scans them all.
func (i Input) Texts() []TextValue { return texts(i.v, i.fields, "") }

// texts collects the strings of struct v; prefix names the group a nested
// item belongs to ("children."), so every item of a repeated group is
// scanned under one stable field name (no index: allow rows key on field).
func texts(v reflect.Value, fields []FieldInfo, prefix string) []TextValue {
	var out []TextValue
	for _, f := range fields {
		fv := v.FieldByIndex(f.index)
		name := prefix + f.Name
		switch f.Type {
		case TypeString:
			out = append(out, TextValue{Field: name, Text: fv.String()})
		case TypeStrings:
			for j := range fv.Len() {
				out = append(out, TextValue{Field: name, Text: fv.Index(j).String()})
			}
		case TypeStringMap:
			iter := fv.MapRange()
			for iter.Next() {
				k := iter.Key().String()
				out = append(out, TextValue{Field: name, Text: k}, TextValue{Field: name + "." + k, Text: iter.Value().String()})
			}
		case TypeList:
			if f.Group { // the only input list; outputs are never scanned
				for j := range fv.Len() {
					out = append(out, texts(fv.Index(j), f.Fields, name+".")...)
				}
			}
		case TypeBool, TypeInt, TypeUint, TypeFloat, TypeDuration, TypeText, TypeObject:
		}
	}
	return out
}

// TargetNamer is an optional method of an input struct whose target store
// is not a `to` field the caller types but is named elsewhere (mission
// apply: the plan file's `to:`). The Runner reads it to attach a
// `<store>/<folder>` target before the run, exactly as for `--to`, so
// both spellings resolve the same way (BUG-T8). An error means the name
// cannot be read yet; the Runner leaves the reporting to the operation.
type TargetNamer interface {
	TargetName() (string, error)
}

// TargetFielder is an optional method of an input struct whose write
// target is a flag the caller types under another name than `to`:
// TargetField is that field's json name (handoff add: "store", its --to
// being the old alias of --for). The Runner then treats the field as it
// treats `to` everywhere (team/company aliases, `<store>/<folder>`
// attaching, the call's target, me and outside-repo routing), so the one
// write command that spells its target --store reaches the same places
// (devco D-966: it refused "no store named <store>/<folder> is attached"
// writing its actor row in a repo linked to another folder).
type TargetFielder interface {
	TargetField() string
}

// TargetFieldName is the json name of the field an input names its write
// target in through TargetFielder; ok is false for an input without one.
func (i Input) TargetFieldName() (field string, ok bool) {
	if !i.v.IsValid() || !i.v.CanInterface() {
		return "", false
	}
	// reflect.Value.Interface returns the stdlib's untyped value; it is
	// narrowed to TargetFielder on this line and never kept untyped.
	t, isFielder := i.v.Interface().(TargetFielder)
	if !isFielder || t.TargetField() == "" {
		return "", false
	}
	return t.TargetField(), true
}

// NamedTarget returns the target an input names through TargetNamer (or
// the text of its TargetFielder field); ok is false when the input has no
// such method or it could not be read.
func (i Input) NamedTarget() (name string, ok bool) {
	if !i.v.IsValid() || !i.v.CanInterface() {
		return "", false
	}
	if field, isField := i.TargetFieldName(); isField {
		for _, tv := range i.Texts() {
			if tv.Field == field {
				return strings.TrimSpace(tv.Text), true
			}
		}
		return "", true
	}
	// reflect.Value.Interface returns the stdlib's untyped value; it is
	// narrowed to TargetNamer on this line and never kept untyped.
	t, isNamer := i.v.Interface().(TargetNamer)
	if !isNamer {
		return "", false
	}
	n, err := t.TargetName()
	if err != nil {
		return "", false
	}
	return n, true
}

// targetAliasKey carries the Runner's rewrite of a named target.
type targetAliasKey struct{}

// targetAlias is one rewrite: the name the input gave and the attached name.
type targetAlias struct{ from, to string }

// WithTargetAlias records that the target from is attached as to (a
// `<store>/<folder>` that names a store already attached at that folder),
// for an operation whose target is not a `to` field (TargetNamer).
func WithTargetAlias(ctx context.Context, from, to string) context.Context {
	return context.WithValue(ctx, targetAliasKey{}, targetAlias{from: from, to: to})
}

// TargetAlias returns the attached name of target name: the Runner's
// rewrite when it recorded one for name, else name itself.
func TargetAlias(ctx context.Context, name string) string {
	if a, ok := ctx.Value(targetAliasKey{}).(targetAlias); ok && a.from == name {
		return a.to
	}
	return name
}

// Bool returns the value of the bool field with json name name; ok is false
// when there is no such bool field.
func (i Input) Bool(name string) (value, ok bool) {
	for _, f := range i.fields {
		if f.Name == name && f.Type == TypeBool {
			return i.v.FieldByIndex(f.index).Bool(), true
		}
	}
	return false, false
}

// String returns the value of the string field with json name name; ok is
// false when there is no such string field. Why: the run's gates read one
// flag of an op before it runs (task next --store outside a code repo is
// no repo-only read, devco:D-666), as Bool does for a switch.
func (i Input) String(name string) (value string, ok bool) {
	for _, f := range i.fields {
		if f.Name == name && f.Type == TypeString {
			return i.v.FieldByIndex(f.index).String(), true
		}
	}
	return "", false
}

// Op returns the name of the operation the input was decoded for.
func (i Input) Op() string { return i.op }

// Result is an operation's output, ready for a surface to print.
type Result struct {
	v      reflect.Value
	fields []FieldInfo
	// edit rewrites the human text (Texter) after the operation ran: the
	// Runner's step for something no single operation knows (a delete the
	// engine purged instead of trashing, P3-DEL-1). Nil = none.
	edit func(string) string
	// top are top-level text fields the Runner adds to the JSON form
	// (WithTopText, topfield.go: the folder a read was routed to).
	top []topText
}

// WithTextEdit returns r whose human text (Text) is passed through edit
// after any edit already set. The JSON form is never edited: it carries the
// operation's own fields (and any WithTopText field).
func (r Result) WithTextEdit(edit func(string) string) Result {
	if prev := r.edit; prev != nil {
		r.edit = func(s string) string { return edit(prev(s)) }
		return r
	}
	r.edit = edit
	return r
}

// Text returns the output's own human form (Texter) with the Runner's
// edits applied; ok is false when the output has none (the surface then
// prints its generic `name: value` form).
func (r Result) Text() (text string, ok bool) {
	if !r.v.IsValid() || !r.v.CanInterface() {
		return "", false
	}
	// Interface() is the reflect boundary; it is narrowed at once.
	t, isTexter := r.v.Interface().(Texter)
	if !isTexter {
		return "", false
	}
	text = t.Text()
	if r.edit != nil {
		text = r.edit(text)
	}
	return text, true
}

// Fields describes the output struct.
func (r Result) Fields() []FieldInfo { return r.fields }

// Value is the output struct, for table and text printers that walk Fields.
func (r Result) Value() reflect.Value { return r.v }

// JSON marshals the output struct (REST body, --json).
func (r Result) JSON() ([]byte, error) {
	if !r.v.IsValid() {
		return []byte("{}"), nil
	}
	// json.Marshal takes `any` (stdlib signature): the concrete output
	// struct goes straight in and nothing untyped comes back.
	b, err := json.Marshal(r.v.Interface())
	if err != nil {
		return nil, errs.Wrap(errs.Internal, "op: encode result", err)
	}
	return r.spliceTop(b)
}

// checkRequired refuses a decoded input whose required fields are zero.
func checkRequired(v reflect.Value, fields []FieldInfo) error {
	for _, f := range fields {
		if f.Required && !f.AfterLookup && v.FieldByIndex(f.index).IsZero() {
			return errs.New(errs.InvalidInput, "missing required field "+f.Name).WithHint(requiredHint(f))
		}
	}
	return nil
}

// requiredHint tells a person how to give a missing required field on the
// CLI (INTEG-QUESTIONS-10: `lore secrets rule off <id>` without --reason
// said only "missing required field reason"): the flag, or the argument
// position; a field with neither is named for the JSON body.
func requiredHint(f FieldInfo) string {
	switch {
	case f.Flag != "":
		return "pass --" + f.Flag + ` "<` + f.Name + `>"`
	case f.Arg != NoArg:
		return "give " + f.Name + " as argument " + strconv.Itoa(f.Arg+1)
	default:
		return "set " + f.Name + " in the request body"
	}
}

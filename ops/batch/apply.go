package batch

// apply.go — `lore batch apply --file <jsonl>` (devco D-925, owner's
// 440-action import: every `lore memory add|edit|archive` and `lore meta
// set` was its own store write, so its own git commit (and push), and 440
// actions took hours).
//
// One line of the file is one write op with its input, the JSON body the
// op takes on REST (its flag names, `-` or `_`):
//
//	{"op": "memory add", "input": {"to": "<store>/<folder>", "body": "…"}}
//	{"op": "rule.edit",  "input": {"id": "rul_…", "body": "…"}}
//	{"op": "meta set",   "input": {"id": "mem_…", "pair": "team=core"}}
//
//	read + check every line   unknown op, an op that is not a row write,
//	                          a bad input: refused, nothing written
//	run every line staged     the op's own Run path (validation, secret
//	                          scan, policy, roles, client folders), with
//	                          its writes held in one stage
//	CommitEach                one backend write (one commit) per store,
//	                          all under one bat_ id: `lore batch undo`
//	--dry-run                 the same runs, then the stage is dropped
//
// The role rule (devco:D-1038): each line's rows are judged by the write
// guard as the line is staged (engine.GuardStagedSince; a dry run's
// check-only stage judges them at put), so a line a member may not write
// (an edit of a company must rule, an add outside their teams' folders)
// is found before any store write, and the dry run refuses exactly as the
// apply does. The batch stays atomic: any such line refuses the whole
// file, listing every one of them with why, and nothing is written.
// --skip-refused applies the other lines instead and writes the refused
// ones to <file>.refused.jsonl, for an admin to apply as it is.
//
// A line that writes a row an earlier line of the file already wrote
// (two edits of one row) cannot join the stage (it cannot read its own
// rows back): what is staged is written first, then that line starts the
// next stage, so the file still ends as the lines say, with one more
// commit per such split.
//
// Branch layers (devco:D-1052): on a code branch with its own notes every
// line goes into that branch's notes, as a single add or edit does. The
// dry run and the apply name that target (Targets) and the command that
// sends the file to the shared notes instead; the apply says so on stderr
// before its first store write. --no-layer sends every line to the shared
// notes (the flag of every add and edit, read by engine.Run like theirs);
// a line's own "no_layer" is refused, since a stage writes each store in
// one place.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/thesatellite-ai/lore/engine"
	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/op"
	"github.com/thesatellite-ai/lore/ops/internal/bulk"
	"github.com/thesatellite-ai/lore/ops/internal/upgrade"
	"github.com/thesatellite-ai/lore/store"
)

// OpApply is `lore batch apply`.
const OpApply = "batch.apply"

// Limits and words of batch.apply.
const (
	// maxApplyBytes bounds the file read (a few thousand rows of notes).
	maxApplyBytes = 64 << 20
	// maxApplyErrors is how many bad lines one refusal lists.
	maxApplyErrors = 20
	commentMark    = "#"
)

// applyVerbs are the last name parts of the ops a line may run: the row
// writes that go through the engine's staged write path (add, edit,
// archive, metadata). Deletes, moves and restores write straight to the
// store (they may span stores) and setup/config ops write files, so they
// would break the one-commit-per-store promise: they are refused with the
// command to run instead.
var applyVerbs = []string{"add", "edit", "archive", "unarchive", "set", "unset", "attach", "detach", "invalidate"}

// applyNotNouns are nouns whose add/edit/set ops change setup, roster or
// config rather than notes: refused for the same reason.
var applyNotNouns = []string{"batch", "branch", "config", "identity", "member", "org", "pin", "policy", "project", "repo", "setup", "store", "team", "vars", "actor", "secrets", "external_source", "pii_pattern", "contact_type", "role"}

// applyNotOps are single ops of an allowed noun that register settings the
// later lines of the same file would read (a staged write is not visible to
// reads): `meta add` then `meta set` of that key in one file would fail.
var applyNotOps = []string{"meta.add", "meta.edit", "meta.value.add", "tag.add", "tag.edit"}

// ApplyIn is the input of batch.apply.
type ApplyIn struct {
	File   string `json:"file" arg:"0" desc:"a JSON-lines file: one write per line, {\"op\": \"memory add\", \"input\": {<the op's flags>}}; blank and # lines are skipped"`
	DryRun bool   `json:"dry_run,omitempty" flag:"dry-run" desc:"run every line's checks and write nothing"`
	// SkipRefused applies the lines the role rule lets the caller write
	// and writes the rest to <file>.refused.jsonl (devco:D-1038).
	SkipRefused bool `json:"skip_refused,omitempty" flag:"skip-refused" desc:"apply the lines you may write and write the lines only an admin of the org may write to <file>.refused.jsonl, for an admin to apply"`
	// NoLayer is the --no-layer of every add and edit, for the whole
	// file (devco:D-1052); engine.Run binds it to the context by name.
	NoLayer bool `json:"no_layer,omitempty" flag:"no-layer" desc:"on a code branch with its own notes (a branch layer), write every line to the shared notes instead"`
}

// Target is where a batch apply writes one store's lines (devco:D-1052).
type Target struct {
	// Store is the store as the output names it.
	Store string `json:"store"`
	// Layer is the code branch's notes the lines go to ("feat/x notes of
	// app"); "" for the folder's shared notes.
	Layer string `json:"layer,omitempty"`
	// Branch is the code branch of Layer.
	Branch string `json:"branch,omitempty"`
}

// LayerTargeter is the Env upgrade that says where a write goes (*wire.App
// has it): ok is false for a store with no branch layers, which needs no
// target line.
type LayerTargeter interface {
	WriteTarget(ctx context.Context, src store.Source) (t Target, ok bool)
}

// noticeOut is where the apply names a branch-layer target before its
// first store write (a var so a test reads it).
var noticeOut io.Writer = os.Stderr

// RefusedLine is a line of the file the role rule refuses the caller
// (devco:D-1038): its rows, each with why.
type RefusedLine struct {
	// Line is the 1-based line number in the file.
	Line int `json:"line"`
	// Op is the line's operation ("rule.edit").
	Op string `json:"op"`
	// Rows are the line's refused rows.
	Rows []RefusedRow `json:"rows"`
}

// RefusedRow is one refused row of a line.
type RefusedRow struct {
	ID  string `json:"id"`
	Why string `json:"why"`
}

// ApplyOut is the output of batch.apply.
type ApplyOut struct {
	// Batch is the bat_ id every written row carries ("" for --dry-run).
	Batch string `json:"batch"`
	// Lines is how many ops the file held (blank and # lines not counted).
	Lines int `json:"lines"`
	// Stores is each store written, in first-written order.
	Stores []string `json:"stores"`
	// Writes is how many store writes (git commits on a store clone) the
	// apply made: one per store, one more per line that wrote a row an
	// earlier line already wrote.
	Writes int  `json:"writes"`
	DryRun bool `json:"dry_run"`
	// Refused are the lines --skip-refused left out (devco:D-1038).
	Refused []RefusedLine `json:"refused,omitempty"`
	// RefusedFile is where --skip-refused wrote them ("" on --dry-run).
	RefusedFile string `json:"refused_file,omitempty"`
	// Ask is who may write the refused lines ("an admin of acme (Ada)").
	Ask string `json:"ask,omitempty"`
	// Targets are where the lines go, per store with branch layers
	// (devco:D-1052): a code branch's notes or the shared notes.
	Targets []Target `json:"targets,omitempty"`
	// NoLayerCommand sends the same file to the shared notes; set when a
	// target is a branch layer.
	NoLayerCommand string `json:"no_layer_command,omitempty"`
}

// Text implements op.Texter.
func (o ApplyOut) Text() string {
	stores := strings.Join(o.Stores, ", ")
	if stores == "" {
		stores = "none"
	}
	if o.DryRun {
		would := "every one would be written"
		if len(o.Refused) > 0 {
			would = strconv.Itoa(o.Lines-len(o.Refused)) + " line(s) would be written"
		}
		return "checked " + strconv.Itoa(o.Lines) + " line(s): " + would + " (stores: " + stores +
			"); nothing written (--dry-run)\n" + o.targetText() + o.refusedText()
	}
	return "applied " + strconv.Itoa(o.Lines-len(o.Refused)) + " line(s) in " + strconv.Itoa(o.Writes) + " store write(s) (stores: " + stores +
		"); batch " + o.Batch + " (undo: lore batch undo --id " + o.Batch + ")\n" + o.targetText() + o.refusedText()
}

// targetText is one line per target: where the lines go and, for a code
// branch's notes, the command that sends them to the shared notes.
func (o ApplyOut) targetText() string {
	var b strings.Builder
	for _, t := range o.Targets {
		b.WriteString(targetLine(t, o.DryRun, o.NoLayerCommand) + "\n")
	}
	return b.String()
}

// targetLine says where a batch's lines for t.Store go (would go, for a
// dry run) and, for a branch layer, how to send them to the shared notes.
func targetLine(t Target, dry bool, noLayer string) string {
	verb := "written to"
	if dry {
		verb = "would go to"
	}
	if t.Layer == "" {
		return "target: " + verb + " the shared notes" + storeSuffix(t.Store)
	}
	line := "target: " + verb + " the " + t.Layer + storeSuffix(t.Store) + ", a branch layer: not shared with the default branch until the branch lands"
	if noLayer != "" {
		line += "; for the shared notes instead run: " + noLayer
	}
	return line
}

// storeSuffix names a store after a target (" (store acme)").
func storeSuffix(s string) string {
	if s == "" {
		return ""
	}
	return " (store " + s + ")"
}

// refusedText lists the lines --skip-refused left out and the line an
// admin runs for them.
func (o ApplyOut) refusedText() string {
	if len(o.Refused) == 0 {
		return ""
	}
	t := "skipped " + strconv.Itoa(len(o.Refused)) + " line(s) only an admin of the org may write:\n" + refusedList(o.Refused)
	if o.RefusedFile == "" {
		return t + "(without --dry-run they are written to <file>.refused.jsonl for an admin to apply)\n"
	}
	return t + "written to " + o.RefusedFile + "; ask " + askOrAdmin(o.Ask) + " to run: lore batch apply --file " + shellQuote(o.RefusedFile) + "\n"
}

// askOrAdmin is who may write refused lines: the guard's named admins,
// else any admin of the org.
func askOrAdmin(ask string) string {
	if ask == "" {
		return "an admin of the org"
	}
	return ask
}

// refusedList is one line per refused row: "  line 4 (rule.edit): rul_… is …".
func refusedList(lines []RefusedLine) string {
	var b strings.Builder
	for _, l := range lines {
		for _, r := range l.Rows {
			b.WriteString("  line " + strconv.Itoa(l.Line) + " (" + l.Op + "): " + r.Why + "\n")
		}
	}
	return b.String()
}

// shellQuote quotes p for a shell when it holds anything but plain path
// characters.
func shellQuote(p string) string {
	if strings.IndexFunc(p, func(r rune) bool {
		return !(r == '/' || r == '.' || r == '-' || r == '_' || r == '~' || r == ':' || r == '\\' ||
			(r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9'))
	}) < 0 {
		return p
	}
	return "'" + strings.ReplaceAll(p, "'", `'\''`) + "'"
}

// LineRunner is the Env upgrade batch.apply runs its lines through
// (*wire.App has it): the registry that names each line's op, and the
// surface's own Run path for one op, so a line gets exactly the checks the
// same command gets on the CLI.
type LineRunner interface {
	Registry() *op.Registry
	RunLine(ctx context.Context, e op.Entry, d op.Decoder) (op.Result, error)
}

// applyLine is one parsed line of the file.
type applyLine struct {
	n     int // 1-based line number in the file
	name  string
	entry op.Entry
	body  []byte
}

// rawLine is the JSON shape of one line.
type rawLine struct {
	Op    string          `json:"op"`
	Input json.RawMessage `json:"input"`
}

func applyEntry(o ops) op.Entry {
	return op.Define(op.Spec{Name: OpApply,
		Summary:    "Apply a file of row writes (adds, edits, archives, metadata) as one commit per store, every line checked like the single command",
		Permission: op.PermWrite, Access: op.AccessWrite, Confirm: op.ConfirmRule{MayAsk: true},
		Errors: []errs.Code{errs.InvalidInput, errs.InvalidID, errs.NotFound, errs.AmbiguousID, errs.SecretDetected, errs.NeedsConfirm,
			errs.Cancelled, errs.PolicyDenied, errs.ConfigInvalid, errs.Stale, errs.StoreReadOnly, errs.StoreLocked, errs.StoreUnreachable,
			errs.Unsupported, errs.Internal},
		Examples: []op.Example{{Title: "apply hundreds of writes as one commit per store", CLI: "lore batch apply --file notes.jsonl", Want: "applied"}}}, o.apply)
}

func (o ops) apply(ctx context.Context, in ApplyIn) (ApplyOut, error) {
	r, ok := upgrade.As[LineRunner](o.env)
	if !ok {
		return ApplyOut{}, errs.New(errs.Unsupported, "batch apply: this surface cannot run writes")
	}
	raw, err := readApplyFile(in.File)
	if err != nil {
		return ApplyOut{}, err
	}
	lines, err := parseApply(r.Registry(), raw, applyLineRule{file: in.File, noLayer: in.NoLayer})
	if err != nil {
		return ApplyOut{}, err
	}
	out := ApplyOut{Lines: len(lines), Stores: []string{}, DryRun: in.DryRun}
	if len(lines) == 0 {
		return out, errs.New(errs.InvalidInput, "batch apply: "+in.File+" holds no op lines").
			WithHint(`one write per line: {"op": "memory add", "input": {"to": "<store>/<folder>", "body": "…"}}`)
	}
	bctx, id, err := bulk.Begin(ctx, bulk.KindApply)
	if err != nil {
		return out, err
	}
	if !in.DryRun {
		out.Batch = id.String()
	}
	bctx = store.WithCommitTitle(bctx, "batch apply: "+strconv.Itoa(len(lines))+" ops from "+filepath.Base(in.File)+", batch "+id.String())
	var skip []RefusedLine
	ask := ""
	if in.SkipRefused && !in.DryRun {
		// devco:D-1038: a check-only run of every line first finds the
		// lines the role rule refuses (a refused line's rows would be in
		// the stage already), then the real run leaves them out
		check := ApplyOut{Lines: len(lines), Stores: []string{}, DryRun: true}
		c := applier{run: r, ctx: engine.WithCheckOnly(bctx), dry: true, out: &check, what: "batch apply --skip-refused", unit: "line"}
		if err = c.all(lines, nil); err != nil {
			return out, err
		}
		skip, ask = c.refused, c.ask
	}
	a := applier{run: r, ctx: bctx, dry: in.DryRun, out: &out, what: "batch apply", unit: "line",
		noLayerCmd: "lore batch apply --file " + shellQuote(in.File) + " --no-layer", targeter: o.targeter()}
	if err = a.all(lines, skip); err != nil {
		return out, err
	}
	if len(a.refused) > 0 && !in.SkipRefused {
		return out, a.refusedErr(in.File)
	}
	if len(skip) > 0 {
		a.refused, a.ask = skip, ask
	} else if len(a.refused) > 0 && !in.DryRun {
		// a line refused in the real run that the check passed: the
		// stage held its rows and was dropped, nothing was written
		return out, a.refusedErr(in.File)
	}
	out.Refused, out.Ask = a.refused, a.ask
	if in.DryRun {
		return out, nil
	}
	if err = a.flush(); err != nil {
		return out, a.failed(applyLine{}, err)
	}
	if len(skip) > 0 {
		out.RefusedFile = refusedPath(in.File)
		if err = writeRefused(out.RefusedFile, raw, skip); err != nil {
			return out, errs.Prefix("batch apply: the "+strconv.Itoa(out.Lines-len(skip))+" other line(s) were written in batch "+out.Batch+", but the refused lines could not be written to "+out.RefusedFile, err)
		}
	}
	return out, nil
}

// all runs lines (but the ones in skip) into the applier's stages. A line
// the role rule refuses is noted (a.refused) and the run goes on, so every
// such line is found; from the first one on no stage is written. A dry
// run's last stage is dropped; a real run's is left open for flush.
func (a *applier) all(lines []applyLine, skip []RefusedLine) error {
	a.open()
	for _, l := range lines {
		if slices.ContainsFunc(skip, func(r RefusedLine) bool { return r.Line == l.n }) {
			continue
		}
		if _, err := a.line(l); err != nil {
			engine.Discard(a.stage)
			return a.failed(l, err)
		}
	}
	if a.dry || len(a.refused) > 0 {
		a.note(engine.StagedStores(a.stage))
		engine.Discard(a.stage)
	}
	return nil
}

// applier runs the lines of one apply.
type applier struct {
	run   LineRunner
	ctx   context.Context
	stage context.Context
	dry   bool
	out   *ApplyOut
	// what names the command in errors ("batch apply"); unit is one of
	// its steps ("line" of the file, "note" of import docs).
	what, unit string
	// done is how many lines were run into stages already written.
	done, staged int
	// refused are the lines the role rule refused (devco:D-1038); ask is
	// who may write them.
	refused []RefusedLine
	ask     string
	// noLayerCmd is the same command with --no-layer (devco:D-1052);
	// targeter says where each store's lines go (nil: no target lines).
	noLayerCmd string
	targeter   LayerTargeter
}

// targeter is the Env's LayerTargeter, nil without one.
func (o ops) targeter() LayerTargeter {
	t, _ := upgrade.As[LayerTargeter](o.env)
	return t
}

// target notes where the staged stores not seen yet go (devco:D-1052),
// asked with the stage's context (its --no-layer); before a real apply
// writes into a code branch's notes it says so on stderr, with the
// --no-layer command.
func (a *applier) target(staged []store.Source) {
	if a.targeter == nil {
		return
	}
	for _, src := range staged {
		if slices.ContainsFunc(a.out.Targets, func(t Target) bool { return t.Store == string(src) }) {
			continue
		}
		t, ok := a.targeter.WriteTarget(a.stage, src)
		if !ok {
			continue
		}
		t.Store = string(src)
		a.out.Targets = append(a.out.Targets, t)
		if t.Layer == "" {
			continue
		}
		a.out.NoLayerCommand = a.noLayerCmd
		if !a.dry {
			_, _ = fmt.Fprintln(noticeOut, "lore: "+targetLine(t, true, a.out.NoLayerCommand)) // a notice: a closed stderr loses nothing
		}
	}
}

// open starts a fresh stage.
func (a *applier) open() { a.stage = engine.Staging(a.ctx) }

// line runs one line into the open stage and returns the op's result. A
// line that writes a row the stage already holds lands the stage first and
// runs again in a new one.
func (a *applier) line(l applyLine) (op.Result, error) {
	mark := engine.MarkStage(a.stage)
	res, err := a.run.RunLine(a.stage, l.entry, op.JSONDecoder{Body: l.body})
	if errors.Is(err, store.ErrBatch) {
		if a.dry || len(a.refused) > 0 {
			// a refused line keeps every stage from being written
			a.note(engine.StagedStores(a.stage))
			engine.Discard(a.stage)
		} else if ferr := a.flush(); ferr != nil {
			return res, ferr
		}
		a.open()
		mark = engine.MarkStage(a.stage)
		res, err = a.run.RunLine(a.stage, l.entry, op.JSONDecoder{Body: l.body})
	}
	if err == nil {
		// devco:D-1038: the role rule judges this line's rows now, not
		// the whole stage at its write
		err = engine.GuardStagedSince(a.stage, mark)
	}
	var gr *engine.GuardRefused
	if errors.As(err, &gr) && len(gr.Rows) > 0 {
		rl := RefusedLine{Line: l.n, Op: l.name}
		for _, r := range gr.Rows {
			rl.Rows = append(rl.Rows, RefusedRow{ID: r.ID, Why: r.Why})
		}
		a.refused = append(a.refused, rl)
		a.ask = gr.Ask
		return res, nil
	}
	if err != nil {
		return res, err
	}
	a.staged++
	a.target(engine.StagedStores(a.stage))
	return res, nil
}

// refusedErr is the E_REFUSED of a file holding lines the role rule
// refuses: every one of them with why, nothing written, and the two ways
// on (devco:D-1038).
func (a *applier) refusedErr(file string) error {
	n := strconv.Itoa(len(a.refused))
	what := a.what
	if a.dry {
		what += " (--dry-run)"
	}
	e := errs.New(errs.Refused, what+": "+n+" "+a.unit+"(s) change what only an admin of the org may change, so nothing was written:\n"+strings.TrimSuffix(refusedList(a.refused), "\n"))
	if file == "" {
		return e.WithHint("leave them out, or ask " + askOrAdmin(a.ask) + " to make them")
	}
	f := shellQuote(file)
	return e.WithHint("apply the other lines with: lore batch apply --file " + f + " --skip-refused (it writes these " + n + " line(s) to " +
		shellQuote(refusedPath(file)) + "), then ask " + askOrAdmin(a.ask) + " to run: lore batch apply --file " + shellQuote(refusedPath(file)))
}

// refusedPath is where --skip-refused writes the refused lines of file:
// next to it, "notes.jsonl" -> "notes.refused.jsonl".
func refusedPath(file string) string {
	ext := filepath.Ext(file)
	return strings.TrimSuffix(file, ext) + ".refused" + ext
}

// writeRefused writes the refused lines of raw (the file as read), each as
// it was, to path.
func writeRefused(path string, raw []byte, refused []RefusedLine) error {
	var b bytes.Buffer
	for i, t := range bytes.Split(raw, []byte("\n")) {
		if slices.ContainsFunc(refused, func(r RefusedLine) bool { return r.Line == i+1 }) {
			b.Write(bytes.TrimRight(t, "\r"))
			b.WriteByte('\n')
		}
	}
	return os.WriteFile(path, b.Bytes(), 0o600)
}

// flush writes the open stage, one store write per store.
func (a *applier) flush() error {
	written, _, err := engine.CommitEach(a.stage)
	a.note(written)
	a.out.Writes += len(written)
	if err != nil {
		return err
	}
	a.done += a.staged
	a.staged = 0
	return nil
}

// note adds stores to the output's list.
func (a *applier) note(stores []store.Source) {
	for _, s := range stores {
		if !slices.Contains(a.out.Stores, string(s)) {
			a.out.Stores = append(a.out.Stores, string(s))
		}
	}
}

// failed is the error of a refused line (l zero: the final store write),
// naming what was written before it.
func (a *applier) failed(l applyLine, err error) error {
	what := a.what
	if l.n > 0 {
		what += ": " + a.unit + " " + strconv.Itoa(l.n) + " (" + l.name + ")"
	}
	if a.dry {
		return errs.Prefix(what+" (--dry-run, nothing written)", err)
	}
	if a.out.Writes == 0 {
		return errs.Prefix(what+"; nothing written", err)
	}
	b := a.out.Batch
	if l.n == 0 {
		return errs.Prefix(what+": a store write failed after "+strconv.Itoa(a.out.Writes)+" store write(s) landed ("+
			strings.Join(a.out.Stores, ", ")+") in batch "+b+" (undo: lore batch undo --id "+b+")", err)
	}
	return errs.Prefix(what+"; the "+strconv.Itoa(a.done)+" "+a.unit+"(s) before it were written in batch "+b+
		" (undo: lore batch undo --id "+b+"; or fix the line, drop the written lines and apply again)", err)
}

// readApplyFile reads at most maxApplyBytes of path.
func readApplyFile(path string) ([]byte, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errs.New(errs.InvalidInput, "batch apply: name the file to apply").WithHint("lore batch apply --file <file.jsonl>")
	}
	fh, err := os.Open(filepath.Clean(path))
	if err != nil {
		return nil, errs.Wrap(errs.InvalidInput, "batch apply: open "+path, err).WithHint("check the path: it must name a readable JSON-lines file")
	}
	defer func() { _ = fh.Close() }() // read only
	b, err := io.ReadAll(io.LimitReader(fh, maxApplyBytes+1))
	if err != nil {
		return nil, errs.Wrap(errs.InvalidInput, "batch apply: read "+path, err)
	}
	if len(b) > maxApplyBytes {
		return nil, errs.New(errs.InvalidInput, "batch apply: "+path+" is over "+strconv.Itoa(maxApplyBytes)+" bytes").
			WithHint("split it into several files and apply each")
	}
	return b, nil
}

// parseApply checks every line before anything runs: the JSON shape, a
// known op that may run in a batch, and an input the op decodes. Every bad
// line (up to maxApplyErrors) is listed in one E_INVALID_INPUT.
func parseApply(reg *op.Registry, raw []byte, rule applyLineRule) ([]applyLine, error) {
	var out []applyLine
	var bad []string
	for i, text := range bytes.Split(raw, []byte("\n")) {
		t := bytes.TrimSpace(text)
		if len(t) == 0 || bytes.HasPrefix(t, []byte(commentMark)) {
			continue
		}
		l, err := parseApplyLine(reg, i+1, t, rule)
		if err != nil {
			bad = append(bad, "  line "+strconv.Itoa(i+1)+": "+err.Error())
			continue
		}
		out = append(out, l)
	}
	if len(bad) == 0 {
		return out, nil
	}
	n := len(bad)
	if n > maxApplyErrors {
		bad = append(bad[:maxApplyErrors], "  and "+strconv.Itoa(n-maxApplyErrors)+" more")
	}
	return nil, errs.New(errs.InvalidInput, "batch apply: "+strconv.Itoa(n)+" line(s) cannot run; nothing written:\n"+strings.Join(bad, "\n")).
		WithHint(`fix each line as it says, then apply again; a line is {"op": "memory add", "input": {"body": "…"}}`)
}

// applyLineRule is what a line's input is checked against beyond its op:
// the apply's own file and --no-layer (devco:D-1052).
type applyLineRule struct {
	file    string
	noLayer bool
}

// parseApplyLine checks one line.
func parseApplyLine(reg *op.Registry, n int, t []byte, rule applyLineRule) (applyLine, error) {
	var rl rawLine
	dec := json.NewDecoder(bytes.NewReader(t))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&rl); err != nil {
		return applyLine{}, errors.New(`not a {"op": …, "input": {…}} object: ` + err.Error())
	}
	name := opName(rl.Op)
	if name == "" {
		return applyLine{}, errors.New(`no "op" (the command, e.g. "memory add")`)
	}
	e, ok := reg.Lookup(name)
	if !ok {
		return applyLine{}, errors.New("unknown op " + strconv.Quote(rl.Op) + " (write it as the command: \"memory add\", \"rule edit\", \"meta set\")")
	}
	if why := notApplicable(e.Spec()); why != "" {
		return applyLine{}, errors.New(strconv.Quote(rl.Op) + " cannot run in a batch apply: " + why)
	}
	body, err := inputBody(rl.Input, rule)
	if err != nil {
		return applyLine{}, err
	}
	if _, err = e.Decode(op.JSONDecoder{Body: body}); err != nil {
		return applyLine{}, errors.New(strings.TrimSpace(errs.EnvelopeOf(err).Error.Message))
	}
	return applyLine{n: n, name: strings.ReplaceAll(name, ".", " "), entry: e, body: body}, nil
}

// inputNoLayer is the JSON name of every add and edit's --no-layer.
const inputNoLayer = "no_layer"

// opName is the registry name of a line's op: "memory add", "memory.add"
// and "lore memory add" all name memory.add.
func opName(s string) string {
	f := strings.Fields(strings.ReplaceAll(strings.TrimSpace(s), ".", " "))
	if len(f) > 0 && f[0] == "lore" {
		f = f[1:]
	}
	for i := range f {
		f[i] = strings.ReplaceAll(f[i], "-", "_")
	}
	return strings.Join(f, ".")
}

// notApplicable is why spec cannot run as a line ("" when it can).
func notApplicable(s op.Spec) string {
	parts := strings.Split(s.Name, ".")
	verb := parts[len(parts)-1]
	switch {
	case s.Access != op.AccessWrite || s.Local || s.Hidden:
		return "it is not a row write"
	case slices.Contains(applyNotNouns, parts[0]):
		return "it changes setup or the roster, not notes; run it on its own"
	case slices.Contains(applyNotOps, s.Name):
		return "it registers what later lines read; run `lore " + strings.ReplaceAll(s.Name, ".", " ") + "` before the apply"
	case !slices.Contains(applyVerbs, verb):
		return "only add, edit, archive, unarchive and metadata set/unset lines run in a batch; run `lore " +
			strings.ReplaceAll(s.Name, ".", " ") + "` on its own"
	}
	return ""
}

// inputBody is a line's input as the op's JSON body, with flag spellings
// (dry-run) turned into JSON names (dry_run). A line cannot ask a preview
// of its own: --dry-run of the apply covers the file.
func inputBody(in json.RawMessage, rule applyLineRule) ([]byte, error) {
	if len(bytes.TrimSpace(in)) == 0 {
		return []byte("{}"), nil
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(in, &m); err != nil {
		return nil, errors.New(`"input" is not an object of the op's flags: ` + err.Error())
	}
	fixed := make(map[string]json.RawMessage, len(m))
	for k, v := range m {
		k = strings.ReplaceAll(strings.TrimPrefix(k, "--"), "-", "_")
		if k == op.InputDryRun {
			return nil, errors.New(`"dry_run" in a line: run the whole file with lore batch apply --dry-run instead`)
		}
		if k == inputNoLayer && !rule.noLayer && string(bytes.TrimSpace(v)) != "false" {
			// devco:D-1052: the lines are written in one stage per store,
			// so one line cannot go to another place than the rest
			return nil, errors.New(`"no_layer" in a line: a batch writes every line to one place; send the whole file to the shared notes with lore batch apply --file ` +
				shellQuote(rule.file) + " --no-layer")
		}
		fixed[k] = v
	}
	b, err := json.Marshal(fixed)
	if err != nil {
		return nil, errs.Wrap(errs.Internal, "batch apply: encode a line", err)
	}
	return b, nil
}

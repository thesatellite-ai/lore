package doctor

// fixproject.go — the one implementation behind `lore fix` and
// `lore doctor --fix` (decisions D-ak, D-al): every repair lore can make for this
// project, in order, each step printed (what, where, result), then the
// report again so the status printed last is the state now.
//
//	FixProject(dry) ─▶ FixStepsEnv.FixSteps(dry): migrate run (v0.1.17
//	            │   rows), render (stale LORE.md, tool files), agent hooks
//	            │   (what lore setup --agent-hooks writes), old store clones
//	            │   the doctor proved safe to remove
//	            ─▶ step "doctor fixes": the checks' own repairs (git info/
//	            │   exclude in client repos, store clone identity, merge
//	            │   driver, config style, actor roster, …), then the re-check
//	            ─▶ (re-check finds a stale rendered copy: a repair changed
//	            │   rows after render) FixRenderAgainEnv renders once more,
//	            │   step "render" after "doctor fixes", and checks again
//	            ─▶ Report (finalized) with Steps; Status is after the fixes
//
// doctor.run --fix calls the same function, so the two can never drift:
// its text says it ran lore fix's steps. A dry run changes nothing:
// each step says what it would do, and the doctor step lists the findings
// a fix would repair.

import (
	"context"
	"fmt"
	"slices"
	"strings"
)

// FixStep is one step of a fix run: what ran, where, and its result.
type FixStep struct {
	// Step names the step (migrate, folder scopes, render, agent hooks,
	// old clones, doctor fixes).
	Step string `json:"step"`
	// Where is the folder or file the step works on.
	Where string `json:"where,omitempty"`
	// Result is the one-line outcome ("current" when nothing was needed).
	Result string `json:"result"`
	// Detail are further lines of the outcome (rows rewritten, files).
	Detail []string `json:"detail,omitempty"`
	// Changed is true when the step changed something (or would, under
	// a dry run).
	Changed bool `json:"changed"`
	// Failed is true when the step could not run; Result names why and the
	// later steps still run.
	Failed bool `json:"failed,omitempty"`
	// Rows are every row the step wrote ("table/id"), where Detail names
	// only a count and a few ids per table (owner item C2: the migrate
	// step printed 5,000 lines).
	Rows []string `json:"rows,omitempty"`
	// Next is what the person does after the run ("" when nothing): the
	// migrate step's files waiting for their commit. lore fix prints it
	// once, as its last line before the status, and it does not lower
	// the status (the files on disk are already migrated).
	Next string `json:"next,omitempty"`
}

// NextLines are the steps' Next lines, in step order.
func NextLines(steps []FixStep) []string {
	var out []string
	for _, s := range steps {
		if s.Next != "" {
			out = append(out, s.Next)
		}
	}
	return out
}

// Step names.
const (
	StepMigrate    = "migrate"
	StepRender     = "render"
	StepAgentHooks = "agent hooks"
	StepOldClones  = "old clones"
	// StepOutsideClones removes, with --yes, store clones no org, setup
	// or repo of the machine uses (left by an earlier lore that followed
	// a store list it should not have; devco R-7).
	StepOutsideClones = "outside clones"
	// StepOldFiles removes lore 0.1.17's database and backups from the
	// repo once every row they hold is accounted for (B4-7).
	StepOldFiles = "0.1.17 files"
	// StepScopes relabels folder scopes whose folder git saw renamed
	// (B3-5), before render so the rules land in the new folder's file.
	StepScopes = "folder scopes"
	// StepCloneIdentities gives every store clone of the machine the git
	// user set in lore's config when the clone's own is lore's to replace
	// (none, the one lore recorded, or a made-up user@host; devco:D-1170).
	StepCloneIdentities = "store clone identities"
	StepDoctorFix       = "doctor fixes"
	// StepGitWiring is lore fix's step naming the tracked git wiring files
	// (.gitignore, .gitattributes) the run wrote (devco N-5).
	StepGitWiring = "git wiring"
)

// ResultCurrent is a step's result when nothing was needed.
const ResultCurrent = "current"

// migrateKey marks a ctx whose fix run was asked to migrate (lore fix
// --migrate, D15).
type migrateKey struct{}

// WithMigrate marks ctx: the fix steps may migrate a project on an older
// format (they run `lore migrate run`); without it they never do.
func WithMigrate(ctx context.Context) context.Context {
	return context.WithValue(ctx, migrateKey{}, true)
}

// MigrateAsked reports whether ctx carries WithMigrate.
func MigrateAsked(ctx context.Context) bool {
	v, _ := ctx.Value(migrateKey{}).(bool)
	return v
}

// FixStepsEnv is the optional upgrade of Env that runs the fix steps
// outside the doctor checks (*wire.App implements it).
type FixStepsEnv interface {
	FixSteps(ctx context.Context, dry bool) []FixStep
}

// Line is the step's printed line.
func (s FixStep) Line() string {
	where := ""
	if s.Where != "" {
		where = " (" + s.Where + ")"
	}
	mark := "ok"
	switch {
	case s.Failed:
		mark = "FAILED"
	case !s.Changed:
		mark = "--"
	}
	return fmt.Sprintf("%-6s %s%s: %s", mark, s.Step, where, s.Result)
}

// StepsText is the steps, one line each, their details indented.
func StepsText(steps []FixStep) string {
	var b strings.Builder
	for _, s := range steps {
		b.WriteString("  " + s.Line() + "\n")
		for _, d := range s.Detail {
			b.WriteString("         " + d + "\n")
		}
	}
	return b.String()
}

// FixProject runs every repair for this project (or, dry, lists them) and
// returns the report after them, finalized, with Steps.
func FixProject(ctx context.Context, env Env, dry bool) (Report, error) {
	r, err := fixProject(ctx, env, dry)
	if err != nil {
		return Report{}, err
	}
	if !dry {
		// The active setup's checks too, as plain lore doctor runs them
		// (git email, store access, …), so lore fix and lore doctor give
		// one verdict for one repo (W-8: fix said HEALTHY where doctor
		// said DEGRADED). They are read-only; a dry run reaches no remote,
		// so it leaves them out.
		if err := addSetups(ctx, env, RunIn{}, &r); err != nil {
			return Report{}, err
		}
	}
	r.finalize()
	r.OK = r.Status == StatusHealthy
	r.Exit = exitOf(r.Status)
	return r, nil
}

// fixProject is FixProject before finalize (doctor.run adds its setups).
func fixProject(ctx context.Context, env Env, dry bool) (Report, error) {
	var steps []FixStep
	var tracked trackedSnapshot
	if !dry {
		// devco:D-744: measured around every step and repair, so each
		// tracked file the run changed is named for its commit
		tracked = snapshotTracked(ctx, env)
	}
	if ue, ok := env.(FixStepsEnv); ok {
		steps = ue.FixSteps(ctx, dry)
	}
	if dry {
		r, err := runRepo(ctx, env, false)
		if err != nil {
			return Report{}, err
		}
		fixable := fixableLines(r)
		st := FixStep{Step: StepDoctorFix, Result: ResultCurrent}
		if len(fixable) > 0 {
			st.Result, st.Detail, st.Changed = fmt.Sprintf("would try to fix %d finding(s)", len(fixable)), fixable, true
		}
		r.Steps = append(steps, st)
		return r, nil
	}
	if migrateStepFailed(steps) {
		// B1-12: the rows are half in the lore 0.1.17 format; a repair
		// would rewrite rows the next migrate run still has to finish (and
		// count them as its own changes). Check only; the next lore fix
		// migrates first, then repairs.
		r, err := runRepo(ctx, env, false)
		if err != nil {
			return Report{}, err
		}
		r.Steps = tracked.withTracked(ctx, append(steps, FixStep{Step: StepDoctorFix, Result: ResultSkippedMigrateFailed}))
		return r, nil
	}
	// owner item 43: render ran before the doctor fixes, and a repair that
	// changes rows (an actor merge, a --supersedes repair, a hand edit
	// picked up, a live hook) leaves LORE.md stale; when the re-check finds
	// a stale rendered copy, render runs again and the re-check after it
	// is the status printed
	var again *FixStep
	afterFix := func(after Report) bool {
		re, ok := env.(FixRenderAgainEnv)
		if !ok || !renderStale(after) || renderStepFailed(steps) {
			return false
		}
		st := re.FixRenderAgain(ctx)
		again = &st
		return st.Changed && !st.Failed
	}
	r, err := repairRepo(ctx, env, afterFix)
	if err != nil {
		return Report{}, err
	}
	st := FixStep{Step: StepDoctorFix, Result: ResultCurrent}
	if len(r.Fixed) > 0 {
		st.Result, st.Detail, st.Changed = fmt.Sprintf("fixed %d", len(r.Fixed)), slices.Clone(r.Fixed), true
	}
	// owner item 38: a repair that tried and could not (a merge a store
	// refused) says why in the step, not only in the notes a fix's text
	// leaves out; the warning it left stays below
	for _, n := range r.fixNotes {
		st.Detail = append(st.Detail, NotFixedPrefix+n)
	}
	r.Steps = append(steps, st)
	if again != nil {
		r.Steps = append(r.Steps, *again)
	}
	r.Steps = tracked.withTracked(ctx, r.Steps)
	return r, nil
}

// FixRenderAgainEnv is the optional upgrade of Env that renders again
// after the doctor fixes changed rows (*wire.App implements it): the
// returned step is the render step's, Changed when it rendered.
type FixRenderAgainEnv interface {
	FixRenderAgain(ctx context.Context) FixStep
}

// checkRenderedCopy is the rendered-copy check's name (wire
// DoctorCheckRenderedCopy).
const checkRenderedCopy = "rendered_copy"

// renderStale reports whether r warns of a rendered copy lore render
// refreshes (not a rendered_copy check that could not run).
func renderStale(r Report) bool {
	for _, l := range r.Warnings {
		if m, ok := r.meta[l]; ok && string(m.check) == checkRenderedCopy && m.fix != "" {
			return true
		}
	}
	return false
}

// ResultSkippedMigrateFailed is the doctor fixes step's result when the
// migrate step failed: no repair runs on a half-migrated repo.
const ResultSkippedMigrateFailed = "skipped: the migrate step failed, so some rows are still in the lore 0.1.17 format; run lore fix again once migrate succeeds"

// migrateStepFailed reports whether the migrate step ran and failed.
func migrateStepFailed(steps []FixStep) bool {
	for _, s := range steps {
		if s.Step == StepMigrate {
			return s.Failed
		}
	}
	return false
}

// renderStepFailed reports whether the first render step failed or was
// skipped (rendering again would fail or skip the same way).
func renderStepFailed(steps []FixStep) bool {
	for _, s := range steps {
		if s.Step == StepRender {
			return s.Failed || strings.HasPrefix(s.Result, "skipped")
		}
	}
	return false
}

// NotFixedPrefix starts a doctor fixes step detail naming a repair that
// tried and could not fix (lore fix --all runs such a repo once more,
// alone).
const NotFixedPrefix = "not fixed: "

// RepairFailed reports whether steps hold a doctor fixes step with a
// repair that tried and could not fix.
func RepairFailed(steps []FixStep) bool {
	for _, st := range steps {
		if st.Step == StepDoctorFix && slices.ContainsFunc(st.Detail, func(d string) bool { return strings.HasPrefix(d, NotFixedPrefix) }) {
			return true
		}
	}
	return false
}

// fixOnlyNotes are the notes of the fixing run that say why a repair
// could not fix: a note the re-check does not give, of a check that still
// warns (or errs) after the fix, which is not a fixed line itself.
func fixOnlyNotes(fixing []string, after Report) []string {
	still := map[string]bool{}
	for _, l := range append(slices.Clone(after.Warnings), after.Errors...) {
		if c, _, ok := strings.Cut(l, ":"); ok {
			still[c] = true
		}
	}
	var out []string
	for _, n := range fixing {
		c, _, ok := strings.Cut(n, ":")
		if !ok || !still[c] || hasNote(after.Notes, n) || slices.Contains(after.Fixed, n) || slices.Contains(out, n) {
			continue
		}
		out = append(out, n)
	}
	return out
}

// hasNote reports whether notes hold n, numbers aside: a note that counts
// time or rows ("live: last fetch 38s ago") reads differently in the
// re-check a second later and is the same note, never a repair that
// could not fix (owner item 44: such a note sent a repo to --all's second
// run, alone, for nothing).
func hasNote(notes []string, n string) bool {
	key := noteKey(n)
	return slices.ContainsFunc(notes, func(o string) bool { return noteKey(o) == key })
}

// noteKey is a note with every run of digits replaced by "#".
func noteKey(n string) string {
	var b strings.Builder
	digit := false
	for _, c := range n {
		if c >= '0' && c <= '9' {
			if !digit {
				b.WriteByte('#')
			}
			digit = true
			continue
		}
		digit = false
		b.WriteRune(c)
	}
	return b.String()
}

// repairRepo is the checks' fixing run and the re-check after it: the
// report shows the state now, and what the fixes changed. afterFix (nil:
// none) sees the re-check; when it changed something (render again), the
// check runs once more and that is the state now.
//
// D-739: a fixing run that repaired nothing and found nothing a repair
// names (fixRunChangedNothing) is itself the state now, so lore fix runs
// the doctor pass once instead of twice on a project with nothing to fix
// (a 2,400-task project paid for two full passes).
func repairRepo(ctx context.Context, env Env, afterFix func(Report) bool) (Report, error) {
	r, err := runRepo(ctx, env, true)
	if err != nil {
		return Report{}, err
	}
	after := r
	if !fixRunChangedNothing(r) {
		if after, err = runRepo(ctx, env, false); err != nil {
			return Report{}, err
		}
	}
	if afterFix != nil && afterFix(after) {
		if after, err = runRepo(ctx, env, false); err != nil {
			return Report{}, err
		}
	}
	after.Fixed = fixedBetween(r, after)
	after.fixNotes = fixOnlyNotes(r.Notes, after)
	after.Notes = withFixNotes(after.Notes, r.Notes)
	return after, nil
}

// fixRunChangedNothing reports whether a fixing run can be the state
// after it: no check or base repair marked a finding fixed, no warning or
// error names a fix a repair could have applied silently, and no note
// sits beside a warning or error of its own check (it may say why a repair
// could not fix, which only the re-check tells apart: fixOnlyNotes). A
// check that repairs reports Fixed (or its after-state, as the live
// refspec and leak guard do), so such a run left nothing a re-check would
// read differently.
func fixRunChangedNothing(r Report) bool {
	if len(r.fixedNow) > 0 || len(fixableLines(r)) > 0 {
		return false
	}
	return len(fixOnlyNotes(r.Notes, Report{Warnings: r.Warnings, Errors: r.Errors})) == 0
}

// fixableLines are the warnings and errors whose source named a fix.
func fixableLines(r Report) []string {
	var out []string
	for _, l := range append(append([]string(nil), r.Errors...), r.Warnings...) {
		if m, ok := r.meta[l]; ok && m.fix != "" {
			out = append(out, l)
		}
	}
	return out
}

// Changed reports whether any step changed something.
func Changed(steps []FixStep) bool {
	for _, s := range steps {
		if s.Changed {
			return true
		}
	}
	return false
}

// FailedSteps names the steps that could not run.
func FailedSteps(steps []FixStep) []string {
	var out []string
	for _, s := range steps {
		if s.Failed {
			out = append(out, s.Step)
		}
	}
	return out
}

// SetupLines are the active setup's results as one line each for lore
// fix: problems (warnings, failures, checks that could not run) with
// their fix, and notes (info-level) apart, so fix shows what doctor shows.
func SetupLines(r Report) (problems, notes []string) {
	for _, s := range r.Setups {
		for _, c := range s.Checks {
			if !problem(c) {
				continue
			}
			l := "setup " + s.Name + ": " + string(c.Check) + "  " + c.Detail
			if l2 := targetLabel(c.Target); l2 != "" && !strings.HasPrefix(c.Detail, l2) {
				l = "setup " + s.Name + ": " + string(c.Check) + "  " + l2 + ": " + c.Detail
			}
			if f := fixLine(c.Fix); f != "" {
				l += "; fix: " + f
			}
			if c.Note() {
				notes = append(notes, l)
				continue
			}
			problems = append(problems, l)
		}
	}
	return problems, notes
}

package app

// doctorrender.go — the context rows of `lore doctor` on cmd/lore
// (CONTEXT_BUDGET 6.11, CQ7, CQ8, 6.7, 8.6, 8.9), as the old binary printed
// them through renderhost.ContextDoctor: .lore/LORE.md against its budget,
// the launch set per @import target, Claude Code's measured startup size
// levels, double loads, more than 20 folder files and the target
// suggestion. wire cannot import renderhost, so an Around hook on
// doctor.run appends them to the human text; --json is unchanged.

import (
	"context"
	"strings"

	"github.com/thesatellite-ai/lore/adapters/orgcfg"
	"github.com/thesatellite-ai/lore/engine"
	"github.com/thesatellite-ai/lore/op"
	opsdoctor "github.com/thesatellite-ai/lore/ops/doctor"
	hosthooks "github.com/thesatellite-ai/lore/wire/host"
)

// hookDoctorRender names the hook in errors and tests.
const hookDoctorRender = "doctor-render"

// The headings of doctor's context blocks: warnings (something to fix)
// and information (sizes and launch sets, nothing to fix).
const (
	contextWarnHead = "Context warnings:"
	contextInfoHead = "Context (information, nothing to fix):"
)

// doctorRenderHook runs after a successful `lore doctor` and appends the
// context warnings and notes for the checkout at wd.
//
// The rows are about the lore project the command runs in, read at its
// root (wd may be a subfolder of it); outside a project (a plain folder, a
// bare repository, a repo lore was never set up in) there is no LORE.md to
// measure, so there are no rows: "not rendered yet (lore render)" there
// sent the person to a command that cannot work in that folder.
func doctorRenderHook(rend *lateRender, wd, home string) hosthooks.Hook {
	return hosthooks.Hook{Name: hookDoctorRender, Around: func(ctx context.Context, run *hosthooks.Run, next hosthooks.Next) (op.Result, error) {
		if run.Entry.Spec().Name == opsdoctor.OpRun && !hosthooks.DoctorFixes(run) {
			// Bug hunt H-395 (devco:D-1133): a plain doctor's checks share
			// one read snapshot (ops/doctor runRepo keeps the one ctx
			// carries), and the context rows below list the project's rows
			// too. Made here, the snapshot is the same for both: started
			// inside the op, the rows were read and decoded once more after
			// it (~10k rows of a 19-folder store). A fixing run writes, so
			// its context rows read afresh, as before.
			ctx = engine.EnsureReadSnapshot(ctx)
		}
		res, err := next(ctx)
		if err != nil || run.Entry.Spec().Name != opsdoctor.OpRun || rend.h == nil {
			return res, err
		}
		root, ok := orgcfg.ProjectRoot(ctx, wd, home)
		if !ok {
			return res, nil
		}
		// devco:D-1091: the context rows are a read, with --fix too (the
		// repair ran inside next). The op marks its own context a read
		// (ops/doctor Run), not this hook's: unmarked, the LORE.md budget's
		// project lookup in a repo linked to a store folder committed that
		// folder's project row (and an actor row) on a plain lore doctor.
		warnings, notes := rend.h.ContextDoctor(engine.WithAccess(ctx, op.AccessRead), root)
		if len(warnings)+len(notes) == 0 {
			return res, nil
		}
		return res.WithTextEdit(func(s string) string { return withContextBlocks(s, warnings, notes) }), nil
	}}
}

// withContextBlocks appends doctor's context rows to its text s. Warnings
// and information get their own headed blocks: one "Context:" list right
// after doctor's Warnings: list read as more warnings, so a LORE.md at 8%
// of its budget looked like something to fix (bug hunt G-9).
func withContextBlocks(s string, warnings, notes []string) string {
	var b strings.Builder
	b.WriteString(s)
	if s != "" && !strings.HasSuffix(s, "\n") {
		b.WriteString("\n")
	}
	if len(warnings) > 0 {
		b.WriteString("\n" + contextWarnHead + "\n")
		for _, w := range warnings {
			b.WriteString("  WARN " + w + "\n")
		}
	}
	if len(notes) > 0 {
		b.WriteString("\n" + contextInfoHead + "\n")
		for _, n := range notes {
			b.WriteString("  - " + n + "\n")
		}
	}
	return b.String()
}

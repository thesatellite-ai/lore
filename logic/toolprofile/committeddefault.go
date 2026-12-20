package toolprofile

// committeddefault.go — devco:D-1169 (bug hunt H-430, the reopen of
// devco:D-1164 / issue #72): with no context.targets row, the committed
// render's targets come from committed inputs only, and a render writes no
// tracked tool file the repo did not ask for.
//
// After D-1164 hid git-ignored tool files and D-1167 the user's own
// profiles, a Shared choice with no row still fell back to codex when the
// repo had no tool file: render created AGENTS.md and sized the committed
// .lore/LORE.md for codex, and lore fix (which renders only a stale copy)
// said "current" on the same state. In a repo whose only tool file is a
// CLAUDE.md git ignores on one machine, each render created or changed
// files the repo never asked for.
//
// The rule now (Shared, no row):
//
//	tracked tool files carry lore's pointer ─▶ those tools (ReasonWired)
//	tool files the repo has (tracked, or about to be) ─▶ those tools
//	    (ReasonDetected; the setup's other tools are named, Skipped)
//	no tool file ─▶ generic (ReasonDefault): .lore/LORE.md only, its
//	    fixed budget, no tool file written or created; the setup's tools
//	    are named (Skipped), never chosen (devco:D-1171: a setup is one
//	    machine's, so two differently set-up machines flipped the file)
//	an ignored tool file (Local) ─▶ its pointer is written on this machine
//	    only (the file is in no clone), never choosing or sizing the
//	    committed render

import "slices"

// ReasonDefault: a Shared choice with no context.targets row, no tool file
// in the repo and no setup tool: the generic profile, the same in every
// clone, writing no tool file (devco:D-1169).
const ReasonDefault Reason = "default"

// committedChoice is the Shared choice of a repo with no context.targets
// row (see the file comment): base is Resolve over the built-in profiles
// and a probe that does not see ignored files; setup is the setup's tools
// without the ignored ones, which only ever go to Skipped.
func (r *Registry) committedChoice(base Selection, setup []string) Selection {
	sel := base
	if base.Reason == ReasonFallback {
		// devco:D-1171: the setup's tools are this machine's, so they never
		// choose here either: two machines with other setups would render
		// the committed file differently. Each is named with the command
		// that lists it in the committed row.
		gen, _ := r.Lookup(NameGeneric) // a built-in: always present
		sel = Selection{Profiles: []Profile{gen}, Reason: ReasonDefault}
	}
	// the repo's own tool files decide; a setup tool beside them is named,
	// never chosen: the setup is this machine's (D-711)
	named := func(p Profile) bool {
		return slices.ContainsFunc(slices.Concat(sel.Profiles, sel.Unwired), func(q Profile) bool { return q.Name == p.Name }) ||
			slices.ContainsFunc(sel.ViaImport, func(v ViaImport) bool { return v.Profile.Name == p.Name })
	}
	for _, p := range r.profiles {
		if slices.Contains(setup, p.Name) && p.HasPointerFile() && !named(p) {
			sel.Skipped = append(sel.Skipped, p)
		}
	}
	return sel
}

// DefaultReason says why a Shared choice with no row rendered for generic
// (ReasonDefault).
const DefaultReason = "no context.targets setting and no tool file in the repo, so every clone renders " +
	CanonicalOutput + " only, with the generic budget; list your tools with: lore render --add-target <profile>"

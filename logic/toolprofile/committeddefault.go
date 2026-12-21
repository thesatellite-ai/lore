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
//	tool files found but none wired, in a repo that already commits lore
//	    files (Rendered) ─▶ generic (ReasonDefault); each found tool is
//	    named (Found), never wired: the tool files are the person's
//	    (devco:D-1179)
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
func (r *Registry) committedChoice(base Selection, setup []string, rendered func() bool) Selection {
	sel := base
	if base.Reason == ReasonDetected && rendered != nil && rendered() {
		// devco:D-1179 (bug hunt H-440, issues #79 #81): a repo lore was set
		// up in already chose its targets then; a hand-written AGENTS.md or
		// .cursorrules found now (the only wired file being a CLAUDE.md git
		// ignores) is not a reason to wire a tracked file, create
		// .cursor/rules or drop the claude_code path rule files. Each found
		// tool is named with the command that lists it in the committed row.
		gen, _ := r.Lookup(NameGeneric) // a built-in: always present
		sel = Selection{Profiles: []Profile{gen}, Reason: ReasonDefault, Found: slices.Concat(base.Profiles, viaProfiles(base.ViaImport))}
		sel.Found = r.inOrder(sel.Found)
	}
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
		return slices.ContainsFunc(slices.Concat(sel.Profiles, sel.Unwired, sel.Found), func(q Profile) bool { return q.Name == p.Name }) ||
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

// viaProfiles is the profiles of vs.
func viaProfiles(vs []ViaImport) []Profile {
	out := make([]Profile, 0, len(vs))
	for _, v := range vs {
		out = append(out, v.Profile)
	}
	return out
}

// FoundNote is the line for a tool whose files a repo that already commits
// lore files has, while no context.targets row lists it and no committed
// tool file carries lore's pointer (devco:D-1179): render wires nothing
// for it, and addCmd lists it in the committed row for every clone.
func (p Profile) FoundNote(addCmd string) string {
	return "found " + p.Name + " files in this repo, but no context.targets setting lists " + p.Name + " and no committed tool file carries lore's pointer, so render leaves them as they are and writes no " + p.PointerFile + " pointer; wire it in every clone with: " + addCmd + " " + p.Name
}

// FoundReason says why a Shared choice with no row rendered for generic in
// a set-up repo whose tool files no committed pointer wires (Found,
// devco:D-1179).
const FoundReason = "no context.targets setting and no committed tool file carries lore's pointer, so every clone renders " +
	CanonicalOutput + " only, with the generic budget; list your tools with: lore render --add-target <profile>"

// DefaultWhy is why sel (ReasonDefault) rendered for generic: FoundReason
// when tool files were found (devco:D-1179), else DefaultReason.
func (sel Selection) DefaultWhy() string {
	if len(sel.Found) > 0 {
		return FoundReason
	}
	return DefaultReason
}

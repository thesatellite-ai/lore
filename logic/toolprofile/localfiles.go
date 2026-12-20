package toolprofile

// localfiles.go — devco:D-1164 (bug hunt H-425): a tool file git ignores
// exists on one machine only, so it never chooses the committed render's
// targets.
//
// With no context.targets row, the targets (and so the budget stamped in
// the committed .lore/LORE.md, and which tracked tool files get lore's
// pointer) come from the tool files found in the working tree. A git-ignored
// CLAUDE.md or AGENTS.md present in one clone only made that clone pick a
// different target than every other clone of the same commit, and the two
// rewrote the committed files back and forth on every render. The choice
// now sees only files a clone can share: the ignored ones are named in
// Selection.Local, so the caller can say how to list their tool in the
// committed context.targets row instead.

import "slices"

// localProbe is a Probe that does not see the files local reports (git
// ignores them, or since devco:D-1174 does not track them): their State is FileMissing, a Detect glob never matches
// them and their text is never read for imports.
type localProbe struct {
	base  Probe
	local func(rel string) bool
}

// State implements Probe; local is asked only for a file that exists, so
// a missing file costs no question.
func (p localProbe) State(rel string) FileState {
	st := p.base.State(rel)
	if st != FileMissing && p.local(rel) {
		return FileMissing
	}
	return st
}

// Matches implements Finder: base's matches without the local files.
func (p localProbe) Matches(pattern string) []string {
	f, ok := p.base.(Finder)
	if !ok {
		return nil
	}
	return slices.DeleteFunc(f.Matches(pattern), p.local)
}

// Read implements Reader: a local file reads as missing.
func (p localProbe) Read(rel string) (string, bool) {
	rd, ok := p.base.(Reader)
	if !ok || p.local(rel) {
		return "", false
	}
	return rd.Read(rel)
}

// localTools are r's tools whose pointer file exists under probe but
// local reports it (git ignores it): present on this machine only.
func (r *Registry) localTools(probe Probe, local func(rel string) bool) []Profile {
	var out []Profile
	for _, p := range r.profiles {
		if p.HasPointerFile() && probe.State(p.PointerFile) != FileMissing && local(p.PointerFile) {
			out = append(out, p)
		}
	}
	return out
}

// LocalNote is the line for a tool whose pointer file git ignores in a
// repo with no context.targets row (devco:D-1164): the file does not
// choose the committed render's targets, render wires it on this machine
// only (devco:D-1169: it is in no clone, so no tracked file changes), and
// addCmd lists the tool in the committed row so every clone wires it.
func (p Profile) LocalNote(addCmd string) string {
	return p.PointerFile + " is ignored by git, so lore's pointer in it is for this machine only and it does not choose the targets of the committed " + CanonicalOutput +
		" (every clone of the repo must render it the same); wire " + p.Name + " in every clone with: " + addCmd + " " + p.Name
}

// UntrackedNote is the line for a tool file git does not ignore but that
// is not committed either (devco:D-1174): it exists in this clone only, so
// it does not choose the committed render's targets and lore leaves it as
// it is (no pointer written: committed later, it would wire the tool in
// every clone unasked); addCmd lists the tool, or the file is committed.
func (p Profile) UntrackedNote(addCmd string) string {
	return p.PointerFile + " is not committed (git does not track it), so it does not choose the targets of the committed " + CanonicalOutput +
		" (every clone of the repo must render it the same) and lore leaves it as it is; wire " + p.Name + " in every clone with: " + addCmd + " " + p.Name + ", or commit " + p.PointerFile + " and run lore render"
}

// CloneOnlyNote is the line for a tool of Selection.Local: LocalNote when
// git ignores its pointer file, else UntrackedNote.
func (p Profile) CloneOnlyNote(addCmd string, ignored bool) string {
	if ignored {
		return p.LocalNote(addCmd)
	}
	return p.UntrackedNote(addCmd)
}

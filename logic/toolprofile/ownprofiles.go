package toolprofile

// ownprofiles.go — devco:D-1167 (bug hunt H-428): a tool profile from the
// user's own config.yaml (context.profiles) never chooses or sizes the
// committed render.
//
// The profiles under context.profiles live in ~/.lore/config.yaml, on one
// machine. With no context.targets row, the targets of the committed
// .lore/LORE.md came from every profile of the registry, so a clone whose
// machine defined a profile for a tracked MYTOOL.md rendered the committed
// file for that tool (and its budget) while a clone without the profile
// rendered the same commit for other tools: the two rewrote the committed
// file on every render, as the git-ignored tool files of devco:D-1164 did.
// A Shared choice (RepoTargetsIn.Shared) now sees the built-in profiles
// only; the user's own tools the repo shows are named in Selection.Own, so
// the caller can say how to list them in the committed row instead.

import "slices"

// Own reports whether p is a profile of the user's own config.yaml
// (context.profiles) rather than a built-in: it exists on this machine
// only, so its settings never size a file every clone shares.
func (p Profile) Own() bool { return p.own }

// builtinsOnly is r without the user's own profiles: the profiles every
// clone of a repo has, whatever machine it is on. A profile the repo's
// committed context.profiles setting defines is left out too
// (devco:D-1168): that setting defines how a listed profile wires its
// files; which profiles a repo uses is its context.targets row alone.
func (r *Registry) builtinsOnly() *Registry {
	return &Registry{profiles: slices.DeleteFunc(slices.Clone(r.profiles), Profile.Own)}
}

// MachineOnly reports whether p exists on this machine only: a profile of
// the user's config.yaml that the repo's settings do not define.
func (p Profile) MachineOnly() bool { return p.own && !p.shared }

// ownTools are r's own profiles the repo shows under probe: their pointer
// file exists, or setup lists them. They did not take part in a Shared
// choice.
func (r *Registry) ownTools(probe Probe, setup []string) []Profile {
	var out []Profile
	for _, p := range r.profiles {
		if !p.own {
			continue
		}
		if slices.Contains(setup, p.Name) || (p.HasPointerFile() && probe.State(p.PointerFile) != FileMissing) {
			out = append(out, p)
		}
	}
	return out
}

// OwnNote is the line for a tool of the user's own config.yaml profiles in
// a repo with no context.targets row (devco:D-1167): it does not choose the
// committed render's targets, and addCmd lists it in the committed row so
// every clone wires it (and saves its definition with the repo,
// devco:D-1168, so no clone's machine needs the profile).
func (p Profile) OwnNote(addCmd string) string {
	what := p.Name
	if p.HasPointerFile() {
		what += " (" + p.PointerFile + ")"
	}
	whose := "a tool profile of your own config.yaml"
	if p.repoOnly {
		whose = "a tool profile the repo's context.profiles setting defines, but context.targets does not list it"
	}
	return what + " is " + whose + ", so it does not choose the targets of the committed " + CanonicalOutput +
		" (every clone of the repo must render it the same); wire it in every clone with: " + addCmd + " " + p.Name
}

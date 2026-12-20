package toolprofile

// shared.go — devco:D-1168 (bug hunt H-429): a tool profile the committed
// context.targets row names is defined by committed settings, so every
// clone wires the same tracked files.
//
// A profile of the user's own config.yaml (context.profiles) exists on one
// machine. Listed in the committed row (`lore render --add-target mytool`),
// its pointer_file, import and path_rules still came from each machine's
// config.yaml, so two clones that defined it differently wired different
// tracked files from one commit (MYTOOL.md on one, TOOLS/AGENT.md on the
// other). The repo's context.profiles setting (a policy row, committed with
// the repo or its store) now holds the definition: one item per profile,
// written by `lore render --add-target`. Its tracked-file fields beat a
// machine's own definition of the same name; the machine-only fields
// (private_file, skill_dir, limit) still come from config.yaml.
//
//	item:  <name>;pointer_file=<file>;import=<at|read|mdc|none>[;path_rules.dir=<dir>;path_rules.style=<paths|mdc_globs>]

import (
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
)

// Shared item syntax: fields split by sharedSep, each field but the name
// is key sharedKV value. Neither is a comma, the separator of a policy list
// typed on the command line.
const (
	sharedSep = ";"
	sharedKV  = "="
)

// Shared item keys: the config.yaml keys of the fields every clone must
// agree on (they decide which tracked files render writes).
const (
	sharedPointerFile = "pointer_file"
	sharedImport      = "import"
	sharedRulesDir    = "path_rules.dir"
	sharedRulesStyle  = "path_rules.style"
)

// Shared reports whether p's tracked-file fields come from the repo's
// committed context.profiles setting (WithShared): the same in every clone.
func (p Profile) Shared() bool { return p.shared }

// LocalDiffers reports whether this machine's config.yaml defines p with
// other tracked-file fields than the committed definition, which won
// (WithShared); the caller says so in one line (SharedNote).
func (p Profile) LocalDiffers() bool { return p.localDiffers }

// SharedItem is p's committed definition as one context.profiles item.
func SharedItem(p Profile) string {
	parts := []string{p.Name, sharedPointerFile + sharedKV + p.PointerFile, sharedImport + sharedKV + string(p.Import)}
	if p.HasPathRules() {
		parts = append(parts, sharedRulesDir+sharedKV+p.PathRules.Dir, sharedRulesStyle+sharedKV+string(p.PathRules.Style))
	}
	return strings.Join(parts, sharedSep)
}

// ParseSharedItem reads one context.profiles item and checks it as a
// profile definition (New's rules: a free name, a known import, a pointer
// file inside the repo and outside .lore/).
func ParseSharedItem(item string) (Profile, error) {
	fields := strings.Split(item, sharedSep)
	p := Profile{Name: strings.TrimSpace(fields[0])}
	for _, f := range fields[1:] {
		k, v, ok := strings.Cut(f, sharedKV)
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		if !ok {
			return Profile{}, fmt.Errorf("context.profiles item %q: %q is not key=value", item, f)
		}
		switch k {
		case sharedPointerFile:
			p.PointerFile = v
		case sharedImport:
			p.Import = Import(v)
		case sharedRulesDir:
			p.PathRules.Dir = v
		case sharedRulesStyle:
			p.PathRules.Style = PathRuleStyle(v)
		default:
			return Profile{}, fmt.Errorf("context.profiles item %q: unknown key %q (keys: %s, %s, %s, %s)", item, k, sharedPointerFile, sharedImport, sharedRulesDir, sharedRulesStyle)
		}
	}
	if p.Import == "" {
		return Profile{}, fmt.Errorf("context.profiles item %q: import is required", item)
	}
	r := &Registry{profiles: Builtins()}
	if err := r.validate(p); err != nil {
		return Profile{}, fmt.Errorf("context.profiles item %q: %w", item, err)
	}
	return p, nil
}

// ParseShared reads every context.profiles item. Two items naming one
// profile differently (two levels of settings) are refused: which tracked
// file the profile writes must not depend on which level is read.
func ParseShared(items []string) ([]Profile, error) {
	var out []Profile
	var problems []error
	for _, it := range items {
		p, err := ParseSharedItem(it)
		if err != nil {
			problems = append(problems, err)
			continue
		}
		i := slices.IndexFunc(out, func(o Profile) bool { return o.Name == p.Name })
		switch {
		case i < 0:
			out = append(out, p)
		case !sameTrackedFields(out[i], p):
			problems = append(problems, fmt.Errorf("context.profiles defines %q twice, differently (%q and %q)", p.Name, SharedItem(out[i]), SharedItem(p)))
		}
	}
	if len(problems) > 0 {
		return nil, errors.Join(problems...)
	}
	return out, nil
}

// sameTrackedFields reports whether a and b write the same tracked files.
func sameTrackedFields(a, b Profile) bool {
	return a.PointerFile == b.PointerFile && a.Import == b.Import && a.PathRules == b.PathRules
}

// WithShared is the profile list to build a Registry from (New) in a repo
// whose committed context.profiles setting defines shared: each shared
// definition replaces the tracked-file fields of the user's profile of the
// same name (pointer_file, import, path_rules; the user's private_file,
// skill_dir, budget and limit stay, they shape this machine only) and is
// added when the user has none. The user's other profiles stay as they are.
func WithShared(user, shared []Profile) []Profile {
	out := slices.Clone(user)
	for _, s := range shared {
		s.shared = true
		i := slices.IndexFunc(out, func(u Profile) bool { return u.Name == s.Name })
		if i < 0 {
			s.own, s.repoOnly = true, true // not a built-in; New marks the rest
			out = append(out, s)
			continue
		}
		u := out[i]
		s.localDiffers = !sameTrackedFields(normalized(u), normalized(s))
		s.PrivateFile, s.SkillDir, s.Budget, s.Limit = u.PrivateFile, u.SkillDir, u.Budget, u.Limit
		if s.Import == ImportNone {
			s.PrivateFile = ""
		}
		out[i] = s
	}
	return out
}

// normalized is p's tracked-file fields as New stores them, so a
// definition written MYTOOL.md and one written ./MYTOOL.md compare equal.
func normalized(p Profile) Profile {
	if p.Import == ImportNone {
		p.PointerFile = ""
	}
	if p.PointerFile != "" {
		p.PointerFile = path.Clean(p.PointerFile)
	}
	return p
}

// SharedNote is the line for a profile the committed context.targets row
// names whose definition on this machine differs from the committed one
// (devco:D-1168): the committed one is used.
func (p Profile) SharedNote() string {
	what := p.Name
	if p.HasPointerFile() {
		what += " → " + p.PointerFile
	}
	return "tool profile " + what + " comes from the repo's context.profiles setting, so every clone wires the same files; its other definition in your own config.yaml is used for nothing the repo tracks"
}

// LocalOnlyNote is the line for a profile the committed context.targets
// row names that only this machine's config.yaml defines (a row written
// before devco:D-1168): its files come from this machine, so another clone
// may wire other ones; addCmd saves the definition in the repo's settings.
func (p Profile) LocalOnlyNote(addCmd string) string {
	return "tool profile " + p.Name + " is defined only in your own config.yaml, so another clone may wire other files for it; save its definition with the repo: " + addCmd + " " + p.Name
}

// DefinitionNotes are the lines for the selected profiles whose definition
// is not simply the committed one (devco:D-1168): one this machine defines
// differently (SharedNote), and one only this machine defines, named by the
// committed row (LocalOnlyNote with addCmd).
func (s Selection) DefinitionNotes(addCmd string) []string {
	var out []string
	for _, p := range s.Profiles {
		switch {
		case p.LocalDiffers():
			out = append(out, p.SharedNote())
		case p.MachineOnly() && s.Reason == ReasonSetting:
			out = append(out, p.LocalOnlyNote(addCmd))
		}
	}
	return out
}

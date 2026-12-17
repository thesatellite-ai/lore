// Package orgcfg gathers org resolution's inputs from the machine and runs
// it (LORE_TEAM_SPEC F10, F18; layer L3): ~/.lore/config.yaml, LORE_ORG,
// the project id in .lore/data/_meta.json, the repo's git remotes, the
// committed .lore/org.yaml and the store links (a LinkSource).
//
// Why here: v0.1.17 did this in the old binary (saas/cmd/cli
// org_context.go gatherOrgSituation), so the standalone binary refused
// every setup with an org (FA-OLDCODE-1). Both binaries now ask this
// package, so "which org, which role" has one answer.
//
//	Gather(ctx, In) ──▶ LoadConfig(home) ── E_CONFIG_INVALID on a bad file
//	               ├──▶ ProjectID(dir), Remotes(ctx, dir), LoadOrgFile(dir)
//	               ├──▶ In.Links.Links(projectID, remotes)  (store links, F11)
//	               ├──▶ orgresolve.Resolve(...)              (pure F10)
//	               └──▶ staging entry chosen on purpose: In.Links.EntryLinks
//
// Every problem but a broken config lands in the Situation, so a caller
// can show it (whoami) or fail closed (RepoIsClient).
package orgcfg

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/thesatellite-ai/lore/adapters/lorehome"
	"github.com/thesatellite-ai/lore/adapters/osrename"
	"github.com/thesatellite-ai/lore/logic/orgconf"
	"github.com/thesatellite-ai/lore/logic/orgresolve"
	"github.com/thesatellite-ai/lore/logic/repourl"
	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/model/fspath"
)

// EnvOrg chooses the org entry for this shell (F10 rule 1).
// ds:def id=team-env-org-z6mz7n3q owner=@khanakia stability=stable desc=LORE_ORG
const EnvOrg = "LORE_ORG"

// Folder and file names read here (v0.1.17 layout).
const (
	// loreDir is the repo's lore folder.
	loreDir = ".lore"
	// dataDir holds the project's row files and _meta.json.
	dataDir = "data"
	// metaFile is the project marker naming the project id.
	metaFile = "_meta.json"
	// gitBin is the git program; remotes are read from git config.
	gitBin = "git"
	// rawRemoteKeyPattern matches every remote's fetch and push URL keys
	// (a remote name may contain dots) and, in the same git run, every
	// url.<base>.insteadOf rule (remotealias.go: an ssh alias spelling
	// mapped back to the host it stands for, D-531).
	rawRemoteKeyPattern = `^(remote\..*\.(url|pushurl)|url\..*\.insteadof)$`
)

// LinkSource answers the store links of a repo (F11). It is
// orgresolve.LinkSource plus the per-entry answer a staging entry chosen
// on purpose needs (links exist per store branch, TEAM-011).
type LinkSource interface {
	orgresolve.LinkSource
	// EntryLinks returns the links of one entry, staging included; ok is
	// false when one of its stores could not be read (fail closed).
	EntryLinks(ctx context.Context, o *orgconf.Org, projectID string, remotes []string) (links []orgresolve.Link, ok bool, err error)
	// DefaultBranch returns a store's default branch by normalised url
	// (orgconf.DefaultStoreBranch when unknown): an entry on another
	// branch is a staging entry (TEAM-022).
	DefaultBranch(ctx context.Context, storeNorm string) string
	// ClientRepoDefaults returns the team's defaults.client_repos of an
	// entry (lore-org.yaml in its org folder, until migrated to a
	// routing.client_repos policy row, CFG8); nil when none.
	ClientRepoDefaults(ctx context.Context, o *orgconf.Org) (map[string]string, error)
}

// RemoteProjects is the optional part of a LinkSource that finds the
// links naming a remote whatever their project id (GitLinks does). Gather
// uses it for a clone with no project id of its own whose remote a store
// links under the project id `lore init` gave the repo before it was
// linked (devco:D-1086): /.lore/ is ignored, so only the first clone holds
// that id.
type RemoteProjects interface {
	// ProjectsAtRemotes returns the project ids the readable links name
	// at any of remotes, sorted, once each.
	ProjectsAtRemotes(ctx context.Context, remotes []string) ([]string, error)
}

// In is what Gather reads.
type In struct {
	// Home is the folder holding config.yaml (~/.lore).
	Home string
	// Dir is the project folder the command runs in.
	Dir string
	// EnvOrg is LORE_ORG ("" = unset); the caller reads the environment.
	EnvOrg string
	// Links reads the store links; nil reads none (no org stores yet).
	Links LinkSource
	// Setup is the active setup's org hint (ONBOARDING_DESIGN 3.3, Q4);
	// zero when no setup is active or it names no org.
	Setup orgresolve.SetupHint
}

// Situation is everything gathered for one command, plus the decision.
type Situation struct {
	Dir        string
	Home       string
	Config     *orgconf.Config
	ConfigPath string
	HasConfig  bool
	ProjectID  string
	// NotGitRepo is true when Dir is in no git work tree (a plain folder,
	// home). Why: the resolution still gives such a folder a role (fail
	// closed: client), and whoami must say where the command actually ran
	// instead of calling a plain folder a "client repo". Zero value (in a
	// repo) keeps hand-built Situations meaning what they did.
	NotGitRepo bool
	// Remotes are the repo's remotes, normalised, sorted, once each.
	Remotes []string
	// RemoteNotes are remotes that could not be normalised (local paths).
	RemoteNotes []string
	// LocalRemotes are the classification-only keys (_local/<path>) of the
	// remotes that are paths on this machine (devco D-706): own:/repos:
	// patterns match them, nothing else uses them (no link, project id or
	// address). See ClassRemotes.
	LocalRemotes []string
	Committed    *orgconf.OrgFile
	// CommittedErr is a .lore/org.yaml that exists but is invalid; it is
	// ignored (never steers resolution) and reported.
	CommittedErr error
	Result       orgresolve.Result
	ResolveErr   error
	// LinkedByRemote is the remote whose store link gave ProjectID when
	// the repo holds no project id of its own (no .lore/data/_meta.json:
	// a client repo linked by `lore org link` without any lore data in
	// it); "" otherwise.
	LinkedByRemote string
	// RemoteProjectIDs are the project ids several store links name at
	// this repo's remote when it holds no project id of its own and no one
	// of them can be picked (devco:D-1086): the repo is then not linked,
	// and whoami says why. nil otherwise.
	RemoteProjectIDs []string
	// OldLinks are the links of a store copy too old to decide by while
	// the store is unreachable (orgresolve.LinkResult.Old): reads attach
	// the folders they name, nothing else uses them (W-15).
	OldLinks []orgresolve.Link
	// UnknownLinks are the links of a store copy too old to decide by
	// (older than link_index.max_age while the store is unreachable) that
	// name this repo by its remote when it holds no project id of its own
	// (devco D-860, hunt H-128). Such a repo is then not linked at all, so
	// its folder is not read (fail closed, as for client guards), and
	// every read that lists what it searched names these folders as "link
	// unknown, not searched" instead of answering as if they were empty.
	UnknownLinks []UnknownLink
}

// UnknownLink is one link a read could not use because the only copy of
// its store is older than link_index.max_age and the store did not answer.
type UnknownLink struct {
	orgresolve.Link
	// Since is the copy's last fetch that reached the store (zero: never
	// fetched on this machine): the machine is offline since then.
	Since time.Time
	// MaxAge is link_index.max_age, past which a copy decides no link.
	MaxAge time.Duration
}

// ConfigPath is ~/.lore/config.yaml under home.
func ConfigPath(home string) string {
	return filepath.Join(home, orgconf.TeamFileBase+orgconf.ExtYAML)
}

// LoadConfig reads the org part of home's config.yaml. An absent file is
// an empty, valid config (exists false); a bad one is E_CONFIG_INVALID
// naming every problem.
func LoadConfig(home string) (cfg *orgconf.Config, exists bool, err error) {
	// osrename.ReadFile: on Windows a read races another lore's rename of a
	// new config.yaml over the old one; that refusal lasts a moment.
	b, err := osrename.ReadFile(filepath.Clean(ConfigPath(home)))
	if errors.Is(err, fs.ErrNotExist) {
		// Windows says "not found" where Unix says ENOTDIR when ~/.lore is
		// a file: that is a broken home, not one without a config.
		if fi, serr := os.Stat(home); serr == nil && !fi.IsDir() {
			return nil, false, errs.FileIO("read", ConfigPath(home), syscall.ENOTDIR)
		}
		return &orgconf.Config{}, false, nil
	}
	if err != nil {
		return nil, false, errs.FileIO("read", ConfigPath(home), err)
	}
	c, perr := orgconf.Parse(b)
	if perr != nil {
		return nil, true, errs.Wrap(errs.ConfigInvalid, lorehome.Shown()+"/config.yaml is not valid: "+perr.Error(), perr).
			WithHint("run `lore config check` for every problem with its location")
	}
	return c, true, nil
}

// LoadOrgFile reads dir's committed .lore/org.yaml; nil when absent.
func LoadOrgFile(dir string) (*orgconf.OrgFile, error) {
	b, err := os.ReadFile(filepath.Clean(filepath.Join(dir, loreDir, orgconf.OrgFileBase+orgconf.ExtYAML)))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("orgcfg: read .lore/org.yaml: %w", err)
	}
	return orgconf.ParseOrgFile(b)
}

// ProjectID is the project id in dir's .lore/data/_meta.json; "" when the
// file is missing or names none (before `lore init`).
func ProjectID(dir string) string {
	b, err := os.ReadFile(filepath.Clean(filepath.Join(dir, loreDir, dataDir, metaFile)))
	if err != nil {
		return ""
	}
	var m struct {
		ProjectID string `json:"project_id"`
	}
	if json.Unmarshal(b, &m) != nil {
		return ""
	}
	return m.ProjectID
}

// ownDataScanMax caps the actor files OwnData reads: one untrimmed row
// decides, and a repo holds a handful of actors.
const ownDataScanMax = 64

// OwnData reports whether the lore data under dir was written as an org's
// own repo: an actor row in .lore/data/actors holds a stable_key, a key
// lore strips from every actor copy it writes into a client repo (F18).
// Why (devco T-17): an own repo the git host moved to another owner
// matches no own: pattern any more, and this is the evidence that keeps it
// own (orgresolve.Inputs.OwnData) instead of a client repo by default.
func OwnData(dir string) bool {
	actors := filepath.Join(dir, loreDir, dataDir, "actors")
	ents, err := os.ReadDir(actors)
	if err != nil {
		return false
	}
	for i, e := range ents {
		if i >= ownDataScanMax {
			break
		}
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		b, rerr := os.ReadFile(filepath.Clean(filepath.Join(actors, e.Name())))
		if rerr != nil {
			continue
		}
		var row struct {
			StableKey string `json:"stable_key"`
		}
		if json.Unmarshal(b, &row) == nil && row.StableKey != "" {
			return true
		}
	}
	return false
}

// ProjectDir is the lore project root of a command run in dir
// (ProjectRoot), or dir itself when there is none. Why: run in a subfolder
// (cd src && lore …, an agent's cwd), Gather read _meta.json and
// .lore/org.yaml from the subfolder, found no project id, and every
// repo_orgs pin (lore org use) and store link missed: a client repo
// resolved to no org, with no guards and the fallback identity, while its
// top resolved right.
func ProjectDir(ctx context.Context, dir, home string) string {
	root, _ := projectDir(ctx, dir, home)
	return root
}

// projectDir is ProjectDir plus whether dir is inside a git work tree at
// all, from the one `git rev-parse` ProjectRoot runs (Gather records it,
// so whoami can say "not a git repo" without a second git call).
func projectDir(ctx context.Context, dir, home string) (root string, inWorkTree bool) {
	top, ok := workTreeTop(ctx, dir)
	if !ok {
		return dir, false
	}
	if root, ok := projectRootUnder(top, dir, home); ok {
		return root, true
	}
	return dir, true
}

// workTreeTop is the top of the git work tree dir is in; ok is false
// outside one (a plain folder, a bare repository, no git).
func workTreeTop(ctx context.Context, dir string) (top string, ok bool) {
	out, err := gitRun(ctx, "-C", dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", false
	}
	return fspath.Canonical(strings.TrimSpace(out)), true
}

// ProjectRoot is the nearest folder from dir up to its git work tree top
// that holds a .lore folder (a monorepo subproject wins over the top), the
// lore home (home, ~/.lore) excepted: a dotfiles repo above it is no
// project. ok is false outside a work tree (a plain folder, a bare
// repository) and when no .lore folder is on the way up. It is the same
// walk the repo store opens its root with (adapters/backend/git
// projectRoot).
func ProjectRoot(ctx context.Context, dir, home string) (root string, ok bool) {
	top, ok := workTreeTop(ctx, dir)
	if !ok {
		return "", false
	}
	return projectRootUnder(top, dir, home)
}

// projectRootUnder is ProjectRoot's walk from dir up to the work tree top.
func projectRootUnder(top, dir, home string) (root string, ok bool) {
	homeLore := ""
	if home != "" {
		homeLore = fspath.Canonical(home)
	}
	for d := fspath.Canonical(dir); ; d = filepath.Dir(d) {
		rel, rerr := filepath.Rel(top, d)
		if rerr != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return "", false // dir is not under the top (a symlinked path)
		}
		lore := filepath.Join(d, loreDir)
		if fi, serr := os.Stat(lore); serr == nil && fi.IsDir() && lore != homeLore {
			return d, true
		}
		if rel == "." || filepath.Dir(d) == d {
			return "", false
		}
	}
}

// Remotes reads dir's git remote urls as written in git config (never
// `git remote get-url`: insteadOf would swap the remote the org is keyed
// on for a mirror, F10 edge cases) and normalises them; a url that is not
// a hosted remote is a note. No git, no repo or no remote gives nil. An
// ssh alias spelling (git@<alias>:<owner>/<repo>.git) is normalised to the
// host it stands for (normalizeRemote), so classification, identity and
// every printed remote name github.com/<owner>/<repo> (D-531).
func Remotes(ctx context.Context, dir string) (norm, notes []string) {
	norm, _, notes = readRemotes(ctx, dir)
	return norm, notes
}

// readRemotes is Remotes plus local: the classification-only key
// (repourl.LocalRemoteKey, _local/<path>) of each remote that is a path on
// this machine (devco D-706). Gather keeps local apart from norm so a path
// remote never becomes a link key, a project id or an address; only the
// own:/repos: patterns see it.
func readRemotes(ctx context.Context, dir string) (norm, local, notes []string) {
	out, err := gitRun(ctx, "-C", dir, "config", "--get-regexp", rawRemoteKeyPattern)
	if err != nil {
		return nil, nil, nil // exit 1 = no remote configured
	}
	seen := map[string]bool{}
	seenNote := map[string]bool{}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	rules := insteadOfRules(lines)
	for _, line := range lines {
		key, val, ok := strings.Cut(line, " ")
		val = strings.TrimSpace(val)
		if !ok || val == "" || !strings.HasPrefix(key, "remote.") {
			continue
		}
		name := strings.TrimPrefix(key, "remote.")
		if i := strings.LastIndex(name, "."); i > 0 {
			name = name[:i]
		}
		n, err := normalizeRemote(val, rules)
		if err != nil {
			note := fmt.Sprintf("%s (%s): not a hosted remote, ignored", name, val)
			if lk, ok := localRemoteKey(ctx, dir, val); ok {
				note = fmt.Sprintf("%s (%s): a path on this machine, not a hosted remote; only own:/repos: patterns see it, as %s", name, val, lk)
				if !seen[lk] {
					seen[lk] = true
					local = append(local, lk)
				}
			}
			if !seenNote[note] {
				seenNote[note] = true
				notes = append(notes, note)
			}
			continue
		}
		if !seen[n] {
			seen[n] = true
			norm = append(norm, n)
		}
	}
	sort.Strings(norm)
	sort.Strings(local)
	return norm, local, notes
}

// localRemoteKey is repourl.LocalRemoteKey for a remote url of the repo at
// dir: a relative path (../x.git, ./x) is resolved against the work tree
// top, the folder git itself runs a fetch of it from, and ~/ against the
// home folder, so every spelling of one path gives one key.
func localRemoteKey(ctx context.Context, dir, val string) (string, bool) {
	if !repourl.IsLocalRemote(val) {
		return "", false
	}
	p := val
	switch {
	case strings.HasPrefix(p, "~/"):
		home, err := os.UserHomeDir()
		if err != nil {
			return "", false
		}
		p = filepath.Join(home, p[2:])
	case strings.HasPrefix(p, "./") || strings.HasPrefix(p, "../"):
		top, ok := workTreeTop(ctx, dir)
		if !ok {
			return "", false
		}
		p = filepath.Join(top, p)
	}
	return repourl.LocalRemoteKey(p)
}

// repoTopProjectID is the project id of the git top of the checkout root
// is in, when root is a package folder below that top ("" otherwise). A
// root holding .git (a folder, or the file of a worktree or submodule) is
// its own top, so git is not asked: Gather runs this for every repo with no
// link of its own, and the extra git run broke the startup budget of a
// plain read (journey land7 B, `memory list` at most 5 repo-top asks).
func repoTopProjectID(ctx context.Context, root string) string {
	if _, err := os.Lstat(filepath.Join(root, ".git")); err == nil {
		return ""
	}
	out, err := gitRun(ctx, "-C", root, "rev-parse", "--show-toplevel")
	if err != nil {
		return ""
	}
	top := strings.TrimSpace(out)
	if top == "" || fspath.Same(top, root) {
		return ""
	}
	return ProjectID(top)
}

// clientPatternMatches reports whether a repos: (client) pattern of any
// org entry matches one of remotes (D-7: only such a repo can be linked by
// its remote after the fact).
func clientPatternMatches(cfg *orgconf.Config, remotes []string) bool {
	for i := range cfg.Orgs {
		for _, raw := range cfg.Orgs[i].Repos {
			p, err := repourl.Compile(raw)
			if err != nil {
				continue
			}
			for _, r := range remotes {
				if p.Match(r) {
					return true
				}
			}
		}
	}
	return false
}

// scopeOrgs returns the org entries whose stores this repo's resolution
// may read, or nil for all of them (devco D-278: a command in org A's repo
// made fetches and ls-remotes to org B's store while resolving the org).
// The set is the entries the repo already names without any store
// (LORE_ORG, `lore org use`, the committed .lore/org.yaml, the active
// setup's org) plus every entry whose own:/repos: patterns match one of
// its remotes, so a client repo another org claims by pattern is still
// read and still fails closed. With no such name at all every entry is
// read, as before: then only the store links can say whose repo it is.
func scopeOrgs(cfg *orgconf.Config, s *Situation, in In) map[string]bool {
	var named []string
	named = append(named, strings.TrimSpace(in.EnvOrg), in.Setup.Org)
	if ro, ok := cfg.RepoOrgs[s.ProjectID]; ok && s.ProjectID != "" {
		named = append(named, ro.Org)
	}
	if s.Committed != nil {
		named = append(named, s.Committed.Org)
	}
	only := map[string]bool{}
	for _, n := range named {
		if n == "" {
			continue
		}
		for i := range cfg.Orgs {
			if cfg.Orgs[i].Name == n {
				only[n] = true
			}
		}
	}
	if len(only) == 0 {
		return nil
	}
	for i := range cfg.Orgs {
		if entryMatches(&cfg.Orgs[i], s.ClassRemotes()) {
			only[cfg.Orgs[i].Name] = true
		}
	}
	return only
}

// ClassRemotes are the remotes own:/repos: patterns are matched against:
// the hosted remotes and the path remotes' _local/<path> keys (devco
// D-706). Only classification and the own: command a person is shown use
// them; links, project ids and addresses use Remotes alone.
func (s *Situation) ClassRemotes() []string {
	if len(s.LocalRemotes) == 0 {
		return s.Remotes
	}
	return append(slices.Clone(s.Remotes), s.LocalRemotes...)
}

// Gather reads the machine and runs F10. A broken config is an error
// (E_CONFIG_INVALID); every other problem lands in the Situation.
func Gather(ctx context.Context, in In) (*Situation, error) {
	ctx = withFetchOnce(ctx) // each store fetched at most once while resolving (storeclone.go)
	cfg, exists, err := LoadConfig(in.Home)
	if err != nil {
		return nil, err
	}
	s := &Situation{Dir: in.Dir, Home: in.Home, Config: cfg, ConfigPath: ConfigPath(in.Home), HasConfig: exists}
	// The project's files (_meta.json, the committed org.yaml) live in
	// the project root, which a command run in a subfolder of the
	// checkout is below: read them there, as the repo store does.
	root, inTree := projectDir(ctx, in.Dir, in.Home)
	s.NotGitRepo = !inTree
	s.ProjectID = ProjectID(root)
	s.Remotes, s.LocalRemotes, s.RemoteNotes = readRemotes(ctx, in.Dir)
	if committed, cerr := LoadOrgFile(root); cerr != nil {
		s.CommittedErr = cerr
	} else {
		s.Committed = committed
	}
	var links orgresolve.LinkSource = orgresolve.NoLinks{}
	var defBranch func(string) string
	if in.Links != nil && len(cfg.Orgs) > 0 {
		links = in.Links
		defBranch = func(norm string) string { return in.Links.DefaultBranch(ctx, norm) }
	}
	if gl, ok := links.(*GitLinks); ok {
		if only := scopeOrgs(cfg, s, in); only != nil {
			scoped := *gl
			scoped.Only = only
			links = &scoped
		}
	}
	var lr orgresolve.LinkResult
	if s.ProjectID == "" {
		// A repo with no lore data in it is linked by its remote
		// (orgresolve.RemoteProjectID): the first remote a store links
		// gives the project id, which lives only in that link row.
		// D-532: a repo cloned through an ssh alias and linked before D-531
		// has a link row whose project id came from the alias spelling
		// (<alias>/<owner>/<repo>); that spelling is tried after the
		// resolved one, so the old row is still found. LinkedByRemote then
		// names that spelling: it is what the row keys the project by, and
		// `lore init` derives the same project id from it.
		spellings := aliasSpellings(ctx, root)
		byRemote := func(src orgresolve.LinkSource) {
		remotes:
			for _, r := range s.Remotes {
				for _, key := range append([]string{r}, spellings[r]...) {
					pid, perr := orgresolve.RemoteProjectID(key)
					if perr != nil {
						continue
					}
					got, lerr := src.Links(ctx, pid, sortedUnique([]string{r, key}))
					if lerr != nil {
						// a store that cannot be read as one (a code repo listed
						// under stores:) is reported by the project's own lookup and
						// by whoami, as before; here it only means no remote link
						// was found, so `lore init` in such a repo still runs
						break remotes
					}
					if len(got.Links) > 0 {
						s.ProjectID, s.LinkedByRemote = pid, key
						break remotes
					}
					// D-860: a link only a too-old copy holds does not link
					// the repo (fail closed), but it is kept so reads say
					// the folder was not searched and why
					s.UnknownLinks = appendUnknown(s.UnknownLinks, in.Home, cfg.LinkIndexMaxAge(), got.Old)
				}
			}
		}
		byRemote(links)
		if s.ProjectID == "" {
			linkedByRemoteID(ctx, s, links)
		}
		if s.ProjectID == "" {
			// D-7: a client repo (an org's repos: pattern matches it) that
			// no link names in this machine's copy of the org stores may
			// have been linked since the last fetch (the admin's `lore org
			// link`): fetch those stores once now, whatever live.fetch_ttl
			// says, so the first write after the link goes through instead
			// of failing until the copy expires.
			if gl, ok := links.(*GitLinks); ok && !gl.Always && clientPatternMatches(cfg, s.Remotes) {
				fresh := *gl
				fresh.Always = true
				links = &fresh
				byRemote(links)
				if s.ProjectID == "" {
					linkedByRemoteID(ctx, s, links)
				}
			}
		}
		if s.ProjectID != "" {
			s.UnknownLinks = nil // another remote (or the forced fetch) linked the repo
		}
	}
	linkRemotes := s.Remotes
	if s.LinkedByRemote != "" && !slices.Contains(linkRemotes, s.LinkedByRemote) {
		// D-532: the row keyed by an alias spelling names the repo by it
		linkRemotes = sortedUnique(append(slices.Clone(linkRemotes), s.LinkedByRemote))
	}
	lr, err = links.Links(ctx, s.ProjectID, linkRemotes)
	if err != nil {
		return nil, err
	}
	if len(lr.Links) == 0 && s.ProjectID != "" && s.LinkedByRemote == "" {
		// D-13: a package project of a monorepo (its own .lore below the
		// repo top) has no link of its own; the repo's link (the root
		// project's) covers it, so its writes go to the folder the repo is
		// linked to instead of failing "no internal project is linked".
		if rootPID := repoTopProjectID(ctx, root); rootPID != "" && rootPID != s.ProjectID {
			rl, rerr := links.Links(ctx, rootPID, s.Remotes)
			if rerr != nil {
				return nil, rerr
			}
			if len(rl.Links) > 0 {
				lr.Links, lr.Status, lr.Detail = rl.Links, rl.Status, rl.Detail+" (the repo's link: this package project has none of its own)"
			}
		}
	}
	s.OldLinks = lr.Old
	s.Result, s.ResolveErr = orgresolve.Resolve(orgresolve.Inputs{
		Config:             cfg,
		EnvOrg:             strings.TrimSpace(in.EnvOrg),
		ProjectID:          s.ProjectID,
		Remotes:            s.Remotes,
		LocalRemotes:       s.LocalRemotes,
		Committed:          s.Committed,
		Links:              lr,
		StoreDefaultBranch: defBranch,
		Setup:              in.Setup,
		OwnData:            s.LinkedByRemote == "" && OwnData(root),
	})
	if len(s.RemoteProjectIDs) > 1 {
		// devco:D-1086: whoami's links line says why the clone is not linked
		s.Result.LinkDetail += fmt.Sprintf("; links of %d projects (%s) name this repo's remote and this clone has no .lore/data/_meta.json to say which one it is, so none is used",
			len(s.RemoteProjectIDs), strings.Join(s.RemoteProjectIDs, ", "))
	}
	if s.ResolveErr == nil && s.Result.Org != nil && s.ProjectID != "" && in.Links != nil && orgresolve.IsStaging(s.Result.Org, defBranch) {
		if err := stagingLinks(ctx, s, in.Links); err != nil {
			return nil, err
		}
	}
	return s, nil
}

// linkedByRemoteID links a repo with no project id of its own by a store
// link that names its remote under another project id (devco:D-1086, hunt
// H-349): the repo ran `lore init` before `lore org link`, so the link
// carries init's id, and /.lore/ is ignored, so a teammate's clone has no
// _meta.json to read it from. The remote is what every clone shares: one
// project id at it is taken (the clone then reads, writes and inits as the
// first clone does); several are left unlinked and listed in
// RemoteProjectIDs, since nothing here says which one this clone is.
func linkedByRemoteID(ctx context.Context, s *Situation, src orgresolve.LinkSource) {
	rp, ok := src.(RemoteProjects)
	if !ok || len(s.Remotes) == 0 {
		return
	}
	pids, err := rp.ProjectsAtRemotes(ctx, s.Remotes)
	if err != nil || len(pids) == 0 {
		return // an unreadable store is reported by the project's own lookup below
	}
	if len(pids) > 1 {
		s.RemoteProjectIDs = pids
		return
	}
	got, err := src.Links(ctx, pids[0], s.Remotes)
	if err != nil || len(got.Links) == 0 {
		return
	}
	remote := got.Links[0].Remote
	for _, r := range s.Remotes { // the repo's own spelling of the remote the link names
		if r == remote || r == CanonicalRemote(remote) {
			remote = r
			break
		}
	}
	s.ProjectID, s.LinkedByRemote, s.RemoteProjectIDs = pids[0], remote, nil
	s.UnknownLinks = nil
}

// stagingLinks replaces the link answer of a staging entry chosen on
// purpose with that entry's own links (links exist per store branch,
// TEAM-011, side effect 19). A store branch that cannot be read makes the
// link status unknown (F10 fail closed).
func stagingLinks(ctx context.Context, s *Situation, src LinkSource) error {
	org := s.Result.Org
	l, ok, err := src.EntryLinks(ctx, org, s.ProjectID, s.Remotes)
	if err != nil {
		return err
	}
	if !ok {
		s.Result.Links = nil
		s.Result.LinkStatus = orgresolve.LinkStatusUnknown
		s.Result.LinkUnknown = true
		s.Result.LinkDetail = "cannot read the store branch of " + org.Name
		return nil
	}
	s.Result.Links = l
	detail := fmt.Sprintf("%d link(s) for this repo on %s's store branch %s (links are per store branch)",
		len(l), org.Name, strings.Join(entryBranches(org), ", "))
	if s.Result.LinkStatus == orgresolve.LinkStatusUnknown {
		s.Result.LinkDetail = detail + "; " + s.Result.LinkDetail
		return nil
	}
	s.Result.LinkStatus = orgresolve.LinkStatusKnown
	s.Result.LinkDetail = detail
	return nil
}

// entryBranches lists the store branches an entry uses, once each.
func entryBranches(o *orgconf.Org) []string {
	seen := map[string]bool{}
	var out []string
	for _, sc := range o.Stores {
		if b := sc.EffectiveBranch(); !seen[b] {
			seen[b] = true
			out = append(out, b)
		}
	}
	return out
}

// IsClient is the repo's role for the write path: client when F10 says
// client, when a staging entry's own links are not all own, or on any
// refusal or unreadable link (fail closed). No org, or the org's own
// repo, is internal.
func (s *Situation) IsClient() (bool, error) {
	if s.ResolveErr != nil {
		return true, s.ResolveErr
	}
	r := s.Result
	if r.LinkUnknown {
		return true, errs.New(errs.LinkUnknown, "the store links of this repo cannot be read: "+r.LinkDetail)
	}
	if r.Role == orgresolve.RoleClient {
		return true, nil
	}
	for _, l := range r.Links {
		if !l.Own {
			return true, nil
		}
	}
	return false, nil
}

// ResolveError maps an orgresolve refusal to the core's error codes, as
// v0.1.17's orgResolveCLIError.
func ResolveError(err error) error {
	var oe *orgresolve.Error
	if !errors.As(err, &oe) {
		return err
	}
	code := errs.InvalidInput
	switch oe.Kind {
	case orgresolve.KindAmbiguous:
		code = errs.OrgAmbiguous
	case orgresolve.KindDisagrees:
		code = errs.OrgDisagrees
	case orgresolve.KindLinkUnknown:
		code = errs.LinkUnknown
	case orgresolve.KindUnknownEntry:
		code = errs.InvalidInput
	case orgresolve.KindSetupMismatch:
		code = errs.SetupOrgMismatch
	}
	e := errs.New(code, oe.Error())
	if oe.Hint != "" {
		e = e.WithHint(oe.Hint)
	}
	return e
}

// appendUnknown adds to out the links of old (a too-old copy's links for
// one remote) not in it yet, each with its copy's last good fetch and the
// max age it is past (devco D-860).
func appendUnknown(out []UnknownLink, home string, maxAge time.Duration, old []orgresolve.Link) []UnknownLink {
	for _, l := range old {
		if slices.ContainsFunc(out, func(u UnknownLink) bool {
			return u.Entry == l.Entry && u.StoreURL == l.StoreURL && u.Folder == l.Folder
		}) {
			continue
		}
		dir, _ := cloneDir(home, l.StoreURL)
		out = append(out, UnknownLink{Link: l, Since: lastFetch(dir), MaxAge: maxAge})
	}
	return out
}

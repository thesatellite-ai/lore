package orgcfg

// orgsource.go — lore-org.yaml as the source of an org entry's shared
// fields (SOURCE_OF_TRUTH row 9) and the store side of a store move
// (row 7):
//
//	LocalSuggestion ─▶ the shared bare clone as fetched last (no network)
//	                ─▶ suggestionAt: the file, its git blob id (the
//	                   version a config copy is stamped with) and the
//	                   store's sto_ id from its marker
//	MoveOrgFileStore ─▶ clone + fetch the store at its NEW url ─▶ commit
//	                   lore-org.yaml with every stores[].url naming an old
//	                   address rewritten to the new one ─▶ push (autopush
//	                   rules as for a link) ─▶ the new blob id

import (
	"context"
	"fmt"
	"path"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	gitbackend "github.com/thesatellite-ai/lore/adapters/backend/git"
	"github.com/thesatellite-ai/lore/adapters/gitref"
	"github.com/thesatellite-ai/lore/logic/orgconf"
	"github.com/thesatellite-ai/lore/logic/repourl"
	"github.com/thesatellite-ai/lore/logic/storeaddr"
)

// orgMoveMessage is the commit subject of MoveOrgFileStore.
const orgMoveMessage = "lore: org %s store moved to %s"

// LocalSuggestion is ReadSuggestion from this machine's copy only: the
// store's clone as last fetched, no network. A store never
// cloned here is ErrStoreOffline.
func (g *GitLinks) LocalSuggestion(ctx context.Context, url, branch string) (Suggestion, error) {
	norm, err := repourl.NormalizeStore(url)
	if err != nil {
		return Suggestion{}, fmt.Errorf("orgcfg: store url %q: %w", url, err)
	}
	dir := g.cloneDirOf(norm)
	if lastFetch(dir).IsZero() {
		return Suggestion{}, fmt.Errorf("%w: %s (no local copy yet)", ErrStoreOffline, norm)
	}
	return g.suggestionAt(ctx, dir, norm, branch)
}

// suggestionAt reads the suggestion of the clone dir at branch ("" = the
// default branch), with its blob id and the marker's store id.
func (g *GitLinks) suggestionAt(ctx context.Context, dir, norm, branch string) (Suggestion, error) {
	if branch == "" {
		branch = g.DefaultBranch(ctx, norm)
	}
	tip, ok := orgFileTip(ctx, dir, branch)
	if !ok {
		if cloneHasNoBranches(ctx, dir) {
			// plainfiles:4: `lore org create` on a brand-new repo said "has
			// no branch main" with a hint about the repo's other branches.
			return Suggestion{}, fmt.Errorf("%w (%w): %s has no commits yet", ErrStoreEmpty, ErrNoStoreBranch, norm)
		}
		return Suggestion{}, fmt.Errorf("%w: %s has no branch %s", ErrNoStoreBranch, norm, branch)
	}
	if err := checkStoreTree(ctx, dir, tip, norm, branch); err != nil {
		return Suggestion{}, err
	}
	candidates := []string{fallbackOrgFolder, orgconf.OrgFolderRoot}
	storeID := ""
	names := OrgStoreNote{Store: norm}
	if raw, merr := gitRun(ctx, "-C", dir, "cat-file", "blob", tip+":"+storeMarkerFile); merr == nil {
		var mk struct {
			ID        string `yaml:"id"`
			OrgFolder string `yaml:"org_folder"`
			Org       string `yaml:"org"`
			OrgStore  string `yaml:"org_store"`
		}
		if yaml.Unmarshal([]byte(raw), &mk) == nil {
			storeID = mk.ID
			names = OrgStoreNote{Store: norm, Org: mk.Org, MainStore: mk.OrgStore}
			if mk.OrgFolder != "" {
				candidates = append([]string{mk.OrgFolder}, candidates...)
			}
		}
	}
	for _, cand := range candidates {
		for _, p := range orgFilePaths(cand) {
			sg, found, serr := readSuggestionFile(ctx, dir, tip, p, cand, norm, branch, storeID)
			if serr != nil || found {
				return sg, serr
			}
		}
	}
	// devco:D-721: a lore store with no lore-org.yaml is not an org's main
	// store; its marker may name the org and main store it belongs to
	// (org store add writes them), which the join follows.
	return Suggestion{}, &OrgStoreNoteError{Note: names, Branch: branch}
}

// OrgStoreNote is what a lore store that holds no lore-org.yaml says about
// the org it belongs to: lore-store.yaml's org: and org_store: keys,
// written by `lore org store add` into each of the org's other stores.
// Org and MainStore are "" in a store that names no org.
type OrgStoreNote struct {
	Store     string // the store read (normalised url)
	Org       string // the org's name, as its admin named it
	MainStore string // the org's main store url (the one with lore-org.yaml)
}

// OrgStoreNoteError is ErrNoOrgFile for a store that is a lore store: it
// carries the store's note on its org so a join can follow it to the main
// store, or say which url to join with (devco:D-721).
type OrgStoreNoteError struct {
	Note   OrgStoreNote
	Branch string
}

// Error implements error.
func (e *OrgStoreNoteError) Error() string {
	return fmt.Sprintf("%s: %s@%s", ErrNoOrgFile, e.Note.Store, e.Branch)
}

// Unwrap keeps errors.Is(err, ErrNoOrgFile) true for every caller.
func (e *OrgStoreNoteError) Unwrap() error { return ErrNoOrgFile }

// readSuggestionFile reads the lore-org.yaml at p in tip (folder its org
// folder); found is false when tip has no file there.
func readSuggestionFile(ctx context.Context, dir, tip, p, folder, norm, branch, storeID string) (Suggestion, bool, error) {
	if _, rerr := gitRun(ctx, "-C", dir, "cat-file", "-e", tip+":"+p); rerr != nil {
		return Suggestion{}, false, nil // no lore-org.yaml here
	}
	// R-7 (C30): only an admin's change to the org file is read; a
	// change by anyone else is held back and named (orgauthority.go).
	at, held := acceptedOrgFile(ctx, dir, tip, folder)
	if len(held) > 0 && at == "" {
		return Suggestion{Held: held}, false, fmt.Errorf("%w: %s@%s (every version of %s was held back: %s)", ErrNoOrgFile, norm, branch, p, held[0])
	}
	if at == "" {
		at = tip
	}
	raw, ap, ok, rerr := readFirstBlob(ctx, dir, at, orgFilePaths(folder))
	if rerr != nil {
		return Suggestion{}, false, rerr
	}
	if !ok {
		return Suggestion{}, false, nil
	}
	p = ap
	doc, perr := parseOrgFileDoc(raw)
	if perr != nil {
		return Suggestion{}, false, orgFileError(p, norm, perr)
	}
	if serr := doc.checkShortNames(); serr != nil {
		return Suggestion{}, false, fmt.Errorf("orgcfg: %s in %s: %w", p, norm, serr)
	}
	blob, berr := gitRun(ctx, "-C", dir, "rev-parse", at+":"+p)
	if berr != nil {
		return Suggestion{}, false, berr
	}
	return Suggestion{Doc: doc, Folder: folder, StoreURL: norm, Branch: branch, Version: strings.TrimSpace(blob), StoreID: storeID, Path: p, Held: held, dir: dir, at: at}, true, nil
}

// Shared is the suggestion's shared fields as an org entry holds them.
func (s Suggestion) Shared() orgconf.Shared {
	sh := orgconf.Shared{Own: s.Doc.Own, Repos: s.Doc.Repos, Defaults: orgconf.OrgDefaults{ClientRepos: s.Doc.Defaults.ClientRepos}, MinLoreVersion: s.Doc.MinLoreVersion}
	for _, st := range s.Doc.Stores {
		sh.Stores = append(sh.Stores, orgconf.Store{URL: st.URL, Name: st.Name, Branch: st.Branch, OrgFolder: st.OrgFolder, Audience: orgconf.Audience(st.Audience)})
	}
	return sh
}

// SharedFor is Shared as the org entry of the person with identity key
// (human:<email>) holds it (D-442, D-727): the whole file for an admin of
// the org (an open roster stint with org_role admin in the org folder, at
// the commit the file was read at, as for an org-file change, R-7), else
// without the admins-only stores (which come back as skipped) and the
// team stores of teams the person is not in (left out without a word). A
// file with no such store skips the roster read.
func (s Suggestion) SharedFor(ctx context.Context, key string) (orgconf.Shared, []orgconf.Store) {
	sh := s.Shared()
	if !sh.HasRestricted() {
		return sh, nil
	}
	return sh.ForPerson(s.ViewerOf(ctx, key))
}

// ViewerOf is the person with identity key as the org's stores see them
// at the commit the suggestion was read at: admin or not, and their
// roster teams. No key, or a suggestion not read from a clone, is a
// member of no team (fail safe: they only miss the restricted stores).
func (s Suggestion) ViewerOf(ctx context.Context, key string) orgconf.Viewer {
	if s.IsAdmin(ctx, key) {
		return orgconf.Viewer{Admin: true}
	}
	email, ok := strings.CutPrefix(strings.ToLower(strings.TrimSpace(key)), "human:")
	if !ok || email == "" || s.dir == "" || s.at == "" {
		return orgconf.Viewer{}
	}
	return orgconf.Viewer{Teams: teamsAt(ctx, s.dir, s.at, s.Folder, email)}
}

// IsAdmin reports whether the person with identity key is an admin of the
// org at the commit the suggestion was read at. No key, or a suggestion
// not read from a clone, is no admin (a member's copy: fail safe, they
// only miss the admins' store).
func (s Suggestion) IsAdmin(ctx context.Context, key string) bool {
	email, ok := strings.CutPrefix(strings.ToLower(strings.TrimSpace(key)), "human:")
	if !ok || email == "" || s.dir == "" || s.at == "" {
		return false
	}
	return orgAdminAt(ctx, s.dir, s.at, s.Folder, email)
}

// AdminEmails is the emails of the org's admins (an open roster stint
// with org_role admin, each actor's stable key) at the commit the
// suggestion was read at, sorted; empty when it was not read from a
// clone. Why (devco:D-1087): the line saying a store is no longer read
// names who to ask to put the person back.
func (s Suggestion) AdminEmails(ctx context.Context) []string {
	if s.dir == "" || s.at == "" {
		return nil
	}
	return adminEmailsAt(ctx, s.dir, s.at, s.Folder)
}

// Source is the stamp a config copy of this suggestion carries.
func (s Suggestion) Source() orgconf.OrgSource {
	return orgconf.OrgSource{Store: s.StoreID, Version: s.Version}
}

// OrgFileMove is one store move to record in lore-org.yaml.
type OrgFileMove struct {
	// URL is the org store's address now (where lore-org.yaml is written).
	URL string
	// Branch is the store branch ("" = its default branch).
	Branch string
	// Old are the addresses the store had; every stores[].url naming one
	// of them becomes New.
	Old []string
	New string
	// Org names the org in the commit message.
	Org string
	// Signature is the commit author.
	Signature gitref.Signature
}

// OrgFileMoveResult says what MoveOrgFileStore did.
type OrgFileMoveResult struct {
	// Changed is false when lore-org.yaml already named New (or named
	// none of Old): nothing was committed.
	Changed bool
	// Pushed / Offline / NoPush as for a link.
	Pushed, Offline, NoPush bool
	// Suggestion is the file as it now reads (its new blob id).
	Suggestion Suggestion
	// Undone is true when this move put the file back as it was before
	// the clone's last move, which was never pushed: both move commits
	// were dropped (dropNetZeroMove), so nothing waits to be sent.
	Undone bool
}

// MoveOrgFileStore rewrites the store urls in lore-org.yaml after a store
// moved (see the file comment). A store with no lore-org.yaml is
// ErrNoOrgFile.
func (g *GitLinks) MoveOrgFileStore(ctx context.Context, m OrgFileMove) (OrgFileMoveResult, error) {
	norm, dir, err := g.openClone(ctx, m.URL, false)
	if err != nil {
		return OrgFileMoveResult{}, err
	}
	cur, err := g.suggestionAt(ctx, dir, norm, m.Branch)
	if err != nil {
		return OrgFileMoveResult{}, err
	}
	branch := cur.Branch
	path := cur.Path
	res := OrgFileMoveResult{NoPush: !g.autopush(nil) || g.held(dir)}
	cr, err := commitStore(ctx, storeCommit{Dir: dir, Store: norm, Branch: branch, NoPush: res.NoPush, Route: g.Route,
		Message: fmt.Sprintf(orgMoveMessage, m.Org, m.New), Signature: m.Signature,
		Change: func(ctx context.Context, repo *gitref.Repo, tip string) (map[string][]byte, error) {
			old, found, rerr := repo.ReadFile(ctx, tip, path)
			if rerr != nil {
				return nil, rerr
			}
			if !found {
				return nil, fmt.Errorf("%w: %s@%s", ErrNoOrgFile, norm, branch)
			}
			old, err = acceptedOrgRaw(ctx, dir, tip, cur.Folder, old)
			if err != nil {
				return nil, err
			}
			if _, perr := parseOrgFileDoc(string(old)); perr != nil {
				return nil, orgFileError(path, norm, perr)
			}
			body, changed, eerr := moveOrgFileURLs(old, m.Old, m.New)
			if eerr != nil {
				return nil, orgFileError(path, norm, eerr)
			}
			if !changed {
				return nil, nil // already so
			}
			res.Changed = true
			return map[string][]byte{path: body}, nil
		}})
	res.Pushed, res.Offline = cr.Pushed, cr.Offline
	res.NoPush = res.NoPush || cr.Held // committed on top of waiting work; lore sync sends it
	if err != nil {
		return res, err
	}
	if res.Changed && !res.Pushed {
		res.Undone = dropNetZeroMove(ctx, dir, branch)
	}
	if res.Suggestion, err = g.suggestionAt(ctx, dir, norm, branch); err != nil {
		return res, err
	}
	return res, nil
}

// dropNetZeroMove drops the last two commits of branch in the store clone
// at dir when they are two unpushed store moves that cancel out (set-url
// to an address and straight back): the branch's tree is the one before
// both, so they change nothing, and the first may carry a path on this
// machine into the org's history (D-565, owner use pass: the round trip
// left two commits for the next sync to push). Anything else between or
// on top (a note, a pushed move) keeps every commit. It reports whether
// it dropped them; a git failure keeps them.
func dropNetZeroMove(ctx context.Context, dir, branch string) bool {
	ctx, unlock, err := gitbackend.LockClone(ctx, dir)
	if err != nil {
		return false
	}
	defer unlock()
	git := func(args ...string) (string, bool) {
		out, gerr := gitRun(ctx, append([]string{"-C", dir}, args...)...)
		return strings.TrimSpace(out), gerr == nil
	}
	head := "refs/heads/" + branch
	subjects, ok := git("log", "-2", "--format=%s", head)
	lines := strings.Split(subjects, "\n")
	if !ok || len(lines) != 2 || !isOrgMoveSubject(lines[0]) || !isOrgMoveSubject(lines[1]) {
		return false
	}
	now, ok1 := git("rev-parse", "--verify", "--quiet", head+"^{tree}")
	before, ok2 := git("rev-parse", "--verify", "--quiet", head+"~2^{tree}")
	if !ok1 || !ok2 || now != before {
		return false
	}
	if movePushed(git, head+"~1", trackingRef(branch)) {
		return false // the first move reached a remote: its undo must go there too
	}
	if cur, _ := git("symbolic-ref", "--quiet", "HEAD"); cur != head {
		return false // the clone has another branch out: leave it to the person
	}
	_, ok = git("reset", "--keep", head+"~2")
	return ok
}

// movePushed reports whether commit ever reached a remote: whether the
// tracking ref holds it now or held it at any point its reflog recorded.
// The reflog matters: set-url re-points origin, so after a move to another
// address the tracking ref follows that address and no longer shows what
// the old one got. No reflog to read answers true: nothing is dropped on
// a guess.
func movePushed(git func(args ...string) (string, bool), commit, track string) bool {
	tips, ok := git("reflog", "show", "--format=%H", track)
	if !ok || tips == "" {
		return true
	}
	for _, tip := range append(strings.Split(tips, "\n"), track) {
		if _, in := git("merge-base", "--is-ancestor", commit, tip); in {
			return true
		}
	}
	return false
}

// isOrgMoveSubject reports a commit subject MoveOrgFileStore writes.
func isOrgMoveSubject(subject string) bool {
	org, rest, ok := strings.Cut(strings.TrimPrefix(subject, "lore: org "), " store moved to ")
	return ok && org != "" && rest != "" && strings.HasPrefix(subject, "lore: org ")
}

// moveOrgFileURLs is raw (a lore-org.yaml) with every stores[].url naming
// one of old pointed at newURL; changed is false when none did. It edits
// the file in place like the other writers (orgFileMapping): every other
// key, a key this lore does not know included, keeps its place and its
// comments, and the format is stamped (D-873: a move by an older lore of
// the same format never drops a key a newer one added).
func moveOrgFileURLs(raw []byte, old []string, newURL string) (out []byte, changed bool, err error) {
	doc, top, err := orgFileMapping(raw)
	if err != nil {
		return nil, false, err
	}
	for i := 0; i+1 < len(top.Content); i += 2 {
		if top.Content[i].Value != orgFileStoresKey || top.Content[i+1].Kind != yaml.SequenceNode {
			continue
		}
		for _, entry := range top.Content[i+1].Content {
			if entry.Kind != yaml.MappingNode {
				continue
			}
			for j := 0; j+1 < len(entry.Content); j += 2 {
				u := entry.Content[j+1]
				if entry.Content[j].Value != orgFileKeyURL || u.Kind != yaml.ScalarNode || u.Value == newURL {
					continue
				}
				if slices.ContainsFunc(old, func(o string) bool { return storeaddr.Same(u.Value, o) }) {
					u.Value, changed = newURL, true
				}
			}
		}
	}
	if !changed {
		return nil, false, nil
	}
	out, err = yaml.Marshal(doc)
	return out, true, err
}

// trackingTip is the commit of branch's tracking ref in the clone dir,
// read from git's ref files when they can answer (devco:D-1128: every
// command reads the org file, ~5 times in one lore sync, a `git rev-parse`
// each where git itself reads), else asked of git.
func trackingTip(ctx context.Context, dir, branch string) (string, error) {
	if oid, ok := gitbackend.RefFromFiles(dir, trackingRef(branch)); ok {
		return oid, nil
	}
	track, err := gitRun(ctx, "-C", dir, "rev-parse", "--verify", "--quiet", trackingRef(branch)+"^{commit}")
	return strings.TrimSpace(track), err
}

// orgFileKeyURL is a stores[] entry's url key in lore-org.yaml.
const orgFileKeyURL = "url"

// orgFileTip is the commit the org file is read from: branchTip, except
// when this clone's branch and the fetched one have diverged and the local
// side changed neither an org file nor the store marker since they split.
// Then the fetched tip is read: a store clone holds local commits until
// lore sync (C5: notes, folders), and those must not hide a lore-org.yaml
// an admin pushed since (its own:/repos: patterns would be copied back to
// the old ones). A local change to the org file itself still wins, as
// before.
func orgFileTip(ctx context.Context, dir, branch string) (string, bool) {
	tip, ok := branchTip(ctx, dir, branch)
	if !ok {
		return tip, ok
	}
	track, err := trackingTip(ctx, dir, branch)
	if err != nil || track == "" || track == tip {
		return tip, true
	}
	base, err := gitRun(ctx, "-C", dir, "merge-base", tip, track)
	base = strings.TrimSpace(base)
	if err != nil || base == "" {
		return tip, true
	}
	changed, err := gitRun(ctx, "-C", dir, "diff", "--name-only", base, tip)
	if err != nil {
		return tip, true
	}
	for _, f := range strings.Split(strings.TrimSpace(changed), "\n") {
		if f == storeMarkerFile || path.Base(f) == OrgFile {
			return tip, true
		}
	}
	return track, true
}

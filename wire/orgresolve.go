// orgresolve.go — the org hooks of Options from the core's org resolution
// (adapters/orgcfg, logic/orgresolve), so both binaries answer "which org,
// which role, which org stores" with the same code (FA-OLDCODE-1).
//
// Flow (once per process, the first hook that asks):
//
//	OrgResolution.situation ──▶ orgcfg.Gather(home, dir, LORE_ORG, links)
//	   Org          ─▶ the resolved entry's identity (adapters/identity input)
//	   RepoIsClient ─▶ Situation.IsClient (fail closed)
//	   OrgStores    ─▶ the linked folder of the resolved entry's store + its
//	                   org folder ("<org>/<folder>", F13)
//	   OrgEntryStore─▶ any configured entry's store (`--from <org>/<folder>`)
//	   OrgSigners   ─▶ every entry with an identity signs its stores' commits
//
// v0.1.17 did this in saas/cmd/cli (coreOrg, coreRepoIsClient,
// coreOrgStores, coreOrgEntryStore, coreOrgSigners); those now call these
// methods.

package wire

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/thesatellite-ai/lore/adapters/backend/git"
	"github.com/thesatellite-ai/lore/adapters/identity"
	"github.com/thesatellite-ai/lore/adapters/lorehome"
	"github.com/thesatellite-ai/lore/adapters/orgcfg"
	"github.com/thesatellite-ai/lore/engine/attach"
	"github.com/thesatellite-ai/lore/logic/orgconf"
	"github.com/thesatellite-ai/lore/logic/orgresolve"
	"github.com/thesatellite-ai/lore/logic/repourl"
	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/model/row"
	"github.com/thesatellite-ai/lore/op"
	opsrow "github.com/thesatellite-ai/lore/ops/row"
	"github.com/thesatellite-ai/lore/schema"
	"github.com/thesatellite-ai/lore/store"
)

// OrgResolution answers the org hooks of one process from the machine's
// config. Build it with NewOrgResolution; the zero value is not usable.
type OrgResolution struct {
	home  string
	dir   string
	links orgcfg.LinkSource

	// Interactive reports whether a person can answer (stdin is a
	// terminal); nil = no. F14 refuses a rule or decision written into a
	// client repo without a terminal unless --to names the target.
	Interactive func() bool
	// IsAgent reports whether the caller is an agent (F14: an agent must
	// name the target of a rule or decision in a client repo); nil = no.
	IsAgent func(ctx context.Context) bool
	// RepoWriteCheck is the F16 write-time leak check of a row about to be
	// written into a client repo (root, the row kind, its text); nil skips
	// it (the commit hooks still check). The old binary passes its
	// v0.1.17 check (P3-ORG-3).
	RepoWriteCheck func(ctx context.Context, root, kind, text string) error
	// LoreText returns the fixed text lore writes into repo files (a
	// render's own lines, the pointer block): the leak checks never call it
	// internal, whatever a note quotes of it (devco:D-1180). nil = none.
	// cmd/lore passes the renderer's (renderhost.FixedText), which this
	// package cannot import.
	LoreText func() []string
	// Now is the clock of live decisions (a store clone's live.fetch_ttl,
	// storePush); nil = time.Now. cmd/lore passes its live clock, so a
	// test build's LORE_NOW decides the fetch as it stamps the rows (the
	// old binary's liveClock).
	Now func() time.Time

	// fetchAlways: this process fetches the store clones whatever the
	// fetch stamp says (FetchLinksAlways).
	fetchAlways bool

	// waited names the store clones whose waiting commits this process
	// already reported (pushreport.go, B2-5): a store and its folders share
	// one clone, so its commits are named once, not once per folder.
	waited waitedClones
	// heldSaid names the store clones whose held push (store.SyncReport.Held,
	// F-9) this process already said, once per clone like waited.
	heldSaid waitedClones
	// repairSaid names the store clones whose repair note
	// (store.SyncReport.Repair, `lore sync --repair`) this process already
	// said, once per clone like heldSaid.
	repairSaid waitedClones
	// fetched names the store clones this process (one CLI command, or one
	// REST request) already fetched: a later sync of the same clone, from
	// any of its folders, reuses that fetch (devco L-12-perf).
	fetched waitedClones

	// routed is the F14 rule of the routed create this process made, for
	// the "filed: <rule>" line (Routed).
	routed string

	// mu guards the gathered answer below. A plain mutex, not a sync.Once:
	// a following resolution (FollowConfig) gathers again after the config
	// changed, and a Once cannot be re-armed safely.
	mu   sync.Mutex
	done bool
	sit  *orgcfg.Situation
	err  error
	// follow: gather again when config.yaml changed since the last gather
	// (FollowConfig); stamp is that file's size and time at that gather.
	follow bool
	stamp  string
	// setup is the --setup choice (op.SetupOf) the kept answer was
	// gathered for: a call naming another gathers again (devco:D-683: a
	// hook resolved the folder's org before the run put the only org
	// setup in ctx, and task next from home then ranked no store).
	setup string
}

// now is r.Now, or the wall clock.
func (r *OrgResolution) now() time.Time {
	if r != nil && r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

// NewOrgResolution resolves the org of the project at dir from the config
// under home (~/.lore). links reads the org stores' links (F11); nil reads
// none, which fails closed for any org with stores.
func NewOrgResolution(home, dir string, links orgcfg.LinkSource) *OrgResolution {
	r := &OrgResolution{home: home, dir: dir, links: links}
	if g, ok := links.(*orgcfg.GitLinks); ok && g.Now == nil {
		// the clone fetch stamps (`lore store show` last fetch) follow the
		// same clock as the resolution's live decisions: r.Now, set by
		// cmd/lore after this (LORE_NOW in a test build), read at each call
		g.Now = r.now
	}
	return r
}

// FetchLinksAlways makes the link read of this process fetch every org
// store now, ignoring live.fetch_ttl: `lore sync` refreshes the link index
// (F11, v0.1.17 refreshLinkIndex). The attached store clones fetch now too
// (storePush, v0.1.17 fetchKind: FetchAlways for sync). Call it before the
// first Situation.
func (r *OrgResolution) FetchLinksAlways() {
	r.fetchAlways = true
	if g, ok := r.links.(*orgcfg.GitLinks); ok {
		g.Always = true
	}
}

// FollowConfig makes this resolution gather again whenever
// ~/.lore/config.yaml changed since its last gather, re-reading the org
// entries the store links come from. A server that outlives the config
// it started with calls it: the setup page saves a whole setup, its team
// step creates the org, and the next call on that same page must resolve
// that org and its person, not the empty answer read before the setup
// (devco J-16: team.invite refused "this repo has no org" until the page
// was restarted). A CLI command keeps its one answer for its whole run.
func (r *OrgResolution) FollowConfig() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.follow = true
}

// Situation is the gathered inputs and F10's decision, computed once (it
// may fetch the org stores); with FollowConfig, again after config.yaml
// changed.
func (r *OrgResolution) Situation(ctx context.Context) (*orgcfg.Situation, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	stamp := ""
	if r.follow {
		stamp = configStamp(r.home)
		if r.done && stamp != r.stamp {
			r.done = false
			r.reloadLinkConfig()
		}
	}
	if r.done && op.SetupOf(ctx) != r.setup {
		r.done = false // gathered for another --setup choice
	}
	if !r.done && uncachedSituation(ctx) {
		sit, err := r.gatherWithSetup(ctx)
		return sit, maskOrgErr(err)
	}
	if !r.done {
		// the stamp is taken before the gather: a write made during it is
		// seen as a change on the next call
		r.sit, r.err = r.gatherWithSetup(ctx)
		r.err = maskOrgErr(r.err)
		r.done, r.stamp, r.setup = true, stamp, op.SetupOf(ctx)
	}
	return r.sit, r.err
}

// Forget drops the kept answer, so the next Situation gathers again from
// the config and the store clones as they are now. A command that changed
// what the answer reads during its run calls it after the write: org link
// and unlink (the store folder's links), org use (config.yaml) and org set
// (.lore/org.yaml). devco:D-733: the first `lore org link` in a fresh
// client clone kept the answer gathered before its own link write (no
// link, so not a client repo), and the leak guard installed after a
// successful link (wire/host clientguard.go) read that answer and wrote no
// hook; only a second identical link installed it.
func (r *OrgResolution) Forget() {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.done {
		r.reloadLinkConfig()
	}
	r.done, r.sit, r.err = false, nil, nil
}

// uncachedSituationKey marks a ctx whose Situation call keeps nothing.
type uncachedSituationKey struct{}

// withUncachedSituation marks ctx so a Situation not computed yet is
// gathered for this call only and not kept. devco:D-388-init: lore init's
// client-repo question (ConfirmClientRepoInit, T-1) runs before init sets
// the project up; the situation it gathered then (the repo root's project,
// in a monorepo package) stayed for init's own writes, whose leak check
// refused the new project's repos row as "a row of another project".
func withUncachedSituation(ctx context.Context) context.Context {
	return context.WithValue(ctx, uncachedSituationKey{}, true)
}

// uncachedSituation reports whether ctx carries withUncachedSituation.
func uncachedSituation(ctx context.Context) bool {
	v, _ := ctx.Value(uncachedSituationKey{}).(bool)
	return v
}

// configStamp is config.yaml's size and modification time under home
// ("-" when it does not exist): a stat, no read.
func configStamp(home string) string {
	st, err := os.Stat(filepath.Join(home, ConfigFile))
	if err != nil {
		return "-"
	}
	return strconv.FormatInt(st.Size(), 10) + " " + strconv.FormatInt(st.ModTime().UnixNano(), 10)
}

// reloadLinkConfig gives the store link reader the config as it is now
// (StandaloneOrgResolution loaded it once at start). A config that does
// not read gives it none, as at start; Gather then reports the error.
func (r *OrgResolution) reloadLinkConfig() {
	g, ok := r.links.(*orgcfg.GitLinks)
	if !ok {
		return
	}
	cfg, _, err := orgcfg.LoadConfig(r.home)
	if err != nil {
		cfg = nil
	}
	g.Config = cfg
}

// maskOrgErr masks only the credentials in a lore error's message, hint
// and cause (repourl.MaskText). A gather error such as E_NOT_A_STORE names
// the store url, and that url is printed as it is, in a pipe and in CI
// too: a store's plain address is no secret, and the person needs it to
// act on the error. A non-lore error is returned as it is.
func maskOrgErr(err error) error {
	var e *errs.Error
	if err == nil || !errors.As(err, &e) {
		return err
	}
	c := *e
	c.Message, c.Hint = repourl.MaskText(c.Message), repourl.MaskText(c.Hint)
	if c.Cause != nil {
		if m := repourl.MaskText(c.Cause.Error()); m != c.Cause.Error() {
			c.Cause = errors.New(m)
		}
	}
	if c.Message == e.Message && c.Hint == e.Hint && c.Cause == e.Cause {
		return err
	}
	return &c
}

// Apply sets the org hooks of o from r (the hooks o already sets win, so
// an embedder can still replace one).
func (r *OrgResolution) Apply(o *Options) {
	if o.Org == nil {
		o.Org = r.Org
	}
	if o.RepoIsClient == nil {
		o.RepoIsClient = r.RepoIsClient
	}
	if o.OrgStores == nil {
		o.OrgStores = r.OrgStores
	}
	if o.RepoLinkedByRemote == nil {
		o.RepoLinkedByRemote = r.LinkedByRemote
	}
	if o.RepoLinkedProjectID == nil {
		o.RepoLinkedProjectID = r.LinkedProjectID
	}
	if o.RepoLinkTarget == nil {
		o.RepoLinkTarget = r.LinkTarget
	}
	if o.RepoUnknownLinks == nil {
		o.RepoUnknownLinks = r.UnknownLinks
	}
	if o.ClientRepo == nil {
		o.ClientRepo = r.ClientRepo
	}
	if o.OrgEntryStore == nil {
		o.OrgEntryStore = r.OrgEntryStore
	}
	if o.OrgSigners == nil {
		o.OrgSigners = r.OrgSigners
	}
	if o.OrgStoreURLs == nil {
		o.OrgStoreURLs = r.OrgStoreURLs
	}
	if o.DefaultTarget == nil {
		o.DefaultTarget = r.DefaultTarget
	}
	if o.GuardRepoWrite == nil {
		o.GuardRepoWrite = r.GuardRepoWrite
	}
}

// ClientRepo is Options.ClientRepo: the org this checkout is a client repo
// of by a match (a client link, or the org's repos: pattern), and its
// linked folder (the default link, else the first client link). Zero for a
// plain folder, a repo with no remote (a path remote counts by its
// _local/<path> key, devco D-706), an own repo, no org, or an org that
// cannot be resolved. A repo that is client only by the
// fail-closed default (nothing lists it as own) has Org "" and Unlisted
// set (devco D-525).
func (r *OrgResolution) ClientRepo(ctx context.Context) ClientRepo {
	s, err := r.Situation(ctx)
	if err != nil || s == nil || s.ResolveErr != nil || s.NotGitRepo || len(s.ClassRemotes()) == 0 {
		return ClientRepo{}
	}
	res := s.Result
	if res.Role != orgresolve.RoleClient {
		return ClientRepo{}
	}
	if !orgresolve.ClientByMatch(res.Org, res.Links, s.ClassRemotes()) {
		// client by the fail-closed default alone (an own repo never
		// listed under own:): Org stays "", Unlisted names the way out
		return UnlistedClientRepo(res.Org, res.Links, s.ClassRemotes())
	}
	out := ClientRepo{Org: res.Org.Name}
	for _, l := range res.Links {
		if l.Own {
			continue
		}
		if out.Folder == "" || l.Default {
			out.Folder = l.Folder
		}
	}
	return out
}

// storeAliases is the short name of org store sc (lore-org.yaml `name:`,
// else its repo name) when it differs from the name it is attached under
// (devco T-5: `--to <the store's name>` in a linked repo).
func storeAliases(sc *orgconf.Store, attachedAs string) []store.Source {
	if n := sc.ShortName(); n != "" && n != attachedAs {
		return []store.Source{store.Source(n)}
	}
	return nil
}

// LinkedByRemote is Options.RepoLinkedByRemote: the remote a store link
// names this repo by when it holds no project id of its own (orgcfg
// Situation.LinkedByRemote); "" when it has one, or nothing links it.
func (r *OrgResolution) LinkedByRemote(ctx context.Context) string {
	s, err := r.Situation(ctx)
	if err != nil || s == nil {
		return ""
	}
	return s.LinkedByRemote
}

// LinkedProjectID is Options.RepoLinkedProjectID: the project id of the
// store link that names this repo by its remote (orgcfg Situation
// ProjectID while LinkedByRemote is set); "" otherwise.
func (r *OrgResolution) LinkedProjectID(ctx context.Context) string {
	s, err := r.Situation(ctx)
	if err != nil || s == nil || s.LinkedByRemote == "" {
		return ""
	}
	return s.ProjectID
}

// UnknownLinks is Options.RepoUnknownLinks: the folders only a store copy
// older than link_index.max_age links this repo to by its remote, as
// "<org entry>/<folder>" (devco:D-860); nil when the situation cannot be
// read (the read's own error says why).
func (r *OrgResolution) UnknownLinks(ctx context.Context) []UnknownLink {
	s, err := r.Situation(ctx)
	if err != nil || s == nil {
		return nil
	}
	out := make([]UnknownLink, 0, len(s.UnknownLinks))
	for _, l := range s.UnknownLinks {
		name := l.Entry
		if f := strings.Trim(l.Folder, "/"); f != "" {
			name += targetSep + f
		}
		out = append(out, UnknownLink{Store: name, Since: l.Since, MaxAge: l.MaxAge})
	}
	return out
}

// LinkTarget is Options.RepoLinkTarget: "<store short name>/<folder>" of
// the link that names this repo (the default link first, else the first;
// the links of an old store copy, else the moved link, when no fresh one
// decides), by the short name of the link's store in the org entry the
// link belongs to ("" when the entry or the store is not in config.yaml,
// or no link names the repo). The short name, not the entry name: the
// entry name answers --to only while the entry's folder is attached, and
// this is the --to for a repo whose linked folder is not (devco:D-670).
func (r *OrgResolution) LinkTarget(ctx context.Context) string {
	s, err := r.Situation(ctx)
	if err != nil || s == nil || s.Config == nil {
		return ""
	}
	links := s.Result.Links
	if len(links) == 0 {
		links = s.OldLinks
	}
	if len(links) == 0 && s.Result.MovedLink != nil {
		links = []orgresolve.Link{*s.Result.MovedLink}
	}
	var pick *orgresolve.Link
	for i := range links {
		if pick == nil || (links[i].Default && !pick.Default) {
			pick = &links[i]
		}
	}
	if pick == nil || pick.Folder == "" {
		return ""
	}
	org := s.Config.FindOrg(pick.Entry)
	if org == nil {
		return ""
	}
	sc := org.StoreFor(pick.StoreURL)
	if sc == nil || sc.ShortName() == "" {
		return ""
	}
	return sc.ShortName() + targetSep + strings.Trim(pick.Folder, "/")
}

// Org is Options.Org: the resolved entry's name and identity; nil when no
// org resolves. A refusal (ambiguous, unknown LORE_ORG entry) is an error:
// a write must never be stamped with a guessed person.
func (r *OrgResolution) Org(ctx context.Context) (*identity.Org, error) {
	s, err := r.Situation(ctx)
	if err != nil {
		return nil, err
	}
	if s.ResolveErr != nil {
		return nil, orgcfg.ResolveError(s.ResolveErr)
	}
	o := s.Result.Org
	if o == nil {
		return nil, nil
	}
	return &identity.Org{Name: o.Name, Identity: identity.Entry{Key: o.Identity.Key, Name: o.Identity.Name, Handle: o.Identity.Handle}}, nil
}

// RepoIsClient is Options.RepoIsClient (fail closed: any error answers
// client).
func (r *OrgResolution) RepoIsClient(ctx context.Context) (bool, error) {
	s, err := r.Situation(ctx)
	if err != nil {
		return true, err
	}
	return s.IsClient()
}

// linkUnknownHint is the hint of E_LINK_UNKNOWN (B1-22): the store named
// in the message was never fetched (or not reachable), and `lore sync`
// fetches every store of the org.
const linkUnknownHint = "run `lore sync` to fetch the org's stores, then retry; `lore whoami` shows the link status"

// OrgStores is Options.OrgStores (CONFIG_GUIDE section 4 step 5b): the
// resolved entry's store attached under the entry's name at the folder
// this repo is linked to (the default link, else the first; else the
// committed .lore/org.yaml project; else the store root), and the org
// folder store under "<org>/<org folder>". Nothing is written to the repo
// (CFG7). An org refusal or unreadable links is an error (fail closed).
func (r *OrgResolution) OrgStores(ctx context.Context) ([]attach.Store, error) {
	s, err := r.Situation(ctx)
	if err != nil {
		return nil, err
	}
	if s.ResolveErr != nil {
		return nil, orgcfg.ResolveError(s.ResolveErr)
	}
	org := s.Result.Org
	if org == nil || len(org.Stores) == 0 {
		return nil, nil
	}
	links := s.Result.Links
	if s.Result.LinkUnknown {
		// W-15: offline with a copy older than the link index max age,
		// the folders the last fetched links name stay attached, so the
		// rows fetched then still read; the role still fails closed
		// (Result.LinkUnknown refuses an org write that names no store)
		if !slices.ContainsFunc(s.OldLinks, func(l orgresolve.Link) bool { return l.Entry == org.Name }) {
			return nil, errs.New(errs.LinkUnknown, "the store links of this repo cannot be read: "+s.Result.LinkDetail).
				WithHint(linkUnknownHint).WithNext("lore", "sync")
		}
		links = s.OldLinks
	}
	if s.Result.Disagreement != nil {
		// F10: LORE_ORG / org use contradicting a link. Nothing of the
		// chosen entry is attached, so opening never reaches a store of
		// the wrong org; reads keep the repo and personal rows, and every
		// org-scoped write is refused by decide (E_ORG_DISAGREES), as
		// v0.1.17 refused before touching any store (P3-CMDLORE-10).
		return nil, nil
	}
	var out []attach.Store
	linked := primaryLink(org.Name, links) // the leak guard's client team comes from this same link (leakscope.go)
	switch {
	case linked != nil:
		if sc := org.StoreFor(linked.StoreURL); sc != nil {
			out = append(out, attach.Store{Name: store.Source(org.Name), URL: sc.URL, Folder: linked.Folder, Branch: attachBranch(sc), Aliases: storeAliases(sc, org.Name)})
		}
	case s.Result.MovedLink != nil && s.Result.MovedLink.Entry == org.Name && org.StoreFor(s.Result.MovedLink.StoreURL) != nil:
		// The client repo moved: its old link's folder is attached so its
		// notes still read and the leak check still indexes them; writes
		// stay refused until it is linked here (no entry in Result.Links).
		ml := s.Result.MovedLink
		sc := org.StoreFor(ml.StoreURL)
		out = append(out, attach.Store{Name: store.Source(org.Name), URL: sc.URL, Folder: ml.Folder, Branch: attachBranch(sc)})
	case s.Committed != nil && s.Committed.Org == org.Name && s.Committed.Project != "":
		sc := &org.Stores[0]
		out = append(out, attach.Store{Name: store.Source(org.Name), URL: sc.URL, Folder: s.Committed.Project, Branch: attachBranch(sc)})
	default:
		sc := &org.Stores[0]
		out = append(out, attach.Store{Name: store.Source(org.Name), URL: sc.URL, Branch: attachBranch(sc)})
	}
	for i := range org.Stores {
		sc := &org.Stores[i]
		if sc.OrgFolder == "" {
			continue
		}
		company := attach.Store{Name: store.Source(org.Name + orgconf.RefSep + sc.OrgFolder), URL: sc.URL, Folder: sc.OrgFolder, Branch: attachBranch(sc)}
		// org_folder "." is a dedicated company store (F13), attached as
		// "<org>/."; skipped only when the entry above already attaches
		// that same root (one store folder keeps one name).
		if sc.OrgFolder == orgconf.OrgFolderRoot && slices.ContainsFunc(out, func(o attach.Store) bool { return sameStoreRoot(o, company) }) {
			break
		}
		out = append(out, company)
		break // one org folder per entry (F13)
	}
	return out, nil
}

// attachBranch is the attach branch of an entry store: "" for the default.
func attachBranch(sc *orgconf.Store) string {
	if b := sc.EffectiveBranch(); b != orgconf.DefaultStoreBranch {
		return b
	}
	return ""
}

// sameStoreRoot reports whether a and b both attach the root folder of the
// same store url on the same branch.
func sameStoreRoot(a, b attach.Store) bool {
	isRoot := func(f string) bool { f = strings.Trim(f, "/"); return f == "" || f == orgconf.OrgFolderRoot }
	return a.URL == b.URL && a.Branch == b.Branch && isRoot(a.Folder) && isRoot(b.Folder)
}

// OrgEntryStore is Options.OrgEntryStore: entry name's store at folder.
// With no folder it is this repo's link folder for that entry (its default
// link first), else the repo's default link folder; with neither it is
// v0.1.17's "name the folder" refusal. An unknown entry is not found.
func (r *OrgResolution) OrgEntryStore(ctx context.Context, name, folder string) (attach.Store, bool, error) {
	s, err := r.Situation(ctx)
	if err != nil {
		return attach.Store{}, false, err
	}
	org := s.Config.FindOrg(name)
	if org == nil || len(org.Stores) == 0 {
		return attach.Store{}, false, nil
	}
	sc := &org.Stores[0]
	if folder == "" {
		var link, fallback *string
		var entryFolders []string
		entryDefault := false
		for i := range s.Result.Links {
			l := &s.Result.Links[i]
			if l.Entry == name {
				entryFolders = append(entryFolders, l.Folder)
				entryDefault = entryDefault || l.Default
			}
			switch {
			case l.Entry == name && (link == nil || l.Default):
				link = &l.Folder
				if st := org.StoreFor(l.StoreURL); st != nil {
					sc = st
				}
			case l.Default && fallback == nil:
				fallback = &l.Folder
			}
		}
		if len(entryFolders) > 1 && !entryDefault {
			// TEAM-032 / side effect 4: several links, none the default:
			// refuse rather than pick one (P3-CMDLORE-10).
			return attach.Store{}, false, errs.Wrap(errs.InvalidInput, fmt.Sprintf("%v: candidates %s; pass --to %s/<folder> or mark one with `lore org link --org %s --project <folder> --default`",
				orgresolve.ErrTwoLinksNoDefault, strings.Join(entryFolders, ", "), name, name), orgresolve.ErrTwoLinksNoDefault)
		}
		switch {
		case link != nil:
			folder = *link
		case fallback != nil:
			folder = *fallback
		default:
			return attach.Store{}, false, errs.New(errs.InvalidInput, "--from "+name+": name the folder (<org>/<folder>); this repo has no default link")
		}
	}
	return attach.Store{Name: store.Source(name), URL: sc.URL, Folder: folder, Branch: attachBranch(sc)}, true, nil
}

// OrgSigners is Options.OrgSigners: every entry with an identity and
// stores signs its stores' commits with that identity (Q-R2-1). The name
// is the identity's name, else the email's local part (never the org's
// name: devco N-12 set a store clone's git user.name to "acme"); the
// email is the key's.
func (r *OrgResolution) OrgSigners(ctx context.Context) ([]OrgSigner, error) {
	cfg, _, err := orgcfg.LoadConfig(r.home)
	if err != nil || cfg == nil {
		return nil, err
	}
	var out []OrgSigner
	for i := range cfg.Orgs {
		org := &cfg.Orgs[i]
		sig, ok := orgCommitSigner(org)
		if !ok || len(org.Stores) == 0 {
			continue
		}
		s := OrgSigner{Name: sig.Name, Email: sig.Email}
		for _, st := range org.Stores {
			s.StoreURLs = append(s.StoreURLs, st.URL)
		}
		out = append(out, s)
	}
	return out, nil
}

// OrgStoreURLs is Options.OrgStoreURLs: every configured entry's store
// urls, whether or not it has an identity (INTEG-CFG7-1).
func (r *OrgResolution) OrgStoreURLs(ctx context.Context) ([]OrgStoreURL, error) {
	cfg, _, err := orgcfg.LoadConfig(r.home)
	if err != nil || cfg == nil {
		return nil, err
	}
	var out []OrgStoreURL
	for _, org := range cfg.Orgs {
		for _, st := range org.Stores {
			out = append(out, OrgStoreURL{Org: org.Name, URL: st.URL})
		}
	}
	return out, nil
}

// emailOfKey is the email of a `human:<email>` key, "" for another shape.
// orgCommitSigner is the one author of every commit lore makes in a store
// of org o (D-714), whichever op makes it: the git backend's writes and
// merges (OrgSigners → git.WithSigner), wire's own commits (adopt, folder
// add/remove, init, migrate: storeSigner.envFor) and the org-file commits
// of link, unlink, org config, org store add/remove/audience and set-url
// (storeSignature). It is orgs[<org>].identity: the identity's name (the
// email's local part when it has none) and the email of its key. ok is
// false when the org has no identity with an email.
func orgCommitSigner(o *orgconf.Org) (git.Signature, bool) {
	if o == nil {
		return git.Signature{}, false
	}
	email := emailOfKey(strings.TrimSpace(o.Identity.Key))
	if email == "" {
		return git.Signature{}, false
	}
	name := strings.TrimSpace(o.Identity.Name)
	if name == "" {
		name, _, _ = strings.Cut(email, "@")
	}
	return git.Signature{Name: name, Email: email}, true
}

func emailOfKey(key string) string {
	_, rest, ok := strings.Cut(key, ":")
	if !ok || !strings.Contains(rest, "@") {
		return ""
	}
	return rest
}

// isRoutedTable reports whether the table folder name holds a kind F14
// routes: the notes a repo linked to a store folder keeps there (D-723).
func isRoutedTable(table string) bool {
	_, ok := routeKinds[row.Table(table)]
	return ok
}

// isLeftoverNote is the "notes of its own" test of a linked repo's
// .lore/data (orgcfg.HoldsNotes): a routed kind (isRoutedTable) that a
// bulk move takes (opsrow.MovesInBulk). Why (devco:D-1100, hunt H-364):
// tags are routed (D-1085) but a move leaves them with their place (the
// moved rows take the folder's tag of the same name, engine placeTags), so
// a repo whose notes all moved still held its 0.1.17 tag and counted as
// holding notes: Project() answered the repo's own project while every
// write went to the folder, and `lore tag attach` missed the tag `lore tag
// add` had just written there; doctor kept printing a move that leaves
// the tag where it is.
func isLeftoverNote(table string) bool {
	return isRoutedTable(table) && opsrow.MovesInBulk(row.Table(table))
}

// routeKinds maps a core table to the kind name F14's routing rules
// (defaults.client_repos, routing.client_repos) use for it.
var routeKinds = map[row.Table]string{
	schema.TableMemories:  "memory",
	schema.TableRules:     "rule",
	schema.TableDecisions: "decision",
	schema.TableComments:  "comment",
	schema.TableTasks:     "task",
	schema.TableMissions:  "mission",
	// D-12: every other kind of note a person writes follows the same
	// rule (docs: "tasks, memories and other kinds: the linked project");
	// left out, `lore plan add` in a client repo wrote internal planning
	// text into the client's .lore/data, or was refused there.
	schema.TablePlans:             "plan",
	schema.TableTasklists:         "tasklist",
	schema.TablePatterns:          "pattern",
	schema.TablePlaybooks:         "playbook",
	schema.TablePrompts:           "prompt",
	schema.TableHotfixes:          "hotfix",
	schema.TableReminders:         "reminder",
	schema.TableIncidents:         "incident",
	schema.TableArchitectureNotes: "architecture_note",
	schema.TableCookbookRecipes:   "cookbook_recipe",
	schema.TableHandoffs:          "handoff",
	schema.TableTechDocs:          "tech_doc",
	// D-729: the rest of the notes a person writes, so a linked repo files
	// every one of them in its store folder and none lands in a pull
	// request of the code repo.
	schema.TableBehaviours:      "behaviour",
	schema.TableSuggestions:     "suggestion",
	schema.TableTastePrefs:      "taste_pref",
	schema.TableWorkflows:       "workflow",
	schema.TableWorkspaces:      "workspace",
	schema.TableSnapshots:       "snapshot",
	schema.TableExternalSources: "external_source",
	// devco D-1085: tags, commit links, task views and task templates stay
	// with the rows they serve, and in a linked repo those rows are in the
	// linked folder. Left out, `lore tag add` with no --to wrote the code
	// repo (refused E_STORE_READ_ONLY when the repo keeps no lore data of
	// its own) while the memory it tags went to the folder.
	schema.TableTags:          "tag",
	schema.TableCommitLinks:   "commit_link",
	schema.TableTaskViews:     "task_view",
	schema.TableTaskTemplates: "task_template",
}

// routeSettingKinds are the store-wide settings tables (no project_id) a
// person writes with a default place: resource kinds, resources, metadata
// keys, variables, secret rules and allow entries, and policies. They are
// routed exactly like the notes in routeKinds (one resolution:
// Options.DefaultTarget), so in a linked repo a settings write with no
// --to goes to the linked store folder, as every other write does.
//
// Why (devco:D-1090, owner decision 17, hunt H-355): ops/settings defaulted
// to the repo store, so in a linked repo that ran `lore init` every
// `lore vars set`, `lore policy set`, `lore resource kind add` and the rest
// wrote the code repo's .lore/data (into its pull requests) while its
// notes went to the folder. They are kept apart from routeKinds because
// that set also answers "does .lore/data still hold notes" (HoldsNotes):
// `lore init` writes a context.targets policy of its own, which is no
// leftover note. Kind fields and metadata values are not here: they are
// written beside their kind or key, wherever that lives; scopes follow
// the repo's identity rows (RepoHomeStore).
var routeSettingKinds = map[row.Table]string{
	schema.TableKinds:        "resource_kind",
	schema.TableResources:    "resource",
	schema.TableMetaKeys:     "meta_key",
	schema.TableVars:         "var",
	schema.TableSecretRules:  "secret_rule",
	schema.TableSecretAllows: "secret_allow",
	schema.TablePolicies:     "policy",
}

// routeKindOf is the F14 kind of table for a default target: a note kind (routeKinds) or a settings kind
// (routeSettingKinds); ok false for a table that places itself.
func routeKindOf(table row.Table) (string, bool) {
	if kind, ok := routeKinds[table]; ok {
		return kind, true
	}
	kind, ok := routeSettingKinds[table]
	return kind, ok
}

// Routed is the F14 rule that chose the target of this process's routed
// create ("" when none did), for v0.1.17's "  filed: <rule>" line.
func (r *OrgResolution) Routed() string { return r.routed }

// DefaultTarget is Options.DefaultTarget: a create of a routed kind that
// names no --to goes where F14 sends it. In a client repo that is the
// linked folder of the org store (attached under the org's name by
// OrgStores) or the folder a client-repo default names; in the org's own
// repo, or with no org, the repo store (""), where GuardRepoWrite still
// runs. A folder this process has not attached answers "" too, so the
// guard refuses it naming the --to to use (fail closed).
func (r *OrgResolution) DefaultTarget(ctx context.Context, q WriteQuery) (store.Source, error) {
	kind, ok := routeKindOf(q.Table)
	if !ok {
		return "", nil
	}
	s, dec, err := r.decide(ctx, false, kind, q)
	if err != nil {
		if _, setting := routeSettingKinds[q.Table]; setting {
			// a settings write follows a link that is there; F14's
			// refusals of a note with nowhere to go (a client repo with no
			// link, links that cannot be read) keep its place as before
			// (this repo's home, RepoHomeStore), never refuse it
			return "", nil
		}
		return "", err
	}
	if s.Result.Org == nil {
		return "", nil
	}
	if dec.Repo {
		// H-2: a repo linked by its remote holds no lore files, and its repo
		// store is a read-only cache under ~/.lore: the write goes to the
		// folder the link names, as a person would expect from "linked".
		if s.LinkedByRemote == "" {
			return "", nil
		}
		return r.linkedFolderTarget(ctx, s)
	}
	if s.Result.Role != orgresolve.RoleClient {
		// D-723, D-729: an own repo linked to a store folder writes to
		// that folder, whatever its .lore/data still holds; one not
		// attached here is refused with the exact --to (L-4), as a repo
		// linked by remote is.
		return r.linkedFolderTarget(ctx, s)
	}
	attached, named, err := r.attachedOrgStores(ctx)
	if err != nil {
		return "", err
	}
	for i, a := range attached {
		if a.Folder == dec.Folder {
			r.routed = dec.Rule
			return named[i].Name, nil
		}
	}
	return "", nil
}

// attachedOrgStores is OrgStores as given (raw) and under the names the
// open attaches them by (named, index for index): renameOrgClashes calls
// the linked folder "<org>/<folder>" when the repo's stores.yaml already
// gives the bare org name to another place (the store root `lore store
// init` attached in this repo). A default target must be the attached
// name: the bare name there is the store root, so a write with no --to
// landed in the root while it said it went to the linked folder, and a
// teammate whose clone keeps .lore/ (and its stores.yaml) out of git never
// saw it (devco:D-1086, hunt H-349).
func (r *OrgResolution) attachedOrgStores(ctx context.Context) (raw, named []attach.Store, err error) {
	raw, err = r.OrgStores(ctx)
	if err != nil || len(raw) == 0 {
		return raw, raw, err
	}
	top, terr := git.RepoRoot(ctx, r.dir, r.home)
	if terr != nil {
		return raw, raw, nil // not a repo: no stores.yaml to clash with
	}
	return raw, renameOrgClashes(raw, top), nil
}

// linkedFolderTarget is the attached store of the folder a link names
// (OrgStores attaches it under the entry's name), for a repo linked by
// remote (no lore files) and a linked own repo (D-723, D-729);
// a linked folder that is not attached is refused naming the --to.
func (r *OrgResolution) linkedFolderTarget(ctx context.Context, s *orgcfg.Situation) (store.Source, error) {
	why := "this repo's link"
	if s.LinkedByRemote != "" {
		why = "this repo holds no lore files and its store link by remote (" + s.LinkedByRemote + ")"
	}
	attached, named, err := r.attachedOrgStores(ctx)
	if err != nil {
		return "", err
	}
	linked := map[string]bool{} // the folders the link names
	for _, l := range s.Result.Links {
		if l.Entry == s.Result.Org.Name {
			linked[l.Folder] = true
		}
	}
	for i, a := range attached {
		// the org store attached at the linked folder; one attached at its
		// root (the link's store is not the entry's) is not that folder
		if a.Name == store.Source(s.Result.Org.Name) && linked[a.Folder] {
			r.routed = why + " names " + string(a.Name) + "/" + a.Folder
			return named[i].Name, nil
		}
	}
	// L-4: the linked folder is not attached (its store is not one of the
	// org entry's stores here): the read-only repo cache would refuse the
	// write with E_STORE_READ_ONLY, naming nothing to do. Refuse here with
	// the exact --to that reaches the linked folder.
	for _, l := range s.Result.Links {
		if l.Entry == s.Result.Org.Name && l.Folder != "" {
			to := s.Result.Org.Name + "/" + l.Folder
			return "", errs.New(errs.ReadOnly, why+" names folder "+l.Folder+" of "+l.StoreURL+", which is not attached here, so a write has nowhere to go").
				WithHint("name the folder: --to " + to + " (or add that store to the org entry in " + lorehome.Shown() + "/config.yaml so writes go there by themselves)")
		}
	}
	return "", nil
}

// GuardRepoWrite is Options.GuardRepoWrite: a create of a routed kind that
// lands in the repo store is refused when F14 sends it elsewhere (a
// client repo: internal knowledge never lands in it, D8) or when the
// links cannot be read (E_LINK_UNKNOWN); a write F14 keeps here gets the
// F16 leak check (RepoWriteCheck). explicit is `--to repo`.
func (r *OrgResolution) GuardRepoWrite(ctx context.Context, q WriteQuery, explicit bool) error {
	// notes only: a settings row (routeSettingKinds) that lands in the
	// repo store was put there by its own default (no link) or by --to
	// repo, and holds no note text for the client leak check
	kind, ok := routeKinds[q.Table]
	if !ok {
		return nil
	}
	s, dec, err := r.decide(ctx, explicit, kind, q)
	if err != nil {
		return err
	}
	if !dec.Repo {
		hint := "write it to a store listed in .lore/stores.yaml with --to <name>, or choose this repo with --to repo"
		if org := s.Result.Org; org != nil {
			hint = "write it to " + org.Name + "'s store with --to " + org.Name + "/" + dec.Folder + " (the folder " + dec.Folder + "/), or choose this repo with --to repo"
		}
		return errs.New(errs.Unsupported, "this repository's lore routing sends a "+kind+" to a store folder lore has not attached ("+dec.Rule+"); name the target with --to").
			WithHint(hint)
	}
	needs := s.Result.Role == orgresolve.RoleClient || s.Result.LinkUnknown
	if r.RepoWriteCheck == nil || !needs || strings.TrimSpace(q.Text) == "" {
		return nil
	}
	return r.RepoWriteCheck(ctx, s.Dir, kind, q.Text)
}

// decide is F14 for one create of kind: the org situation, --to repo when
// explicit, the team's client-repo defaults (lore-org.yaml until migrated)
// joined with the routing.client_repos policy (q.Routes; per kind a store
// target beats repo, CFG8) and the entry's personal defaults.
func (r *OrgResolution) decide(ctx context.Context, explicit bool, kind string, q WriteQuery) (*orgcfg.Situation, orgresolve.TargetDecision, error) {
	none := orgresolve.TargetDecision{}
	s, err := r.Situation(ctx)
	if err != nil {
		return nil, none, err
	}
	if s.ResolveErr != nil {
		return nil, none, orgcfg.ResolveError(s.ResolveErr)
	}
	if cerr := s.Result.CheckWrite(false, explicit); cerr != nil {
		return nil, none, orgcfg.ResolveError(cerr)
	}
	res := s.Result
	in := orgresolve.TargetInputs{Org: res.OrgName(), Kind: kind, Role: res.Role, LinkUnknown: res.LinkUnknown}
	if r.Interactive != nil {
		in.TTY = r.Interactive()
	}
	if r.IsAgent != nil && res.Role == orgresolve.RoleClient && !explicit {
		in.Agent = r.IsAgent(ctx) // read only where F14 uses it (identity resolution walks processes)
	}
	if explicit {
		in.To = orgresolve.ToRepo
	}
	links := res.Links
	if res.Org != nil && len(links) == 0 && s.ProjectID != "" && r.links != nil {
		// A staging entry chosen on purpose has its own links on its own
		// store branch (F10 skips them only for automatic matching).
		el, ok, lerr := r.links.EntryLinks(ctx, res.Org, s.ProjectID, s.Remotes)
		if lerr != nil {
			return nil, none, lerr
		}
		if ok {
			links = el
		}
	}
	for _, l := range links {
		in.Links = append(in.Links, orgresolve.TargetLink{Folder: l.Folder, Default: l.Default, Own: l.Own})
	}
	if s.Committed != nil {
		in.CommittedProject = s.Committed.Project
	}
	if res.Org != nil {
		in.PersonalDefaults = res.Org.Defaults.ClientRepos
		if r.links != nil {
			d, derr := r.links.ClientRepoDefaults(ctx, res.Org)
			if derr != nil {
				return nil, none, errs.Wrap(errs.StoreUnreachable, "read "+res.Org.Name+"'s lore-org.yaml", derr)
			}
			in.StoreDefaults = d
		}
	}
	in.StoreDefaults = joinRoutes(in.StoreDefaults, q.Routes)
	dec, err := orgresolve.ResolveTarget(in)
	if err != nil {
		return nil, none, targetError(err)
	}
	return s, dec, nil
}

// joinRoutes joins the routing.client_repos policy into the team defaults:
// per kind a store target beats repo (CFG8).
func joinRoutes(team, routes map[string]string) map[string]string {
	if len(routes) == 0 {
		return team
	}
	out := make(map[string]string, len(team)+len(routes))
	for k, v := range team {
		out[k] = v
	}
	for k, v := range routes {
		if cur, seen := out[k]; !seen || (cur == orgresolve.DefaultRepo && v != orgresolve.DefaultRepo) {
			out[k] = v
		}
	}
	return out
}

// targetError maps F14 refusals to codes, as v0.1.17's targetCLIError.
func targetError(err error) error {
	switch {
	case errors.Is(err, orgresolve.ErrLinkUnknown):
		return errs.New(errs.LinkUnknown, err.Error()+"; nothing written").
			WithHint("pass --to (repo, <org> or <org>/<folder>) or retry when the store is reachable")
	case errors.Is(err, orgresolve.ErrNeedsExplicitTo), errors.Is(err, orgresolve.ErrTwoLinksNoDefault), errors.Is(err, orgresolve.ErrNoLinkedProject):
		return errs.New(errs.InvalidInput, err.Error())
	}
	return errs.Wrap(errs.Internal, "decide the write target", err)
}

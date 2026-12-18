package wire

// orgsource.go — the org entry in ~/.lore/config.yaml as a stamped copy
// of the store's lore-org.yaml (SOURCE_OF_TRUTH row 9). lore-org.yaml is
// the source of stores, own, repos and defaults; the entry keeps its
// machine-local fields (label, identity, live, …) and carries
// `source: {store: sto_…, version: <blob id>}`.
//
//	refresh trigger: every core open (afterAttach) compares each entry's
//	stamp with lore-org.yaml in the org store's shared clone as last
//	fetched (no network); a fetch that brought a newer file makes the
//	next open copy it in:
//	  stale stamp            ─▶ copy the shared fields + new stamp
//	  no stamp, fields equal ─▶ stamp only
//	  no stamp, fields differ ─▶ left for the person: doctor warns, the
//	                             fix is `lore org refresh <org>`
//	doctor org_source: the stale and unstamped-different entries, fix
//	`lore org refresh <org>` (Refresh: the same copy, run on purpose)

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	gitbackend "github.com/thesatellite-ai/lore/adapters/backend/git"
	"github.com/thesatellite-ai/lore/adapters/backend/rowfs"
	"github.com/thesatellite-ai/lore/adapters/lorehome"
	"github.com/thesatellite-ai/lore/adapters/orgcfg"
	"github.com/thesatellite-ai/lore/engine/attach"
	"github.com/thesatellite-ai/lore/logic/orgconf"
	"github.com/thesatellite-ai/lore/logic/storeaddr"
	"github.com/thesatellite-ai/lore/model/errs"
	opsorgcmd "github.com/thesatellite-ai/lore/ops/orgcmd"
	"github.com/thesatellite-ai/lore/store"
)

// Config keys of the copied fields.
const (
	orgKeyStores = "stores"
	orgKeyOwn    = "own"
	// orgKeyMinLore is the org entry's copy of lore-org.yaml's
	// min_lore_version (devco:D-735).
	orgKeyMinLore = "min_lore_version"
	orgKeyRepos   = "repos"
	orgKeySource  = "source"
)

// orgRefreshLockWait bounds the automatic refresh's wait for the config
// lock: it is best effort and must never stall a command (the next open
// tries again).
const orgRefreshLockWait = 200 * time.Millisecond

// afterAttach runs the source-of-truth steps of an open (openAttached):
// refresh the org entries from their stores' lore-org.yaml, then refuse
// writes to a second address of a store id.
//
// A git hook's open (gitbackend.HookRead) skips the refresh: the copy is
// for the commands after it (the hook decides with the org entry it read
// before the open), and judging lore-org.yaml needs the store's verdicts,
// which a new lore's first open replays from the whole history (bug hunt
// H-384, devco:D-1122). The next other command, or the sync that fetched
// the file, refreshes the entry.
func afterAttach(ctx context.Context, home, top string, opened []attach.Opened, urls map[store.Source]string) {
	if !gitbackend.HookRead(ctx) {
		refreshOrgSources(ctx, home, urls)
	}
	markSplitAddresses(home, top, opened, urls)
}

// orgsOfStores returns the names of the org entries that list one of the
// store urls a command opened, or nil when none does (a folder in no org).
func orgsOfStores(cfg *orgconf.Config, urls map[store.Source]string) map[string]bool {
	var out map[string]bool
	for i := range cfg.Orgs {
		for _, sc := range cfg.Orgs[i].Stores {
			for _, u := range urls {
				if storeaddr.Same(sc.URL, u) {
					if out == nil {
						out = map[string]bool{}
					}
					out[cfg.Orgs[i].Name] = true
				}
			}
		}
	}
	return out
}

// orgSuggestionLocal is the lore-org.yaml org o's store holds on this
// machine (the org folder's store, else the first): ok is false when the
// store has no local copy or no lore-org.yaml.
func orgSuggestionLocal(ctx context.Context, home string, cfg *orgconf.Config, o *orgconf.Org) (orgcfg.Suggestion, bool) {
	sg, err := orgSuggestionLocalErr(ctx, home, cfg, o)
	return sg, err == nil && sg.Version != ""
}

// orgSuggestionLocalErr is orgSuggestionLocal with the reason a file was
// not read: the doctor names a lore-org.yaml of a newer format (E_OLD_LORE,
// devco:D-873) instead of skipping the org without a word.
func orgSuggestionLocalErr(ctx context.Context, home string, cfg *orgconf.Config, o *orgconf.Org) (orgcfg.Suggestion, error) {
	sc := o.OrgFolderStore()
	if sc == nil {
		if len(o.Stores) == 0 {
			return orgcfg.Suggestion{}, nil
		}
		sc = &o.Stores[0]
	}
	g := &orgcfg.GitLinks{Held: orgStoreHeld, Home: home, Config: cfg}
	return g.LocalSuggestion(ctx, sc.URL, sc.Branch)
}

// refreshOrgSources is the automatic refresh (see the file comment). Best
// effort: any failure leaves the entry for the doctor. Only the entries
// whose stores this command opened (urls) are refreshed, so a command in
// org A's repo never reads org B's store clone (devco D-278); a command
// that opened no org's store refreshes every entry, as before.
func refreshOrgSources(ctx context.Context, home string, urls map[store.Source]string) {
	cfg, _, err := orgcfg.LoadConfig(home)
	if err != nil || cfg == nil {
		return
	}
	refreshOrgEntries(ctx, home, cfg, orgsOfStores(cfg, urls))
}

// refreshSyncedOrgSources refreshes only the org entries that list one of
// the stores a sync touched (urls): a repo sync's fetch may bring an
// admin's lore-org.yaml move, and the teammate follows in that sync (devco
// D-699). Unlike refreshOrgSources it never falls back to every entry, so
// a sync in org A's repo, or of personal stores only, never reads org B's
// clone (D-278).
func refreshSyncedOrgSources(ctx context.Context, home string, urls map[store.Source]string) {
	if home == "" || len(urls) == 0 {
		return
	}
	cfg, _, err := orgcfg.LoadConfig(home)
	if err != nil || cfg == nil {
		return
	}
	if only := orgsSynced(cfg, urls); len(only) > 0 {
		refreshOrgEntries(ctx, home, cfg, only)
	}
}

// orgsSynced is the org entries a sync of the stores urls refreshes: those
// listing one of them, and none (never every entry, unlike the open's
// refresh) when no url is an org's store (devco D-278, D-699).
func orgsSynced(cfg *orgconf.Config, urls map[store.Source]string) map[string]bool {
	if len(urls) == 0 {
		return nil
	}
	return orgsOfStores(cfg, urls)
}

// refreshOrgEntries copies lore-org.yaml into the org entries of cfg that
// only names (every entry when only is nil); see refreshOrgSources.
func refreshOrgEntries(ctx context.Context, home string, cfg *orgconf.Config, only map[string]bool) {
	for i := range cfg.Orgs {
		o := &cfg.Orgs[i]
		if only != nil && !only[o.Name] {
			continue // another org's store: its own repos refresh it
		}
		sg, ok := orgSuggestionLocal(ctx, home, cfg, o)
		if !ok {
			continue
		}
		mine, _ := sg.SharedFor(ctx, orgPersonKey(cfg, o))
		switch orgconf.StateOf(o, sg.StoreID, sg.Version) {
		case orgconf.SourceCurrent:
			if !restrictedDiffer(orgconf.SharedOf(o), mine) {
				continue
			}
			// D-442, D-727: the file is unchanged but the person's role
			// or teams are not (made an admin or added to a team: the
			// store comes in; no longer: it goes, its clone left on
			// disk), so the entry is copied again.
		case orgconf.SourceStale:
		case orgconf.SourceUnstamped, orgconf.SourceOtherStore:
			if !orgconf.SharedOf(o).Equal(mine) {
				continue // the person decides: doctor, lore org refresh
			}
		}
		sh, _ := keepMovedStores(home, orgconf.SharedOf(o), mine)
		if writeOrgSource(home, orgRefreshLockWait, o.Name, sh, sg.Source()) == nil { // best effort, see above
			// D-727: a team (or admins) store this copy stops listing
			// for the person is said once, by the next lore sync
			// D-1087: with who to ask and the person's email, so the line
			// carries the exact command
			if ds := droppedRestricted(o.Name, orgconf.SharedOf(o), mine, sg.Shared()); len(ds) > 0 {
				recordDroppedStores(home, withDropWho(ds, orgPersonKey(cfg, o), sg.AdminEmails(ctx)))
			}
		}
	}
}

// orgPersonKey is the identity key of the person org entry o speaks for:
// the entry's own, else the config's top-level identity (F10 rule 6).
func orgPersonKey(cfg *orgconf.Config, o *orgconf.Org) string {
	if o.Identity.Key != "" {
		return o.Identity.Key
	}
	return cfg.Identity.Key
}

// mineOf is lore-org.yaml sg as org entry o's person holds it (D-442: no
// admins-only store for a member) and the stores left out for them.
func mineOf(ctx context.Context, cfg *orgconf.Config, o *orgconf.Org, sg orgcfg.Suggestion) (orgconf.Shared, []orgconf.Store) {
	return sg.SharedFor(ctx, orgPersonKey(cfg, o))
}

// restrictedDiffer reports whether the entry's copy have and the person's
// copy of the current file want list different admins-only or team
// stores: the person's role or teams changed since the copy (D-442,
// D-727).
func restrictedDiffer(have, want orgconf.Shared) bool {
	names := func(sh orgconf.Shared) []string {
		var out []string
		for _, s := range sh.Stores {
			if s.Restricted() {
				out = append(out, s.URL)
			}
		}
		return out
	}
	return !slices.Equal(names(have), names(want))
}

// keepMovedStores is sh (lore-org.yaml's copy) with each store url that
// `lore store set-url` moved on this machine kept: before's url stays
// when this machine's address record (state/store-addresses.json) names
// it as where that store (by its sto_ id) is now and the file still names
// another address. A member's set-url leaves lore-org.yaml to an admin
// (H-12), so until the admin records the move, the file names the old
// address; copying it back undid the member's move (G-16). kept lists
// the "<file url> → <kept url>" pairs.
func keepMovedStores(home string, before, sh orgconf.Shared) (orgconf.Shared, []string) {
	rec := readStoreAddrRecord(home)
	var kept []string
	stores := append([]orgconf.Store{}, sh.Stores...)
	for i := range stores {
		if i >= len(before.Stores) || storeaddr.Same(before.Stores[i].URL, stores[i].URL) {
			continue
		}
		mine := before.Stores[i].URL
		id := storeIDOnDisk(home, mine, before.Stores[i].Branch)
		if e, ok := rec.Stores[id]; id == "" || !ok || !storeaddr.Same(e.URL, mine) {
			continue
		}
		kept = append(kept, stores[i].URL+" → "+mine)
		stores[i].URL = mine
	}
	sh.Stores = stores
	return sh, kept
}

// writeOrgSource writes the copied fields and the stamp into org entry
// name, under the config lock (waiting at most wait), only when the whole
// file still validates.
func writeOrgSource(home string, wait time.Duration, name string, sh orgconf.Shared, src orgconf.OrgSource) (err error) {
	release, err := rowfs.LockFile(context.Background(), filepath.Join(home, configLockFile), wait)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, release()) }()
	b, err := orgConfigWith(home, func(root *yaml.Node) error { return setOrgSourceNode(root, name, sh, src) })
	if err != nil {
		return err
	}
	return writeMachineConfigFile(configPath(home), b, configFileMode)
}

// orgEntryNode is the orgs[] item named name, or nil.
func orgEntryNode(root *yaml.Node, name string) *yaml.Node {
	orgs := mapGet(root, configKeyOrgs)
	if orgs == nil || orgs.Kind != yaml.SequenceNode {
		return nil
	}
	for _, item := range orgs.Content {
		if n := mapGet(item, configKeyName); item.Kind == yaml.MappingNode && n != nil && n.Value == name {
			return item
		}
	}
	return nil
}

// setOrgSourceNode sets the copied fields and the stamp of org entry name.
func setOrgSourceNode(root *yaml.Node, name string, sh orgconf.Shared, src orgconf.OrgSource) error {
	entry := orgEntryNode(root, name)
	if entry == nil {
		return errs.New(errs.NotFound, "no org entry named "+name+" in "+lorehome.Shown()+"/"+ConfigFile)
	}
	if err := setOrgKey(entry, orgKeyStores, sh.Stores, len(sh.Stores) == 0); err != nil {
		return err
	}
	if err := setOrgKey(entry, orgKeyOwn, sh.Own, len(sh.Own) == 0); err != nil {
		return err
	}
	if err := setOrgKey(entry, orgKeyRepos, sh.Repos, len(sh.Repos) == 0); err != nil {
		return err
	}
	if err := setOrgKey(entry, orgKeyDefaults, sh.Defaults, len(sh.Defaults.ClientRepos) == 0); err != nil {
		return err
	}
	// devco:D-735: the org's floor, which folders and live refs this
	// machine creates for the org get
	if err := setOrgKey(entry, orgKeyMinLore, sh.MinLoreVersion, sh.MinLoreVersion == ""); err != nil {
		return err
	}
	return setOrgKey(entry, orgKeySource, src, false)
}

// orgKeyValue is a value setOrgSourceNode writes.
type orgKeyValue interface {
	[]orgconf.Store | []string | orgconf.OrgDefaults | orgconf.OrgSource | string
}

// setOrgKey sets key of entry to v (removed when empty).
func setOrgKey[T orgKeyValue](entry *yaml.Node, key string, v T, empty bool) error {
	if empty {
		mapDelete(entry, key)
		return nil
	}
	n := &yaml.Node{}
	if err := n.Encode(v); err != nil {
		return errs.Wrap(errs.Internal, "wire: encode org entry "+key, err)
	}
	mapSet(entry, key, n)
	return nil
}

// DoctorCheckOrgSource is the "org entry older than the store's
// suggestion" check of `lore doctor` (SOURCE_OF_TRUTH row 9).
const DoctorCheckOrgSource DoctorCheck = "org_source"

// DoctorOrgSources warns about each org entry whose copied fields are
// older than (or, unstamped, differ from) the store's lore-org.yaml.
func (a *App) DoctorOrgSources(ctx context.Context) ([]DoctorFinding, error) {
	cfg, _, err := orgcfg.LoadConfig(a.opts.Home)
	if err != nil {
		return nil, nil // lore config check reports a broken config
	}
	if j := a.orgJoinFinding(ctx, cfg); j != nil {
		return []DoctorFinding{*j}, nil
	}
	if cfg == nil {
		return nil, nil
	}
	var out []DoctorFinding
	for _, n := range orgcfg.NoAccessStores(a.opts.Home, cfg, nil) {
		// D-726: a store this login cannot reach is skipped by every read;
		// information with what to ask, nothing for lore to fix
		out = append(out, DoctorFinding{Check: DoctorCheckOrgSource, Level: DoctorNote, Message: orgcfg.NoAccessNote(n)})
	}
	// D-1087: a store lore stopped reading for this person, with the fix,
	// until it is read again or its clone is forgotten
	out = append(out, droppedStoreFindings(a.opts.Home)...)
	for i := range cfg.Orgs {
		o := &cfg.Orgs[i]
		sg, serr := orgSuggestionLocalErr(ctx, a.opts.Home, cfg, o)
		if errs.Has(serr, errs.OldLore) {
			// D-873: a newer lore_org is read by no command; the entry
			// keeps what it last copied until this lore is upgraded
			var le *errs.Error
			_ = errors.As(serr, &le) // errs.Has found it
			out = append(out, DoctorFinding{Check: DoctorCheckOrgSource, Level: DoctorWarning, Fix: unknownAudienceFix,
				Message: "org " + o.Name + ": " + le.Message + "; the org entry keeps what it last copied"})
			continue
		}
		if serr != nil || sg.Version == "" {
			continue
		}
		_, skipped := mineOf(ctx, cfg, o, sg)
		if known := knownSkippedStores(skipped); len(known) > 0 {
			// D-442: say why a store of the org is not on this machine, as
			// information: nothing to fix
			out = append(out, DoctorFinding{Check: DoctorCheckOrgSource, Level: DoctorNote, Message: strings.TrimPrefix(skippedStoresNote(o.Name, known), " · ")})
		}
		// D-734: a store of an audience this lore does not know is a
		// warning with the upgrade, never left out without a word
		out = append(out, unknownAudienceFindings(o.Name, a.BinaryVersion(), skipped)...)
		msg := ""
		switch orgconf.StateOf(o, sg.StoreID, sg.Version) {
		case orgconf.SourceCurrent:
			continue
		case orgconf.SourceStale:
			msg = "org entry " + o.Name + " is older than the store's suggestion (" + orgFileShown(sg) + " is at version " + short(sg.Version) + ", the entry copied " + short(o.Source.Version) + ")"
		case orgconf.SourceUnstamped, orgconf.SourceOtherStore:
			if mine, _ := mineOf(ctx, cfg, o, sg); orgconf.SharedOf(o).Equal(mine) {
				continue // stamped by the next open
			}
			msg = "org entry " + o.Name + " differs from the store's suggestion " + orgFileShown(sg) + " and records no source version (stores, own, repos or defaults were changed by hand or by an older lore)"
		}
		out = append(out, DoctorFinding{Check: DoctorCheckOrgSource, Level: DoctorWarning, Message: msg, Fix: "lore org refresh --org " + o.Name})
	}
	return out, nil
}

// skippedStoresNote is " · " and the sentence naming the admins-only
// stores of org a member's entry leaves out (D-442), "" when none.
func skippedStoresNote(org string, skipped []orgconf.Store) string {
	if len(skipped) == 0 {
		return ""
	}
	names := make([]string, 0, len(skipped))
	for _, s := range skipped {
		names = append(names, s.ShortName())
	}
	return " · " + org + "'s store " + strings.Join(names, ", ") + " is for the org's admins (audience: admins in lore-org.yaml); you are not an admin of " + org + ", so lore does not clone or read it (it comes in at your next sync if you are made an admin)"
}

// orgFileShown names lore-org.yaml in its store.
func orgFileShown(sg orgcfg.Suggestion) string {
	p := sg.Path
	if p == "" {
		p = orgcfg.OrgFilePath(sg.Folder)
	}
	return p + " in " + sg.StoreURL
}

// short is a blob id's first 7 characters.
func short(v string) string {
	if len(v) > 7 {
		return v[:7]
	}
	return v
}

// Refresh implements opsorgcmd.Refresher: fetch the org store, read its
// lore-org.yaml and copy stores, own, repos and defaults into the entry
// with the new stamp (the doctor's fix for org_source).
func (h *standaloneOrg) Refresh(ctx context.Context, in opsorgcmd.RefreshIn) (opsorgcmd.Report, error) {
	cfg, err := h.loadOrgConfig()
	if err != nil {
		return opsorgcmd.Report{}, err
	}
	o := cfg.FindOrg(in.Org)
	if o == nil {
		return opsorgcmd.Report{}, errs.New(errs.NotFound, "no org entry named "+in.Org+" in "+lorehome.Shown()+"/config.yaml").
			WithHint("entries: lore config check lists them; join one with lore org import --url <url>")
	}
	sc := o.OrgFolderStore()
	if sc == nil {
		if len(o.Stores) == 0 {
			return opsorgcmd.Report{}, errs.New(errs.InvalidInput, "org entry "+in.Org+" lists no store, so there is no lore-org.yaml to refresh from").
				WithHint("add the store to the entry, or import the org again: lore org import --url <store-url>")
		}
		sc = &o.Stores[0]
	}
	g := &orgcfg.GitLinks{Held: orgStoreHeld, Home: h.home, Config: cfg, Now: h.wall(), Route: h.router()}
	sg, err := g.ReadSuggestion(ctx, sc.URL, sc.Branch)
	if err != nil {
		return opsorgcmd.Report{}, orgFileError(err, sc.URL)
	}
	before := orgconf.SharedOf(o)
	state := orgconf.StateOf(o, sg.StoreID, sg.Version)
	mine, _ := mineOf(ctx, cfg, o, sg)
	after, kept := keepMovedStores(h.home, before, mine)
	keptLines := make([]string, 0, len(kept))
	for _, k := range kept {
		keptLines = append(keptLines, "  kept "+k+": lore store set-url moved it on this machine; lore-org.yaml still names the old address until an admin of "+in.Org+" runs lore store set-url --name "+in.Org+" --url <new-url>")
	}
	if state == orgconf.SourceCurrent && before.Equal(after) {
		return opsorgcmd.Report{Lines: append([]string{"org entry " + in.Org + " already matches " + orgFileShown(sg) + " (version " + short(sg.Version) + "); nothing changed"}, keptLines...)}, nil
	}
	if err := writeOrgSource(h.home, configLockWait, in.Org, after, sg.Source()); err != nil {
		return opsorgcmd.Report{}, err
	}
	lines := []string{"✓ org entry " + in.Org + " now copies " + orgFileShown(sg) + " (version " + short(sg.Version) + ")"}
	lines = append(lines, keptLines...)
	for i := range after.Stores {
		if i >= len(before.Stores) || before.Stores[i].URL != after.Stores[i].URL {
			lines = append(lines, "  store "+after.Stores[i].URL+" (was "+urlAt(before.Stores, i)+")")
		}
	}
	return opsorgcmd.Report{Lines: lines}, nil
}

// urlAt is the url of stores[i], or "none".
func urlAt(stores []orgconf.Store, i int) string {
	if i < len(stores) {
		return stores[i].URL
	}
	return "none"
}

// compile-time check: the org host offers org.refresh.
var _ opsorgcmd.Refresher = (*standaloneOrg)(nil)

// orgJoinFinding is doctor's note in a git repo with a hosted remote on a
// machine that has no org to switch to (a new laptop with only git access,
// B-14): the join command whoami's "join" line names. nil otherwise.
func (a *App) orgJoinFinding(ctx context.Context, cfg *orgconf.Config) *DoctorFinding {
	if !insideWorkTree(ctx, a.opts.RepoDir) {
		return nil
	}
	remotes, _ := orgcfg.Remotes(ctx, a.opts.RepoDir)
	committed, _ := orgcfg.LoadOrgFile(orgcfg.ProjectDir(ctx, a.opts.RepoDir, a.opts.Home))
	h := orgJoinHint(&orgcfg.Situation{Config: cfg, Remotes: remotes, Committed: committed})
	if h == "" {
		return nil
	}
	return &DoctorFinding{Check: DoctorCheckOrgSource, Level: DoctorNote, Message: h}
}

package wire

// storepushops.go — the App as opsstores.Pusher: `lore store set`,
// `lore store compact`, `lore store show <store>` and the per-store mode
// lines of `lore doctor` and `lore sync status` (storepushmode.go says
// where the settings live and who may change them).
//
//	store set me k=v       ─► config.yaml personal.<k> (this machine)
//	store set <org store>  ─► admin? ─► lore-store.yaml, one commit, pushed
//	store compact <store>  ─► personal, or admin of the org; no other clone
//	                          on this machine holds unpushed work ─► git
//	                          Backend.Compact (epoch +1, lease push)

import (
	"context"
	"fmt"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/thesatellite-ai/lore/adapters/backend/git"
	"github.com/thesatellite-ai/lore/adapters/backend/rowfs"
	"github.com/thesatellite-ai/lore/adapters/orgcfg"
	"github.com/thesatellite-ai/lore/engine/attach"
	"github.com/thesatellite-ai/lore/logic/formatgate"
	"github.com/thesatellite-ai/lore/logic/onboard"
	"github.com/thesatellite-ai/lore/logic/storepush"
	"github.com/thesatellite-ai/lore/model/errs"
	opsstores "github.com/thesatellite-ai/lore/ops/stores"
	"github.com/thesatellite-ai/lore/store"
)

var _ opsstores.Pusher = (*App)(nil)

// storeSetSubject starts the commit of an org store's settings.
const storeSetSubject = "lore: store set "

// openGitStore opens src's store as a git clone (the caller closes it).
func (a *App) openGitStore(ctx context.Context, src attach.Store) (*git.Backend, func(), error) {
	if err := a.untrustedStoreErr(ctx, src); err != nil {
		return nil, nil, err // devco R-9: never cloned before the person's yes
	}
	canon, err := canonical(attach.Store{URL: src.URL, Branch: src.Branch})
	if err != nil {
		return nil, nil, err
	}
	if _, perr := url.Parse(canon); perr != nil {
		return nil, nil, errs.New(errs.StoreScheme, "wire: the store url does not parse")
	}
	b, err := a.openStore(ctx, canon, src.URL)
	if err != nil {
		return nil, nil, err
	}
	gb := gitOf(b)
	if gb == nil || !gb.CloneMode() {
		_ = b.Close()
		return nil, nil, errs.New(errs.StoreScheme, "wire: the store has no git clone")
	}
	return gb, func() { _ = b.Close() }, nil
}

// StorePush implements opsstores.Pusher.
func (a *App) StorePush(ctx context.Context, name string) (opsstores.PushView, error) {
	if name == attach.ReservedMe {
		// The personal store: a folder store has no push settings, but
		// show still says where it is and which setups share it.
		src, err := a.findStore(ctx, "store show", name)
		if err != nil {
			return opsstores.PushView{}, err
		}
		if strings.HasPrefix(src.URL, folderURLScheme) {
			return opsstores.PushView{Store: name, Place: opsstores.PlacePersonal, Folder: true,
				URL: src.URL, SharedBy: a.personalSharedBy(src.URL)}, nil
		}
	}
	src, place, org, err := a.placeOf(ctx, "store show", name)
	if err != nil {
		return opsstores.PushView{}, err
	}
	gb, done, err := a.openGitStore(ctx, src)
	if err != nil {
		return opsstores.PushView{}, err
	}
	defer done()
	place, org = refinePlace(gb.Dir(), place, org)
	v := a.pushView(ctx, name, gb, place, org)
	if place == placePersonal {
		v.URL, v.SharedBy = src.URL, a.personalSharedBy(src.URL)
	}
	return v, nil
}

// personalSharedBy names the live setups whose personal store is url: their
// own personal_store, or the shared personal.store they inherit. Display
// only: a config that does not read names none.
func (a *App) personalSharedBy(url string) []string {
	cfg, err := ReadSetupsConfig(a.opts.Home)
	if err != nil {
		return nil
	}
	same := func(u string) bool {
		u = strings.TrimSpace(u)
		if u == "" {
			return false
		}
		if u == url {
			return true
		}
		x, xok := storeKey(u) // an ssh alias spelling is the same store (D-493)
		y, yok := storeKey(url)
		return xok && yok && x == y
	}
	var out []string
	for _, e := range cfg.Setups {
		switch ps := strings.TrimSpace(e.PersonalStore); ps {
		case onboard.PersonalStoreNone:
		case "", onboard.PersonalStoreInherit:
			if same(cfg.SharedStore) {
				out = append(out, e.Name)
			}
		default:
			if same(ps) {
				out = append(out, e.Name)
			}
		}
	}
	return out
}

// pushView is one store's settings and state.
func (a *App) pushView(ctx context.Context, name string, gb *git.Backend, place pushPlace, org string) opsstores.PushView {
	v := opsstores.PushView{Store: name, Place: opsstores.PlacePersonal}
	switch place {
	case placeOrg:
		v.Place, v.Org, v.Admin = opsstores.PlaceOrg, org, orgRosterAdmin(ctx, a.opts.Home, org)
	case placeStore:
		v.Place = opsstores.PlaceStore
	}
	s, err := storepush.FromRaw(a.rawSettings(gb, place))
	if err != nil {
		v.Problem, s = err.Error(), storepush.Default()
	}
	v.Push, v.PushEvery = string(s.Push), storepush.FormatAge(s.PushEvery)
	v.Compact = storepush.CompactOff
	if s.Compact {
		v.Compact = storepush.CompactOn
	}
	if s.CompactAfter > 0 {
		v.CompactAfter = storepush.FormatAge(s.CompactAfter)
	}
	v.CompactArchive = storepush.CompactOff
	if s.CompactArchive {
		v.CompactArchive = storepush.CompactOn
	}
	v.Squash = storepush.SquashOn
	if !s.Squash() {
		v.Squash = storepush.SquashOff
	}
	v.Summary = s.Describe()
	v.Epoch = gb.Epoch(ctx)
	v.Unpushed, _ = gb.Unpushed(ctx) // display only
	if oldest, oerr := gb.OldestUnpushed(ctx); oerr == nil && !oldest.IsZero() {
		now := a.opts.Wall()
		v.WaitingSince = oldest.Local().Format(time.RFC3339)
		v.WaitingFor = storepush.FormatAge(now.Sub(oldest).Truncate(time.Minute))
		if now.Sub(oldest) < time.Minute {
			v.WaitingFor = "under 1m"
		}
		v.Stale = storepush.Stale(oldest, now)
	}
	if t := readStamp(git.StateDirOf(gb.Dir()), pushStampFile); !t.IsZero() {
		v.LastPush = t.Local().Format(time.RFC3339)
	}
	return v
}

// normalized is set's values spelled the way the files keep them, and the
// raw settings after applying them over cur; a whole that does not hold
// together (compact=on without compact_after) is E_INVALID_INPUT.
func normalized(cur storepush.Raw, set []storepush.Assignment) (storepush.Raw, error) {
	next := cur
	for _, s := range set {
		if _, err := storepush.Default().Apply(s.Key, s.Value); err != nil {
			return cur, errs.New(errs.InvalidInput, "store set: "+err.Error()).
				WithHint("push=now|batch|manual, push_every=<interval ≥ 1m>, squash=on|off, compact=on|off, compact_after=<age ≥ 1d>")
		}
		v := strings.ToLower(strings.TrimSpace(s.Value))
		if s.Key == storepush.KeyPushEvery || s.Key == storepush.KeyCompactAfter {
			d, err := storepush.ParseAge(s.Value)
			if err != nil {
				return cur, errs.New(errs.InvalidInput, "store set: "+s.Key+": "+err.Error())
			}
			v = storepush.FormatAge(d)
		}
		next = next.With(s.Key, v)
	}
	if _, err := storepush.FromRaw(next); err != nil {
		return cur, errs.New(errs.InvalidInput, "store set: "+err.Error()).
			WithHint("e.g. compact=on compact_after=30d; push_every at least 1m, compact_after at least 1d")
	}
	return next, nil
}

// SetStorePush implements opsstores.Pusher.
func (a *App) SetStorePush(ctx context.Context, name string, set []storepush.Assignment) (opsstores.PushView, error) {
	src, place, org, err := a.placeOf(ctx, "store set", name)
	if err != nil {
		return opsstores.PushView{}, err
	}
	if place == placeStore {
		// A stores.yaml store may be an org's store this machine has not
		// imported: its worktree's lore-org.yaml says so.
		gb, done, oerr := a.openGitStore(ctx, src)
		if oerr != nil {
			return opsstores.PushView{}, oerr
		}
		place, org = refinePlace(gb.Dir(), place, org)
		done()
	}
	changed := false
	switch place {
	case placePersonal:
		cur, rerr := personalPushRaw(a.opts.Home)
		if rerr != nil {
			return opsstores.PushView{}, rerr
		}
		next, nerr := normalized(cur, set)
		if nerr != nil {
			return opsstores.PushView{}, nerr
		}
		if changed = next != cur; changed {
			if werr := writePersonalPush(a.opts.Home, next); werr != nil {
				return opsstores.PushView{}, werr
			}
		}
	case placeOrg, placeStore:
		if place == placeOrg && !orgRosterAdmin(ctx, a.opts.Home, org) {
			return opsstores.PushView{}, errNotAdmin(a.opts.Home, "store set", name, org)
		}
		c, werr := a.setOrgStorePushAt(ctx, src, name, set)
		if werr != nil {
			return opsstores.PushView{}, werr
		}
		changed = c
	}
	gb, done, err := a.openGitStore(ctx, src)
	if err != nil {
		return opsstores.PushView{}, err
	}
	defer done()
	v := a.pushView(ctx, name, gb, place, org)
	v.Changed = changed
	return v, nil
}

// setOrgStorePushAt writes set into the lore-store.yaml of the store src
// (an org's store, or a stores.yaml store; one commit, pushed); the caller
// has checked the admin of an org store. changed is false when the store
// already reads that way.
func (a *App) setOrgStorePushAt(ctx context.Context, src attach.Store, name string, set []storepush.Assignment) (bool, error) {
	changed := false
	err := a.withStoreDir(ctx, src, storeSetSubject+name, func(dir string) ([]string, error) {
		m, rerr := rowfs.ReadMarker(dir)
		if rerr != nil {
			return nil, rerr
		}
		if m.ID.IsZero() {
			return nil, errs.New(errs.OldLore, "store set: "+name+" still has a v0.1.17 "+rowfs.MarkerFile+" (no store id)").
				WithHint("run lore fix first")
		}
		next, nerr := normalized(m.Push, set)
		if nerr != nil {
			return nil, nerr
		}
		if next == m.Push {
			return nil, nil
		}
		m.Push, changed = next, true
		if werr := rowfs.WriteMarker(dir, m); werr != nil {
			return nil, werr
		}
		return []string{rowfs.MarkerFile}, nil
	})
	return changed, err
}

// writePersonalPush writes the personal: block's push keys (an unset one
// is removed), keeping the rest of config.yaml as it is.
func writePersonalPush(home string, r storepush.Raw) error {
	return editMachineConfig(home, func(root *yaml.Node) error {
		p := mapChild(root, configKeyPersonal)
		for _, kv := range r.Pairs() {
			if kv[1] == "" {
				mapDelete(p, kv[0])
				continue
			}
			mapSet(p, kv[0], scalar(kv[1]))
		}
		return nil
	})
}

// CompactStore implements opsstores.Pusher.
func (a *App) CompactStore(ctx context.Context, in opsstores.CompactIn) (opsstores.CompactOut, error) {
	src, place, org, err := a.placeOf(ctx, "store compact", in.Store)
	if err != nil {
		return opsstores.CompactOut{}, err
	}
	gb, done, err := a.openGitStore(ctx, src)
	if err != nil {
		return opsstores.CompactOut{}, err
	}
	defer done()
	place, org = refinePlace(gb.Dir(), place, org)
	if in.Verify { // a read: anyone with a copy checks it against the archive
		v, verr := gb.VerifyEpoch(ctx)
		if verr != nil {
			return opsstores.CompactOut{}, verr
		}
		return opsstores.CompactOut{Store: in.Store, Verify: true, Verified: v.Verified, Reason: v.Reason, FromEpoch: v.Epoch, ToEpoch: v.Epoch,
			Archive: v.Archive, OldTip: shortID(v.OldTip)}, nil
	}
	if place == placeOrg && !orgRosterAdmin(ctx, a.opts.Home, org) {
		run := "lore store compact --store " + in.Store
		if in.AgentCommits {
			run += " --agent-commits" // the admin's run of the same command (devco:D-1092)
		}
		return opsstores.CompactOut{}, errNotAdmin(a.opts.Home, "store compact", in.Store, org).WithHint("ask the org admin to run `" + run + "`; only an admin rewrites an org store's history")
	}
	s := a.storeSettings(gb, place)
	if in.AgentCommits {
		return a.resignAgentCommits(ctx, gb, in, place, org, s)
	}
	if !s.CompactArchive || !git.CompactV2Enabled() {
		return opsstores.CompactOut{}, errs.New(errs.Refused, "store compact: compaction with an archive is behind its flag; "+in.Store+" needs compact_archive=on and the run LORE_COMPACT_V2=1").
			WithHint("lore store set --store " + in.Store + " --settings compact_archive=on, then LORE_COMPACT_V2=1 lore store compact --store " + in.Store + " --dry-run")
	}
	// devco:D-1010: the org's floor refuses only the real run; a dry run
	// shows its plan and says what the real run needs first
	gap, raise := compactFloorGap(a.opts.Home, org, in.Store, formatgate.VerifiedEpochs, "")
	if gap != "" && !in.DryRun {
		return opsstores.CompactOut{}, compactFloorErr(gap, raise)
	}
	if in.UndoEpoch != "" {
		out, uerr := a.undoCompaction(ctx, gb, in, place, s)
		if uerr == nil && in.DryRun && gap != "" {
			out.WouldRefuse, out.Raise = gap, raise
		}
		return out, uerr
	}
	before := in.Before
	switch {
	case before != "":
	case s.CompactAfter > 0:
		before = storepush.FormatAge(s.CompactAfter)
	default:
		before = opsstores.DefaultCompactBefore
	}
	age, err := storepush.ParseAge(before)
	if err != nil {
		return opsstores.CompactOut{}, errs.New(errs.InvalidInput, "store compact: --before "+err.Error())
	}
	cutoff := a.opts.Wall().Add(-age)
	if !in.DryRun && place != placePersonal { // a shared store: other clones on this machine first
		if pending := otherClonesUnpushed(ctx, a.opts.Home, gb.Dir()); len(pending) > 0 {
			return opsstores.CompactOut{}, errs.New(errs.Refused, "store compact: another clone of "+in.Store+" on this machine holds unpushed work ("+strings.Join(pending, ", ")+"); compacting now would make it replay onto a rewritten history").
				WithHint("run `lore sync` in the repos that use that clone (or `lore store show` to find it), then compact again")
		}
	}
	res, err := gb.Compact(ctx, git.CompactRequest{Cutoff: cutoff, DryRun: in.DryRun, Squash: s.Squash()})
	if err != nil {
		return opsstores.CompactOut{}, err
	}
	wasDry := in.DryRun
	if res.Nothing {
		in.DryRun = false // nothing to do is an answer, not a plan
	}
	if !in.DryRun && !res.Nothing {
		writeStamp(git.StateDirOf(gb.Dir()), compactStampFile, a.opts.Wall())
		writeStamp(git.StateDirOf(gb.Dir()), pushStampFile, a.opts.Wall())
	}
	out := opsstores.CompactOut{Store: in.Store, DryRun: in.DryRun, Before: cutoff.UTC().Format(time.DateOnly), Nothing: res.Nothing,
		Squashed: res.Squashed, Kept: res.Kept, Rows: res.Rows, FromEpoch: res.FromEpoch, ToEpoch: res.ToEpoch, Backup: res.Backup,
		Archive: res.Archive, Held: res.Held, Layers: res.Layers, LayerNote: res.LayerNote,
		Archived: res.Archived, KeptOpen: res.KeptOpen}
	if wasDry && gap != "" {
		out.WouldRefuse, out.Raise = gap, raise
	}
	if pushes := gb.TakePushes(); len(pushes) > 0 { // the rewrite's push, named in the output
		last := pushes[len(pushes)-1]
		out.Commit, out.Branch = last.Short(), last.Branch
	}
	return out, nil
}

// undoCompaction is `lore store compact --undo-epoch <n>`: the archived
// history of epoch n back as a new epoch, the writes since kept.
func (a *App) undoCompaction(ctx context.Context, gb *git.Backend, in opsstores.CompactIn, place pushPlace, s storepush.Settings) (opsstores.CompactOut, error) {
	n, err := strconv.Atoi(strings.TrimSpace(in.UndoEpoch))
	if err != nil || n < 0 {
		return opsstores.CompactOut{}, errs.New(errs.InvalidInput, "store compact: --undo-epoch "+in.UndoEpoch+" is not an epoch number").
			WithHint("lore store show --store " + in.Store + " names the epoch; pass the one before it")
	}
	if !in.DryRun && place != placePersonal {
		if pending := otherClonesUnpushed(ctx, a.opts.Home, gb.Dir()); len(pending) > 0 {
			return opsstores.CompactOut{}, errs.New(errs.Refused, "store compact: another clone of "+in.Store+" on this machine holds unpushed work ("+strings.Join(pending, ", ")+")").
				WithHint("run `lore sync` in the repos that use that clone, then undo again")
		}
	}
	res, err := gb.UndoEpoch(ctx, git.UndoRequest{Epoch: n, DryRun: in.DryRun, Squash: s.Squash()})
	if err != nil {
		return opsstores.CompactOut{}, err
	}
	if !in.DryRun {
		writeStamp(git.StateDirOf(gb.Dir()), pushStampFile, a.opts.Wall())
	}
	out := opsstores.CompactOut{Store: in.Store, DryRun: in.DryRun, Undo: true, UndoEpoch: n, Kept: res.Kept, FromEpoch: res.FromEpoch, ToEpoch: res.ToEpoch,
		Backup: res.Backup, Archive: res.Archive, Layers: res.Layers, LayerNote: res.LayerNote,
		Archived: res.Archived, KeptOpen: res.KeptOpen}
	if pushes := gb.TakePushes(); len(pushes) > 0 {
		last := pushes[len(pushes)-1]
		out.Commit, out.Branch = last.Short(), last.Branch
	}
	return out, nil
}

// compactFloorGap says why a compaction of an org's store is refused
// while the org's min_lore_version is below the release that verifies
// epochs (formatgate.VerifiedEpochs): a lore older than that takes any
// higher epoch unverified, so it must be read-only on the org's stores
// first (coordinator decision for devco D-1003). raise is the command that
// declares that floor. Both are "" when the floor allows it; a store of no
// org has no floor to raise.
func compactFloorGap(home, org, storeName, feature, flags string) (gap, raise string) {
	if org == "" {
		return "", ""
	}
	f, ok := formatgate.Lookup(feature)
	if !ok {
		return "", ""
	}
	floor := ""
	if cfg, _, err := orgcfg.LoadConfig(home); err == nil && cfg != nil {
		if o := cfg.FindOrg(org); o != nil {
			floor = strings.TrimSpace(o.MinLoreVersion)
		}
	}
	if floor != "" && !formatgate.VersionBelow(floor, f.Since) {
		return "", ""
	}
	have := "not set"
	if floor != "" {
		have = floor
	}
	return "org " + org + "'s min_lore_version is " + have + "; a compaction needs " + f.Since + " or later, so a lore too old to check the rewritten history is read-only on the org's stores instead of taking it unverified",
		"lore org config set --org " + org + " --key min_lore_version --value " + f.Since + " --push --yes, then lore store compact --store " + storeName + flags + " again"
}

// resignAgentCommits is `lore store compact --agent-commits`
// (devco:D-1092): the store's old agent-signed commits signed as their
// people through the verified epoch path (git Backend.ResignAgentCommits),
// so every clone adopts the new history on its next sync. Who may run it
// is compaction's rule (the caller checked: personal, or admin of the
// org); it needs no compact_archive setting (the archive is always kept
// and nothing is squashed), only the org floor at the release that
// verifies a re-signing.
func (a *App) resignAgentCommits(ctx context.Context, gb *git.Backend, in opsstores.CompactIn, place pushPlace, org string, s storepush.Settings) (opsstores.CompactOut, error) {
	gap, raise := compactFloorGap(a.opts.Home, org, in.Store, formatgate.ResignedEpochs, " --agent-commits")
	if gap != "" && !in.DryRun {
		return opsstores.CompactOut{}, compactFloorErr(gap, raise)
	}
	if !in.DryRun && place != placePersonal {
		if pending := otherClonesUnpushed(ctx, a.opts.Home, gb.Dir()); len(pending) > 0 {
			return opsstores.CompactOut{}, errs.New(errs.Refused, "store compact: another clone of "+in.Store+" on this machine holds unpushed work ("+strings.Join(pending, ", ")+"); re-signing now would make it replay onto a rewritten history").
				WithHint("run `lore sync` in the repos that use that clone (or `lore store show` to find it), then run it again")
		}
	}
	res, err := gb.ResignAgentCommits(ctx, git.ResignRequest{DryRun: in.DryRun, Squash: s.Squash()})
	if err != nil {
		return opsstores.CompactOut{}, err
	}
	dry := in.DryRun && !res.Nothing // nothing to do is an answer, not a plan
	out := opsstores.CompactOut{Store: in.Store, AgentCommits: true, DryRun: dry, Nothing: res.Nothing, Rows: res.Rows,
		FromEpoch: res.FromEpoch, ToEpoch: res.ToEpoch, Backup: res.Backup, Archive: res.Archive, Layers: res.Layers, LayerNote: res.LayerNote, Resigned: res.Commits,
		Archived: res.Archived, KeptOpen: res.KeptOpen, Restored: res.Restored}
	for _, r := range res.Refs {
		out.AgentRefs = append(out.AgentRefs, opsstores.AgentRef{Ref: r.Ref, Commits: r.Commits, Agent: r.Agent, Changed: r.Changed})
	}
	for _, r := range res.After {
		out.AgentRefsAfter = append(out.AgentRefsAfter, opsstores.AgentRef{Ref: r.Ref, Commits: r.Commits, Agent: r.Agent})
	}
	if res.Nothing {
		out.FromEpoch, out.ToEpoch = 0, 0
	}
	if in.DryRun && gap != "" {
		out.WouldRefuse, out.Raise = gap, raise
	}
	if !in.DryRun && !res.Nothing {
		writeStamp(git.StateDirOf(gb.Dir()), pushStampFile, a.opts.Wall())
	}
	if pushes := gb.TakePushes(); len(pushes) > 0 {
		last := pushes[len(pushes)-1]
		out.Commit, out.Branch = last.Short(), last.Branch
	}
	return out, nil
}

// compactFloorErr is the real run's refusal for compactFloorGap's answer.
func compactFloorErr(gap, raise string) error {
	return errs.New(errs.Refused, "store compact: "+gap).WithHint(raise)
}

// shortID is a commit id cut to 12 characters ("" stays "").
func shortID(id string) string {
	if len(id) > 12 {
		return id[:12]
	}
	return id
}

// rawSettings is a store's settings as written: the personal: block for
// the personal store, the store's lore-store.yaml for an org's store or a
// stores.yaml store.
func (a *App) rawSettings(gb *git.Backend, place pushPlace) storepush.Raw {
	return a.rawSettingsAt(gb.Dir(), place)
}

// rawSettingsAt is rawSettings for the store clone at dir (its worktree):
// the push settings live in the clone's marker, one per clone, whichever
// folder of it a store names.
func (a *App) rawSettingsAt(dir string, place pushPlace) storepush.Raw {
	if place == placePersonal {
		r, _ := personalPushRaw(a.opts.Home) // unreadable: the defaults
		return r
	}
	m, err := rowfs.ReadMarker(dir)
	if err != nil {
		return storepush.Raw{}
	}
	return m.Push
}

// storeSettings is the effective settings of a store (default on a bad
// value).
func (a *App) storeSettings(gb *git.Backend, place pushPlace) storepush.Settings {
	return a.storeSettingsAt(gb.Dir(), place)
}

// storeSettingsAt is storeSettings for the store clone at dir.
func (a *App) storeSettingsAt(dir string, place pushPlace) storepush.Settings {
	s, err := storepush.FromRaw(a.rawSettingsAt(dir, place))
	if err != nil {
		return storepush.Default()
	}
	return s
}

// PushViews implements opsstores.Pusher: the personal store, every org
// store this repo sees and every .lore/stores.yaml store, when it is a git
// store (doctor and sync status lines). A store that cannot be opened is left out.
func (a *App) PushViews(ctx context.Context) ([]opsstores.PushView, error) {
	var out []opsstores.PushView
	for _, n := range a.pushStoreNames(ctx) {
		v, err := a.StorePush(ctx, n)
		if err != nil {
			continue // the code repo, folder stores: no push mode
		}
		out = append(out, v)
	}
	return out, nil
}

// cloned reports whether this machine already holds a clone of src.
func cloned(home string, src attach.Store) bool {
	dir, _, err := git.CloneDirOf(home, src.URL, src.Branch)
	if err != nil {
		return false
	}
	return exists(filepath.Join(dir, ".git"))
}

// pushStoreNames lists the stores that may have a push mode, once each:
// me, the stores the repo's org brings, and .lore/stores.yaml's.
func (a *App) pushStoreNames(ctx context.Context) []string {
	names := []string{attach.ReservedMe}
	for _, s := range a.orgStoresHere(ctx) {
		names = append(names, string(s.Name))
	}
	if top, err := a.repoTop(ctx); err == nil {
		if cfg, rerr := readStoresFile(top); rerr == nil {
			for _, s := range cfg.Stores {
				names = append(names, string(s.Name))
			}
		}
	}
	seen := map[string]bool{}
	var out []string
	for _, n := range names {
		if !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	return out
}

// autoCompact runs compact=on's compaction at most once a day per store,
// after a push that landed: the personal store, an org store from an org
// admin's machine, or a stores.yaml store of no org from any machine; a
// shared store only when this machine's other clones hold no unpushed work. Failures
// are silent (the next day tries again); a compaction is one note.
func (b *storePush) autoCompact(ctx context.Context) {
	if b.compacted || b.res == nil || b.stateDir == "" {
		return
	}
	b.compacted = true
	s := b.pushSettings()
	gb := gitOf(b.inner)
	if !s.Compact || gb == nil || !s.CompactArchive || !git.CompactV2Enabled() {
		return // compaction runs only with its archive, behind its flag (store growth item 6)
	}
	now := b.res.now()
	if !storepush.AutoCompactDue(readStamp(b.stateDir, compactStampFile), now) {
		return
	}
	if b.name != store.Source(attach.ReservedMe) {
		org := cloneOrg(b.res.home, gb.Dir())
		if gap, _ := compactFloorGap(b.res.home, org, string(b.name), formatgate.VerifiedEpochs, ""); org != "" && (!orgRosterAdmin(ctx, b.res.home, org) || gap != "") {
			return // not an admin, or the org's floor below the release that verifies epochs
		}
		if len(otherClonesUnpushed(ctx, b.res.home, gb.Dir())) > 0 {
			return
		}
	}
	writeStamp(b.stateDir, compactStampFile, now) // once a day, whatever the outcome
	// Inside the person's command, so bounded; a compaction cut short moved
	// nothing (the branch moves only after the remote took the rewrite).
	cctx, cancel := context.WithTimeout(ctx, 2*piggybackTimeout)
	defer cancel()
	res, err := gb.Compact(cctx, git.CompactRequest{Cutoff: s.Cutoff(now), Squash: s.Squash()})
	b.reportPushes()
	if err != nil || res.Nothing {
		return
	}
	_, _ = fmt.Fprintln(b.notes, "lore: store "+string(b.name)+": compacted its history before "+s.Cutoff(now).UTC().Format(time.DateOnly)+
		" into one snapshot ("+strconv.Itoa(res.Squashed)+" commits; every row kept; epoch "+strconv.Itoa(res.ToEpoch)+")")
}

// FlushBatches pushes every batch-mode store that holds unpushed commits
// (one batch commit each), whatever push_every says, each push bounded by
// piggybackTimeout: cmd/lore runs it after the hooks lore already has
// (the agent's session-start hook, the repo's post-commit and pre-push git
// hooks) and as the whole of the agent's session-end hook (under
// SessionEndBudget for every store together). lore runs no daemon or timer; when nothing runs
// lore the batch stays committed locally. Best effort: a store that
// cannot be pushed keeps its commits for `lore sync`.
func (a *App) FlushBatches(ctx context.Context) {
	seen := map[string]bool{}
	for _, name := range a.pushStoreNames(ctx) {
		src, place, _, perr := a.placeOf(ctx, "flush", name)
		if perr != nil {
			continue
		}
		if !cloned(a.opts.Home, src) {
			continue // never clone (go to the network) from a hook: nothing can wait in a clone that does not exist
		}
		key := ""
		if dir, _, derr := git.CloneDirOf(a.opts.Home, src.URL, src.Branch); derr == nil {
			key = dir + "\x00" + strconv.Itoa(int(place))
			if a.flushSkips(dir, src.Branch, place, seen[key]) {
				continue
			}
		}
		gb, done, oerr := a.openGitStore(ctx, src)
		if oerr != nil {
			continue // another folder of the same clone may still open
		}
		if key != "" {
			seen[key] = true // one flush per clone: its folders share the branch it pushes
		}
		if a.storeSettings(gb, place).Push != storepush.ModeBatch {
			done()
			continue
		}
		if n, uerr := gb.Unpushed(ctx); uerr != nil || n == 0 {
			done()
			continue
		}
		if oerr != nil {
			continue
		}
		pctx, cancel := context.WithTimeout(ctx, piggybackTimeout) // never hold the hook up
		rep, serr := gb.SyncWith(pctx, git.SyncOptions{Squash: a.storeSettings(gb, place).Squash()})
		cancel()
		printPushes(a.pushNotes(), name, gb.TakePushes())
		if serr == nil && !rep.Offline && len(rep.Refused) == 0 {
			writeStamp(git.StateDirOf(gb.Dir()), pushStampFile, a.opts.Wall())
		}
		done()
	}
}

// flushSkips reports, from files alone (no store open, no git process),
// that FlushBatches has nothing to do for the store clone at dir: the
// clone was flushed already in this run (flushed: every folder of one
// clone is one push), it is not in batch mode (its push settings live in
// the clone's marker), or its branch is at its remote-tracking tip. The
// post-commit and pre-push hooks run FlushBatches after every commit and
// push; it opened every attached folder in full to learn this, ~125 git
// processes on a store of 22 folders when git itself reads (devco:D-1113,
// bug hunt H-377).
func (a *App) flushSkips(dir, branch string, place pushPlace, flushed bool) bool {
	if flushed || a.storeSettingsAt(dir, place).Push != storepush.ModeBatch {
		return true
	}
	return git.NothingToPushFromFiles(dir, branch)
}

// SessionEndBudget bounds the whole session-end hook (`lore agent end`,
// cmd/lore sessionend.go): every store's push together gets the piggyback
// limit one push gets, so closing a session never waits longer.
const SessionEndBudget = piggybackTimeout

// pushModeLine is one store's line in `lore doctor` and `lore sync status`.
// waits is what the store's push waits for ("" none): sync refuses until
// that is settled, so the line names it instead (I-1).
func pushModeLine(v opsstores.PushView, waits string) string {
	s := "store " + v.Store + ": " + v.Summary
	if v.Unpushed > 0 {
		age := ""
		if v.WaitingFor != "" {
			age = ", the oldest " + v.WaitingFor + " old"
		}
		next := "`lore sync` pushes them"
		if waits != "" {
			next = waits
		}
		s += " (" + strconv.Itoa(v.Unpushed) + " local commit(s) waiting" + age + "; " + next + ")"
	}
	if v.Problem != "" {
		s += "; problem: " + v.Problem + " (pushing as now)"
	}
	return s
}

// doctorPushModes adds each store's push mode to `lore doctor`: a note, or
// a warning when a setting does not read. waits is what each store's
// push waits for (doctorStoreConflicts).
func (a *App) doctorPushModes(ctx context.Context, warn, note func(string), waits map[string]string) {
	views, err := a.PushViews(ctx)
	if err != nil {
		return
	}
	pushModeNotes(views, warn, note, waits)
}

// pushModeNotes is doctorPushModes over views already read.
func pushModeNotes(views []opsstores.PushView, warn, note func(string), waits map[string]string) {
	for _, v := range views {
		if v.Folder {
			continue // a folder store has no push mode: its line read "store me: " and nothing after (devco J-12)
		}
		w := waits[v.Store]
		switch {
		case v.Problem != "":
			warn(pushModeLine(v, w))
		case v.Stale && w == "":
			warn(pushModeLine(v, w) + "; nothing has pushed it for over a day: run `lore sync`")
		default:
			note(pushModeLine(v, w)) // a conflict's warning is doctorStoreConflicts'
		}
	}
}

// StoreClone implements opsstores.StoreCloneFinder (store show --store
// <name>, devco D-571): this machine's clone view of the store name
// resolves to, matched by store key (an ssh alias spelling is the same
// store); found is false when the store is not one of the clones store
// show lists.
func (a *App) StoreClone(ctx context.Context, name string) (opsstores.CloneView, bool) {
	src, err := a.findStore(ctx, "store show", name)
	if err != nil {
		return opsstores.CloneView{}, false
	}
	want, ok := storeKey(src.URL)
	if !ok || a.opts.Local.Clones == nil {
		return opsstores.CloneView{}, false
	}
	all, err := a.opts.Local.Clones.ShowClones(ctx, opsstores.ShowIn{})
	if err != nil {
		return opsstores.CloneView{}, false
	}
	for _, v := range all.Stores {
		if k, ok := storeKey(v.URL); ok && k == want {
			return v, true
		}
	}
	return opsstores.CloneView{}, false
}

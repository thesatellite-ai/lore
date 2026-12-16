package host

// live_land.go — landing (LORE_TEAM_SPEC F5) for cmd/lore, ported from
// saas/cmd/cli live_land.go: finished rows and max-age copies are written
// to the default branch's .lore/data by a commit built on the fetched
// branch and pushed as <sha>:refs/heads/<branch>; rows the branch holds
// leave live. It runs from `lore sync` and `lore land` (live_sync.go).
//
// The landing commit gets the F16 leak check (LiveConfig.LeakCheck,
// P3-MODEB-5): it never passes a git hook.

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/thesatellite-ai/lore/adapters/gitref"
	"github.com/thesatellite-ai/lore/adapters/live"
	"github.com/thesatellite-ai/lore/logic/canonjson"
	"github.com/thesatellite-ai/lore/schema"
	"github.com/thesatellite-ai/lore/wire"
)

// statusField is the column holding a row's lifecycle state.
const statusField = "status"

// Handoff end states (schema has no constants for them yet).
const (
	handoffAccepted = "accepted"
	handoffDeclined = "declined"
)

// liveFinishedStatuses: per kind, the statuses that count as finished
// (rule 6a). A kind not listed has no lifecycle and is finished on every
// write (TEAM-027): each live write lands a copy at once.
var liveFinishedStatuses = map[string]map[string]bool{
	schema.TableTasks:     {schema.TaskStatusDone: true, schema.TaskStatusCancelled: true},
	schema.TableMissions:  {schema.MissionStatusDone: true, schema.MissionStatusCancelled: true},
	schema.TableDecisions: {schema.DecisionStatusSuperseded: true, schema.DecisionStatusDeprecated: true},
	schema.TableHandoffs:  {handoffAccepted: true, handoffDeclined: true},
}

// liveFinished applies liveFinishedStatuses to a row body.
func liveFinished(table string, body canonjson.Object) bool {
	states, hasLifecycle := liveFinishedStatuses[table]
	if !hasLifecycle {
		return true
	}
	return states[body.Str(statusField)]
}

// _purged.json keys (rowfs purged.go: {"_v": 1, "ids": [sorted ids]}).
const (
	purgedKeyIDs     = "ids"
	purgedKeyVersion = "_v"
	purgedFormatV1   = 1
)

// purgedIDs decodes a _purged.json. A file that does not decode, has no
// readable "_v" (or a newer one than this lore writes), or whose "ids" is
// not a list is an error, never an empty set (purged rows would come back;
// P3-LIVE-2, v0.1.17 lsync.PurgedIDs); non-string entries name no row and
// are skipped.
func purgedIDs(b []byte) (canonjson.Object, []string, error) {
	doc, err := canonjson.Decode(b, canonjson.DefaultMaxDepth)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", purgedFileName, err)
	}
	if err = purgedVersionOK(doc); err != nil {
		return nil, nil, err
	}
	raw, has := doc[purgedKeyIDs]
	if !has {
		return doc, nil, nil
	}
	list, ok := raw.AsArray()
	if !ok {
		return nil, nil, fmt.Errorf("%s: %q is not a list of ids", purgedFileName, purgedKeyIDs)
	}
	out := make([]string, 0, len(list))
	for _, v := range list {
		if id, ok := v.AsString(); ok {
			out = append(out, id)
		}
	}
	return doc, out, nil
}

// purgedVersionOK checks a _purged.json's "_v": present, an integer, at
// least 1 and not above purgedFormatV1 (a newer file may hold ids in a
// shape this lore cannot read; reading it as fewer ids would resurrect).
func purgedVersionOK(doc canonjson.Object) error {
	raw, has := doc[purgedKeyVersion]
	if !has {
		return fmt.Errorf("%s: missing %q", purgedFileName, purgedKeyVersion)
	}
	num, ok := raw.AsNumber()
	if !ok {
		return fmt.Errorf("%s: %q is not a number", purgedFileName, purgedKeyVersion)
	}
	n, err := strconv.Atoi(num)
	if err != nil || n < 1 {
		return fmt.Errorf("%s: bad %q %s", purgedFileName, purgedKeyVersion, num)
	}
	if n > purgedFormatV1 {
		return fmt.Errorf("%s: %q is %d, this lore understands %d: upgrade lore", purgedFileName, purgedKeyVersion, n, purgedFormatV1)
	}
	return nil
}

// addPurged is live.Layout.AddPurged: existing (nil when absent) plus ids,
// sorted, other keys a newer writer added kept.
func addPurged(existing []byte, add []string) ([]byte, error) {
	doc := canonjson.Object{}
	set := map[string]bool{}
	if len(existing) > 0 {
		d, have, err := purgedIDs(existing)
		if err != nil {
			return nil, err
		}
		doc = d
		for _, id := range have {
			set[id] = true
		}
	}
	for _, id := range add {
		set[id] = true
	}
	list := make([]string, 0, len(set))
	for id := range set {
		list = append(list, id)
	}
	sort.Strings(list)
	arr := make([]canonjson.Value, len(list))
	for i, id := range list {
		arr[i] = canonjson.String(id)
	}
	doc[purgedKeyIDs] = canonjson.Array(arr...)
	doc[purgedKeyVersion] = canonjson.Number(strconv.Itoa(purgedFormatV1))
	return canonjson.Encode(doc)
}

// liveLayout is lore's branch layout of a live folder (§3.6).
var liveLayout = live.Layout{DataPath: mainDataPath, AddPurged: addPurged}

// layout is liveLayout with this binary's version, so a landing or a
// ride-along into a folder whose branch _meta.json this lore may not
// write is refused E_OLD_LORE (FORMAT_EVOLUTION rule 2, OV48).
func (s *liveSession) layout() live.Layout {
	l := liveLayout
	l.BinaryVersion = s.h.cfg.Version
	return l
}

// mainPurged reads the ids in ref's _purged.json for folder (an absent ref
// or file is an empty set; anything unreadable is an error).
func (s *liveSession) mainPurged(ctx context.Context, ref, folder string) (map[string]bool, error) {
	p := mainDataPath(folder, purgedFileName)
	set := map[string]bool{}
	b, ok, err := s.repo.ReadFile(ctx, ref, p)
	if errors.Is(err, gitref.ErrNotFound) {
		return set, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s:%s: %w", ref, p, err)
	}
	if !ok {
		return set, nil
	}
	_, list, err := purgedIDs(b)
	if err != nil {
		return nil, fmt.Errorf("%s:%s: %w", ref, p, err)
	}
	for _, id := range list {
		set[id] = true
	}
	return set, nil
}

// landPlanRow is one live row's landing decision.
type landPlanRow struct {
	Key      live.RowKey
	File     live.File
	Decision live.LandDecision
	Leave    bool
}

// landSelect picks the rows `lore land` names; nil = an automatic pass.
type landSelect func(k live.RowKey, f live.File) bool

// fieldMission is the mission reference of a task body.
const fieldMission = "mission_id"

// landSelector is `lore land`'s row filter: an id, a kind (tasks or task),
// a mission (the mission row and its tasks).
func landSelector(id, kind, mission string) landSelect {
	table := kind
	if t, ok := tableOfNoun(kind); ok {
		table = t
	} else if kind != "" && !strings.HasSuffix(kind, "s") {
		table = kind + "s"
	}
	return func(k live.RowKey, f live.File) bool {
		if id != "" && k.ID != id {
			return false
		}
		if table != "" && k.Table != table {
			return false
		}
		if mission != "" && k.ID != mission && f.Body.Str(fieldMission) != mission {
			return false
		}
		return true
	}
}

// plan decides, for every live row of folder, whether it leaves live and
// whether it lands (F5 Confirm + ShouldLand). With named, only the rows it
// picks are planned, and they land now (a named row is never left).
func (s *liveSession) plan(ctx context.Context, folder string, named landSelect) ([]landPlanRow, error) {
	_, tree, err := s.ref.LocalTree(ctx)
	if err != nil {
		return nil, err
	}
	rows, _ := tree.Rows(folder)
	mainRef := "refs/remotes/" + s.ref.RemoteName + "/" + s.defaultBranch(ctx)
	purged, err := s.mainPurged(ctx, mainRef, folder)
	if err != nil {
		return nil, fmt.Errorf("main's purge list: %w; nothing was landed", err)
	}
	now := s.clk.Now()
	keys := make([]live.RowKey, 0, len(rows))
	for k := range rows {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i].String() < keys[j].String() })
	out := make([]landPlanRow, 0, len(keys))
	for _, k := range keys {
		f := rows[k]
		finished := f.Deleted() || liveFinished(k.Table, f.Body)
		mainBody, ok, rerr := s.repo.ReadFile(ctx, mainRef, mainDataPath(folder, k.Table+"/"+k.ID+".json"))
		if rerr != nil || !ok {
			mainBody = nil
		}
		isNamed := named != nil && named(k, f)
		if named != nil && !isNamed {
			continue // rows outside `lore land`'s filter are not shown or touched
		}
		p := landPlanRow{Key: k, File: f}
		p.Leave = !isNamed && live.Confirm(live.ConfirmInputs{File: f, Finished: finished, Now: now, MaxAge: s.cfg.MaxAge, MainBody: mainBody, MainPurged: purged[k.ID]})
		p.Decision = live.ShouldLand(live.LandInputs{File: f, Finished: finished, Named: isNamed, Now: now, MaxAge: s.cfg.MaxAge, MainBody: mainBody, MainPurged: purged[k.ID]})
		out = append(out, p)
	}
	return out, nil
}

// landOutcome is what one landing pass did.
type landOutcome struct {
	Branch string
	// OffDefault: this checkout's HEAD is not on Branch, so the default-
	// branch read-through (live_landed.go) does not cover the rows that
	// land or leave live; Checkout is HEAD's branch ("" when detached).
	OffDefault bool
	Checkout   string
	Landed     int
	Copied     int
	Left       int
	Status     live.LandStatus
	Commit     string
	Detail     string
	// Conflicts are named rows that cannot land (conflict markers).
	Conflicts []string
	// WaitPush counts finished rows the local Branch already holds in a
	// commit not pushed yet (the pre-push hook's land commit, E_PUSH_AGAIN):
	// they wait for the person's git push of WaitCommit instead of landing
	// a second copy straight onto the remote (devco O-11).
	WaitPush   int
	WaitCommit string
	// Remote is the remote WaitCommit's push goes to (landLines' hint).
	Remote string
	// PRBranch is the branch a landing went to or waits in (Status
	// LandBranch / LandBranchHeld), PRRows its rows, PRStep how to open
	// the pull request and PRWhy why it went there (live_landpr.go,
	// devco:D-1046, devco:D-1096).
	PRBranch string
	PRRows   int
	PRStep   string
	PRWhy    string
	// LinkHeld counts the rows a repo linked to a store folder kept off
	// its branch instead of landing them, LinkMove the command that moves
	// them to the folder (live_linkheld.go, devco:D-1095).
	LinkHeld int
	LinkMove string
}

// liveNoteProtected records that the branch refused a direct landing.
const liveNoteProtected = "land-protected"

// landPass runs one landing pass for folder: rows the branch already holds
// leave live (only when leave is set), finished and named rows land, open
// rows at max age are copied.
func (s *liveSession) landPass(ctx context.Context, folder string, named landSelect, leave bool) (landOutcome, error) {
	var out landOutcome
	if s.blocked != nil {
		return out, s.blocked
	}
	// D13: a landing writes rows onto the default branch; a project on
	// lore 0.1.17's format gets none until lore migrate run, and one whose
	// _meta.json cannot be read gets none until it is fixed
	if err := wire.ProjectWriteRefusal(s.top); err != nil {
		return out, err
	}
	out.Branch = s.defaultBranch(ctx)
	out.Checkout, out.OffDefault = s.checkoutBranch(ctx, out.Branch)
	plan, err := s.plan(ctx, folder, named)
	if err != nil {
		return out, err
	}
	removeIf := map[live.RowKey][]byte{}
	var items []live.LandItem
	for _, p := range plan {
		if p.Leave && leave {
			if b, err := p.File.Encode(); err == nil {
				removeIf[p.Key] = b
			}
			continue
		}
		switch p.Decision.Action {
		case live.LandFinal, live.LandCopy:
			items = append(items, live.LandItem{Folder: folder, Key: p.Key, File: p.File, Action: p.Decision.Action})
		case live.LandStay:
			if named != nil && strings.HasPrefix(p.Decision.Reason, "conflict") {
				out.Conflicts = append(out.Conflicts, p.Key.ID)
			}
		}
	}
	// devco:D-1095/D-1097: a linked repo's rows from before the link
	// belong in its store folder and never land on (or are pushed to) the
	// code repo's branch; rows written to the repo since (to_repo) land
	if keep := s.linkFilter(ctx); keep != nil {
		items, out.LinkHeld = splitLinkHeld(items, keep)
		if out.LinkHeld > 0 {
			_, out.LinkMove = s.linkHeld(ctx)
		}
	}
	items = withoutLoneSupporting(items)
	items, out.WaitPush, out.WaitCommit = s.heldByLocalBranch(ctx, out.Branch, items)
	out.Remote = s.ref.RemoteName
	exact := map[live.RowKey]live.File{}
	// Rows the branch already holds leave live before the landing push, so
	// a push that carries the live ref (landLive) takes their removal too.
	if len(removeIf) > 0 {
		res, err := s.ref.Write(ctx, live.WriteRequest{Folder: folder, RemoveIf: removeIf, BinaryVersion: s.h.cfg.Version})
		if err != nil {
			return out, err
		}
		for _, k := range res.Written {
			if _, left := removeIf[k]; left {
				out.Left++
			}
		}
	}
	if len(items) > 0 {
		// F16: a landing commit never passes a git hook; check it here.
		docs := make(map[live.RowKey]live.File, len(items))
		for _, it := range items {
			docs[it.Key] = it.File
		}
		if err := s.h.leakCheck(ctx, leakWhereLanding, folder, docs); err != nil {
			return out, err
		}
		var local string
		if s.landLive {
			if snap, err := s.ref.Snapshot(ctx); err == nil {
				local = snap.Local
			}
		}
		pr, why := s.landTarget(ctx, out.Branch, len(items))
		res, err := s.ref.Land(ctx, live.LandRequest{Branch: out.Branch, Items: items, Layout: s.layout(), Live: s.landLive, PRBranch: pr})
		s.reportCarried(local, res.Live)
		if err != nil {
			return out, err
		}
		out.Status, out.Commit, out.Detail = res.Status, res.Commit, res.Detail
		switch res.Status {
		case live.LandDone, live.LandNothing:
			_ = s.writeNote(liveNoteProtected, "") // best effort: feeds `lore live doctor` only
			now := s.clk.Now()
			for _, it := range items {
				if it.Action == live.LandCopy {
					f := it.File
					f.Block.LastCopyAt = now.UTC()
					exact[it.Key] = f
					out.Copied++
				} else {
					out.Landed++
				}
			}
		case live.LandProtected:
			_ = s.writeNote(liveNoteProtected, res.Detail) // best effort: feeds `lore live doctor` and the ride-along
			s.ensureRideHooks(ctx)                         // F6: the rows ride on the next code commit
		case live.LandBranch, live.LandBranchHeld:
			// devco:D-1046: the rows stay live until the default branch
			// holds them (the pull request merged), then leave live
			out.PRBranch, out.PRRows, out.PRStep, out.PRWhy = pr, res.Rows, s.prStep(ctx, out.Branch, pr), why
		case live.LandOffline, live.LandNoRemote, live.LandRetriesOut, live.LandRefused:
			// nothing landed: the rows stay live and the next pass retries
		}
	}
	if len(exact) > 0 {
		if _, err := s.ref.Write(ctx, live.WriteRequest{Folder: folder, Exact: exact, BinaryVersion: s.h.cfg.Version}); err != nil {
			return out, err
		}
	}
	return out, nil
}

// heldByLocalBranch splits off the items the local branch already holds
// in commits its remote does not have yet: the land commit lore's pre-push
// hook adds to the person's main before it stops the push (E_PUSH_AGAIN).
// Landing them again would build a second land commit of the same rows on
// the remote's tip, beside the person's unpushed one, and leave local main
// diverged (devco O-11); they go with the person's git push instead. It
// returns the items still to land, how many wait and the local tip they
// wait in. Anything it cannot read lands as before.
func (s *liveSession) heldByLocalBranch(ctx context.Context, branch string, items []live.LandItem) ([]live.LandItem, int, string) {
	if len(items) == 0 || branch == "" || s.ref.RemoteName == "" {
		return items, 0, ""
	}
	local, ok, err := s.repo.ResolveRef(ctx, "refs/heads/"+branch)
	if err != nil || !ok {
		return items, 0, ""
	}
	tracking, ok, err := s.repo.ResolveRef(ctx, "refs/remotes/"+s.ref.RemoteName+"/"+branch)
	if err != nil || !ok || local == tracking {
		return items, 0, ""
	}
	if pushed, aerr := s.repo.IsAncestor(ctx, local, tracking); aerr != nil || pushed {
		return items, 0, "" // nothing of the local branch waits to be pushed
	}
	_, changed, err := live.BuildLanding(ctx, func(p string) ([]byte, bool, error) { return s.repo.ReadFile(ctx, local, p) }, items, s.layout())
	if err != nil {
		return items, 0, ""
	}
	if len(changed) == len(items) {
		return items, 0, ""
	}
	return changed, len(items) - len(changed), local
}

// landsNext is the set of plan rows a landing pass (landPass) would take
// now: the rows to land or copy, minus companion rows with no other row
// to land beside (withoutLoneSupporting). Doctor and `lore sync status`
// count "waiting to land" from it (devco N-14: a lone companion row was
// reported as "1 row(s) waiting to land; the next live write or `lore
// sync` lands them" right after a sync that, by design, did not land it).
// keep is the linked repo's filter (liveSession.linkFilter; nil: none).
func landsNext(plan []landPlanRow, folder string, keep func(live.File) bool) map[live.RowKey]bool {
	var items []live.LandItem
	for _, p := range plan {
		if p.Decision.Action == live.LandFinal || p.Decision.Action == live.LandCopy {
			items = append(items, live.LandItem{Folder: folder, Key: p.Key, File: p.File, Action: p.Decision.Action})
		}
	}
	items, _ = splitLinkHeld(items, keep)
	out := map[live.RowKey]bool{}
	for _, it := range withoutLoneSupporting(items) {
		out[it.Key] = true
	}
	return out
}

// withoutLoneSupporting drops companion rows when no other row lands with
// them: a plain `lore task add` must not move the branch (F2).
func withoutLoneSupporting(items []live.LandItem) []live.LandItem {
	for _, it := range items {
		if !it.File.Block.Companion {
			return items
		}
	}
	return nil
}

// landWaitPushLine is landLines' line for rows that wait in a land commit
// on the local default branch (landOutcome.WaitPush): prefix, count,
// branch, short commit, remote, branch.
const landWaitPushLine = "%s%d finished row(s) wait in your unpushed %s commit %s (lore's pre-push hook added it); not landed again: send it with `git push %s %s`"

// shortSHALen is how much of a commit id output shows.
const shortSHALen = 7

// landLines are the pass's status lines (v0.1.17 printLandOutcome text).
func landLines(out landOutcome) []string {
	branch := out.Branch
	if branch == "" {
		branch = "the default branch"
	}
	var lines []string
	switch out.Status {
	case live.LandDone:
		sha := out.Commit
		if len(sha) > shortSHALen {
			sha = sha[:shortSHALen]
		}
		msg := "landed on " + branch + " (" + sha + ")"
		if out.Copied > 0 {
			msg += fmt.Sprintf("; %d open row(s) copied, they stay live", out.Copied)
		}
		lines = append(lines, liveLogPrefix+msg+"; leaves live once "+branch+" is fetched")
	case live.LandProtected:
		lines = append(lines, liveLogPrefix+branch+" is protected: the rows ride on your next push (lore: land N rows)")
	case live.LandOffline:
		lines = append(lines, liveLogPrefix+"not landed yet (offline); the next command retries")
	case live.LandRetriesOut:
		lines = append(lines, liveLogPrefix+"not landed yet ("+branch+" kept moving); the next command retries")
	case live.LandRefused:
		lines = append(lines, liveLogPrefix+branch+" refused the landing: "+out.Detail)
	case live.LandBranch, live.LandBranchHeld:
		lines = append(lines, prLines(out)...)
	case live.LandNothing, live.LandNoRemote:
	}
	lines = append(lines, linkHeldLine(out, branch)...)
	if out.WaitPush > 0 {
		sha := out.WaitCommit
		if len(sha) > shortSHALen {
			sha = sha[:shortSHALen]
		}
		lines = append(lines, fmt.Sprintf(landWaitPushLine, liveLogPrefix, out.WaitPush, branch, sha, out.Remote, branch))
	}
	if out.Left > 0 {
		lines = append(lines, fmt.Sprintf("%s%d row(s) left live (%s holds them)", liveLogPrefix, out.Left, branch))
	}
	if out.OffDefault && (out.Status == live.LandDone || out.Left > 0) {
		lines = append(lines, offDefaultLine(branch, out.Checkout))
	}
	return lines
}

// offDefaultLine says why rows that landed on the default branch drop out
// of this checkout's lists: landed rows are read from origin/<default> only
// while HEAD is on the default branch (live_landed.go; owner decision
// 2026-11-08 keeps it so), so on any other branch they show after a merge.
func offDefaultLine(branch, checkout string) string {
	here := "on " + checkout
	if checkout == "" {
		here = "on a detached HEAD"
	}
	return liveLogPrefix + "landed on " + branch + "; this checkout is " + here + ", so those rows show here after you merge " + branch
}

// checkoutBranch is HEAD's branch name and whether it differs from the
// default branch (a detached HEAD differs, with name ""). Not a git
// checkout at all, or a default branch lore cannot name: not off.
func (s *liveSession) checkoutBranch(ctx context.Context, defaultBranch string) (string, bool) {
	if defaultBranch == "" {
		return "", false
	}
	head, err := s.repo.Run(ctx, gitref.Invocation{Args: []string{"symbolic-ref", "--quiet", "--short", "HEAD"}})
	if err != nil {
		return "", true
	}
	name := strings.TrimSpace(string(head))
	return name, name != defaultBranch
}

// landPlanPRLine is planLines' first line when the landing goes to the
// pull request branch: rows, base, PR branch, folder, why (landRoute).
const landPlanPRLine = "would land %d row(s) to %s through branch %s, for a pull request (%s/): %s"

// planLines is `lore land --dry-run`'s plan (v0.1.17 printLandPlan text).
func (s *liveSession) planLines(ctx context.Context, folder string, named landSelect) ([]string, error) {
	plan, err := s.plan(ctx, folder, named)
	if err != nil {
		return nil, err
	}
	keep := s.linkFilter(ctx)
	n, held := 0, 0
	for _, p := range plan {
		switch {
		case p.Decision.Action == live.LandStay:
		case keep != nil && !keep(p.File):
			held++ // devco:D-1095: from before the link, stays off the branch
		default:
			n++
		}
	}
	lines := []string{fmt.Sprintf("would land %d row(s) to %s (%s/):", n, s.defaultBranch(ctx), folder)}
	if why := s.landRoute(ctx); why != "" && n > 0 {
		// devco:D-1096: say where the landing really goes
		lines = []string{fmt.Sprintf(landPlanPRLine, n, s.defaultBranch(ctx), LandPRBranch, folder, why)}
	}
	if held > 0 {
		_, move := s.linkHeld(ctx)
		lines = append(lines, fmt.Sprintf(landLinkHeldLine, "", held, s.defaultBranch(ctx), move))
	}
	for _, p := range plan {
		lines = append(lines, fmt.Sprintf("  %-40s %-5s %s", p.Key.ID, p.Decision.Action, p.Decision.Reason))
	}
	return lines, nil
}

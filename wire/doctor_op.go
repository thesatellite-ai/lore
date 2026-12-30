package wire

// The core side of `lore doctor` (ops/doctor, P3-MISC-8): the five store
// checks of doctor_checks.go, the three of doctor_more.go, the three of
// doctor_machines.go, the three of doctor_local.go and doctor_class.go mapped onto the operation's types, and the
// binary's own lore.db checks from Options.Context.Doctor.

import (
	"context"
	"errors"
	"strings"
	"sync"

	"github.com/thesatellite-ai/lore/adapters/lorehome"
	"github.com/thesatellite-ai/lore/engine"
	"github.com/thesatellite-ai/lore/model/errs"
	opsdoctor "github.com/thesatellite-ai/lore/ops/doctor"
)

// DoctorHost is Options.Context.Doctor (opsdoctor.Env); ok is false in a
// binary without lore.db.
func (a *App) DoctorHost(_ context.Context) (opsdoctor.Host, bool) {
	return a.opts.Context.Doctor, a.opts.Context.Doctor != nil
}

// MovedLoreHome is the lore home when LORE_HOME set it, else "" (doctor
// prints it then, so a person running two builds sees which home it read).
func (a *App) MovedLoreHome() string {
	if a.opts.HomeSource == lorehome.FromEnv {
		return a.opts.Home
	}
	return ""
}

// BinaryVersion is Options.Version (opsdoctor.Env).
func (a *App) BinaryVersion() string { return a.opts.Version }

// DoctorChecks runs the core's store checks in their fixed order
// (opsdoctor.Env); fix applies the task-lead write-back.
func (a *App) DoctorChecks(ctx context.Context, fix bool) []opsdoctor.CheckRun {
	checks := []struct {
		name DoctorCheck
		run  func(context.Context) ([]DoctorFinding, error)
	}{
		{DoctorCheckTaskLead, func(c context.Context) ([]DoctorFinding, error) { return a.DoctorTaskLeads(c, fix) }},
		{DoctorCheckTriageOwner, a.DoctorTriageOwner},
		{DoctorCheckStoreLock, a.DoctorStoreLocks},
		{DoctorCheckClockSkew, a.DoctorClockSkew}, // doctor_clockskew.go (devco:U-3)
		{DoctorCheckEditAfterPurge, a.DoctorEditsAfterPurge},
		{DoctorCheckInternalOff, a.DoctorInternalOff},
		{DoctorCheckResurrected, a.DoctorResurrected},
		{DoctorCheckCache, a.DoctorCaches},
		{DoctorCheckSearchIndex, func(c context.Context) ([]DoctorFinding, error) { return a.DoctorSearchIndex(c, fix) }}, // doctor_searchindex.go (devco D-920)
		{DoctorCheckRemovedEnv, a.DoctorRemovedEnv},
		{DoctorCheckProjectMarker, func(c context.Context) ([]DoctorFinding, error) { return a.DoctorProjectMarker(c, fix) }}, // doctor_projectmeta.go (H-3)
		{DoctorCheckRowBOM, func(c context.Context) ([]DoctorFinding, error) { return a.DoctorRowBOM(c, fix) }},               // doctor_projectmeta.go (I-15)
		{DoctorCheckRowFile, a.DoctorRowFiles},
		{DoctorCheckUntrustedHost, a.DoctorUntrustedHost},
		{DoctorCheckStoreTrust, a.DoctorStoreTrust}, // storetrust.go (devco R-2, R-7, R-9)
		{DoctorCheckTrash, a.DoctorTrash},
		{DoctorCheckBranchLayers, func(c context.Context) ([]DoctorFinding, error) { return a.DoctorBranchLayers(c, fix) }}, // branchlayer_doctor.go (BRANCH_LAYERS 10, 12; devco:D-411 stray caches)
		{DoctorCheckSharedMachine, a.DoctorSharedMachines},
		{DoctorCheckTeamVersions, a.DoctorTeamVersions},
		{DoctorCheckCombinedCache, a.DoctorCombinedCache},
		{DoctorCheckTimeOutbox, a.DoctorTimeOutbox},
		{DoctorCheckPurgedCopies, a.DoctorPurgedCopies},
		{DoctorCheckOldSettings, a.DoctorUnclassifiedSettings},
		{DoctorCheckRepoClass, a.DoctorRepoClass},
		{DoctorCheckWorktreeOrgs, a.DoctorWorktreeOrgs}, // doctor_worktreeorgs.go (public issue #96)
		{DoctorCheckSLA, a.DoctorSLA},
		{DoctorCheckReminders, a.DoctorReminders},
		{DoctorCheckLostMerge, a.DoctorLostMerges},                                                                              // doctor_lostmerge.go (devco O-12)                                                                               // doctor_reminders.go (D-148)
		{DoctorCheckProjects, a.DoctorProjects},                                                                                 // doctor_projects.go
		{DoctorCheckDuplicateRepos, func(c context.Context) ([]DoctorFinding, error) { return a.DoctorDuplicateRepos(c, fix) }}, // doctor_duprepos.go (B2-7)
		{DoctorCheckKindRoute, a.DoctorKindRoutes},                                                                              // doctor_kindroutes.go (G-META-9)
		{DoctorCheckLinkedRootRows, a.DoctorLinkedRootRows},                                                                     // doctor_linkedrootrows.go (devco:D-1090)
		{DoctorCheckIdentityContacts, a.DoctorIdentityContacts},                                                                 // doctor_identity.go (TEAM_PROFILES 6.4)
		{DoctorCheckStoreClone, a.DoctorStoreClones},                                                                            // doctor_clones.go
		{DoctorCheckRemovedFolder, a.DoctorRemovedFolders},                                                                      // doctor_removedfolder.go
		{DoctorCheckStoreReadme, a.DoctorStoreReadmes},                                                                          // doctor_storereadme.go
		{DoctorCheckStoreFiles, a.DoctorStoreFiles},                                                                             // doctor_storefiles.go
		{DoctorCheckStoreIdentity, func(c context.Context) ([]DoctorFinding, error) { return a.DoctorStoreIdentities(c, fix) }}, // doctor_storeidentity.go
		{DoctorCheckAgentCommits, a.DoctorAgentCommits},                                                                         // doctor_agentcommits.go (devco:D-983)
		{DoctorCheckConfigStyle, func(c context.Context) ([]DoctorFinding, error) { return a.DoctorConfigStyle(c, fix) }},       // doctor_configstyle.go
		{DoctorCheckActorRoster, func(c context.Context) ([]DoctorFinding, error) { return a.DoctorActorRoster(c, fix) }},       // doctor_roster.go
		{DoctorCheckAuthorActor, func(c context.Context) ([]DoctorFinding, error) { return a.DoctorAuthorActors(c, fix) }},      // doctor_authoractor.go (devco:D-1057)
		{DoctorCheckActorCopies, a.DoctorActorCopies},                                                                           // doctor_actorcopies.go (SOURCE_OF_TRUTH rows 2-3)
		{DoctorCheckDuplicateActors, a.DoctorDuplicateActors},                                                                   // doctor_dupactors.go
		{DoctorCheckSharedKeys, func(c context.Context) ([]DoctorFinding, error) { return a.DoctorSharedKeys(c, fix) }},         // actor_merge.go
		{DoctorCheckPendingInvites, a.DoctorPendingInvites},                                                                     // doctor_invites.go
		{DoctorCheckHeldChanges, a.DoctorHeldChanges},                                                                           // rosterhold.go
		{DoctorCheckOrgAdmin, func(c context.Context) ([]DoctorFinding, error) { return a.DoctorOrgAdmin(c, fix) }},             // doctor_orgadmin.go
		{DoctorCheckEmptyRef, func(c context.Context) ([]DoctorFinding, error) { return a.DoctorEmptyRefs(c, fix) }},            // doctor_emptyref.go
		{DoctorCheckIdentitySource, a.DoctorIdentitySource},                                                                     // doctor_identitysource.go (SOURCE_OF_TRUTH row 1)
		{DoctorCheckRenderedCopy, a.DoctorRenderedCopies},                                                                       // doctor_render.go (SOURCE_OF_TRUTH rows 10-12)
		{DoctorCheckSkillCopy, func(c context.Context) ([]DoctorFinding, error) { return a.DoctorSkillCopies(c, fix) }},         // doctor_skillcopies.go (SOURCE_OF_TRUTH row 13)
		{DoctorCheckStoreAccess, a.storeAccess(fix)},                                                                            // doctor_storeaccess.go (brief 3.7)
		{DoctorCheckStoreAddress, a.DoctorStoreAddresses},                                                                       // storeaddr.go (SOURCE_OF_TRUTH row 7)
		{DoctorCheckOrgSource, a.DoctorOrgSources},                                                                              // orgsource.go (SOURCE_OF_TRUTH row 9)
		{DoctorCheckRowFormat, a.DoctorRowFormat},                                                                               // doctor_rowformat.go
		{DoctorCheckOldDBEdits, a.DoctorOldDBEdits},                                                                             // v017edits.go
		{DoctorCheckHomeLeftovers, a.DoctorHomeLeftovers},                                                                       // hometidy.go
		{DoctorCheckCacheSize, a.DoctorCacheSize},                                                                               // cache_prune.go (public issue #178)
		{DoctorCheckOldRepoCache, func(c context.Context) ([]DoctorFinding, error) { return a.DoctorOldRepoCache(c, fix) }},     // doctor_oldrepocache.go (owner item 16)
		{DoctorCheckOldClones, a.DoctorOldClones},                                                                               // doctor_oldclones.go (plain files 1.6)
		{DoctorCheckStoreMaintenance, a.DoctorStoreMaintenance},                                                                 // storemaint.go (devco:D-996)
	}
	// A repo linked to a store folder by its remote opens without making
	// anything (its rows live in the folder), so the store checks run
	// there: doctor --fix in the client repo repairs the folder's rows
	// (owner report 2026-11-12). Its "holds no lore data" note comes from
	// the repo class check. Only a repo neither set up nor linked stops at
	// one note.
	if NoCreate(ctx) && a.gitRepoWithoutLore(ctx) && linkedByRemote(ctx, a.opts) == "" { // doctor_nocreate.go
		line, level := doctorNoProjectNote, opsdoctor.LevelNote
		if top := gitTopLevel(ctx, a.projectDir()); top != "" {
			var e *errs.Error
			if be := beforeLoreErr(ctx, top); be != nil && errors.As(be, &e) {
				line = e.Message + " (" + e.Hint + ")" // D-8/D-10: not "lore init"
			} else if c := a.clientRepo(ctx); c.Org != "" {
				line = doctorNoProjectPrefix + " (" + clientRepoHint(c) + ")" // I-13: not "lore init"
			}
			if loreDeletedHere(ctx, top) {
				level = opsdoctor.LevelError // H-1: every row file is gone, never "HEALTHY"
			}
		}
		runs := []opsdoctor.CheckRun{{Check: string(DoctorCheckRepoClass), Findings: []opsdoctor.Finding{{Check: string(DoctorCheckRepoClass), Level: level, Line: line}}}}
		if fs := a.unknownLinkFindings(ctx); len(fs) > 0 {
			// devco:D-860: a repo linked by its remote, offline past
			// link_index.max_age, is "not linked" here; the link that
			// dropped out is named, never "lore init sets one up"
			runs[0].Findings[0].Line = doctorUnknownLinkNote
			run := opsdoctor.CheckRun{Check: string(DoctorCheckStoreAccess)}
			for _, f := range fs {
				run.Findings = append(run.Findings, opsdoctor.Finding{Check: string(f.Check), Level: doctorLevel(f.Level), Line: f.Line()})
			}
			runs = append(runs, run)
		}
		// devco:D-858: the setup's stores are still checked for changes
		// every reader holds back (rosterhold.go), so a hold is named by
		// doctor in every folder, not only in sync
		// devco:D-1087: a store lore stopped reading for this person is
		// named in every folder too, with the fix
		return append(append(runs, a.setupDoctorRuns(ctx)...), a.droppedDoctorRuns()...)
	}
	// Outside any git work tree there is no repo store to open: a check
	// that needs it is skipped (one note below), not counted as a check
	// that could not run, while the machine-wide checks (caches, env,
	// machines) still report.
	outside := gitTopLevel(ctx, a.projectDir()) == ""
	skipped := false
	out := make([]opsdoctor.CheckRun, 0, len(checks)+1)
	// The checks share one read of each store (engine.WithReadSnapshot):
	// most list tables, and each List used to read the whole store again
	// (item 41). The engine's own writes drop what they change; a check
	// that fixed something (or failed part way) may have changed files
	// around the engine, so the next check starts a new snapshot.
	//
	// A plain doctor run shares the snapshot its base checks already filled
	// (ops/doctor runRepo makes one per pass, D-739): before, the base and
	// the checks each read and decoded the whole store, twice per run on a
	// 2,400-task project. A fixing run starts its own, as its writes need.
	shared := engine.WithReadSnapshot(ctx)
	if !fix {
		shared = withTeamVersionsMemo(engine.EnsureReadSnapshot(ctx))
	}
	type ran struct {
		found []DoctorFinding
		err   error
	}
	var results []ran
	if !fix {
		// A check that fixes nothing only reads, so they run at once over
		// the shared snapshot (B1-23: one after another they took ~5 s of
		// lore doctor in a 5,000-row repo); their order is kept below.
		if _, err := a.state(ctx); err == nil { // open once, before the checks race to it
			results = make([]ran, len(checks))
			var wg sync.WaitGroup
			for i, c := range checks {
				wg.Add(1)
				go func() {
					defer wg.Done()
					found, err := c.run(shared)
					results[i] = ran{found: found, err: err}
				}()
			}
			wg.Wait()
		}
	}
	for i, c := range checks {
		var found []DoctorFinding
		var err error
		if results != nil {
			found, err = results[i].found, results[i].err
		} else {
			found, err = c.run(shared)
		}
		if fix && (err != nil || anyFixed(found)) {
			shared = engine.WithReadSnapshot(ctx)
		}
		if outside && errs.Has(err, errs.NotAStore) {
			skipped = true
			continue
		}
		run := opsdoctor.CheckRun{Check: string(c.name), Err: err}
		for _, f := range found {
			run.Findings = append(run.Findings, opsdoctor.Finding{Check: string(f.Check), Level: doctorLevel(f.Level), Fixed: f.Fixed, Line: f.Line(), Fix: f.Fix})
		}
		out = append(out, run)
	}
	if skipped {
		// devco:D-858, as above: outside a git repo the folder opens at
		// most the personal store, so the setup's stores are read too
		out = withSetupHeld(out, a.setupDoctorRuns(ctx))
	}
	if skipped {
		note := doctorNoRepoNote
		if gitBareRepo(ctx, a.projectDir()) {
			note = doctorBareRepoNote
		}
		out = append(out, opsdoctor.CheckRun{Check: string(DoctorCheckRepoClass), Findings: []opsdoctor.Finding{{Check: string(DoctorCheckRepoClass), Level: opsdoctor.LevelNote, Line: note}}})
	}
	return out
}

// setupDoctorRuns are the store checks doctor runs over the setup's
// stores where the folder opens no lore project: the changes every reader
// holds back in each store of the setup cloned on this machine
// (setupHeldChanges). Only findings are reported: a store that cannot be
// read is no failure of this folder.
func (a *App) setupDoctorRuns(ctx context.Context) []opsdoctor.CheckRun {
	found := a.heldFindings(ctx, a.setupHeldChanges(ctx))
	if len(found) == 0 {
		return nil
	}
	run := opsdoctor.CheckRun{Check: string(DoctorCheckHeldChanges)}
	for _, f := range found {
		run.Findings = append(run.Findings, opsdoctor.Finding{Check: string(f.Check), Level: doctorLevel(f.Level), Line: f.Line()})
	}
	return []opsdoctor.CheckRun{run}
}

// droppedDoctorRuns is the org-source run naming each store lore
// stopped reading for this person (droppedStoreFindings), nil when none:
// doctor in a folder with no lore project shows it as the full run does.
func (a *App) droppedDoctorRuns() []opsdoctor.CheckRun {
	found := droppedStoreFindings(a.opts.Home)
	if len(found) == 0 {
		return nil
	}
	run := opsdoctor.CheckRun{Check: string(DoctorCheckOrgSource)}
	for _, f := range found {
		run.Findings = append(run.Findings, opsdoctor.Finding{Check: string(f.Check), Level: doctorLevel(f.Level), Line: f.Line()})
	}
	return []opsdoctor.CheckRun{run}
}

// withSetupHeld puts the setup's held-change runs into out: in place of
// a held-change run that found nothing, else after the others; a run
// that already names holds is kept as it is (the same clone is not read
// twice).
func withSetupHeld(out, setup []opsdoctor.CheckRun) []opsdoctor.CheckRun {
	if len(setup) == 0 {
		return out
	}
	for i, r := range out {
		if r.Check != string(DoctorCheckHeldChanges) {
			continue
		}
		if len(r.Findings) > 0 || r.Err != nil {
			return out
		}
		return append(append(out[:i:i], setup...), out[i+1:]...)
	}
	return append(out, setup...)
}

// anyFixed reports whether a check fixed any of its findings.
func anyFixed(found []DoctorFinding) bool {
	for _, f := range found {
		if f.Fixed {
			return true
		}
	}
	return false
}

// doctorNoRepoNote is DoctorChecks' one line when the command's folder is
// in no git repo (instead of every repo store check failing to run).
const doctorNoRepoNote = "not inside a git repo, so the repo store checks were skipped (run lore doctor in a repo to check its project)"

// doctorBareRepoNote is doctorNoRepoNote for a bare repository: it is a
// git repo, so "not inside a git repo" would be wrong; it has no
// checked-out files, so no lore project can live in it.
const doctorBareRepoNote = "in a bare git repository (no checked-out files), so the repo store checks were skipped (run lore doctor in a clone of it)"

// gitBareRepo reports whether dir is a bare repository (or inside one).
func gitBareRepo(ctx context.Context, dir string) bool {
	out, err := gitRun{dir: dir, args: []string{"rev-parse", "--is-bare-repository"}}.output(ctx)
	return err == nil && strings.TrimSpace(string(out)) == "true"
}

// doctorLevel maps a finding level onto the operation's (exhaustive).
func doctorLevel(l DoctorLevel) string {
	switch l {
	case DoctorError:
		return opsdoctor.LevelError
	case DoctorWarning:
		return opsdoctor.LevelWarning
	case DoctorNote:
		return opsdoctor.LevelNote
	}
	return opsdoctor.LevelWarning // an unknown level fails closed: it degrades
}

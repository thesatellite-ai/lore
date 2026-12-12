package wire

// orgsource_dropped.go — the one note when a restricted store stops being
// read (devco D-727). A member taken off a store's team (or a store whose
// audience moved away from them) loses it at the refresh that copies
// lore-org.yaml into their org entry (refreshOrgEntries): the entry stops
// listing it and its clone stays on disk. That happened silently. The
// refresh runs at any command's open as well as after a sync's fetch, so
// the drop is recorded here at the moment it happens and the next
// `lore sync` prints it once:
//
//	refreshOrgEntries ─ store left out for the person ─▶ state/dropped-stores.json
//	lore sync   ─▶ droppedStoreNotes: one line per store not said yet ─▶ marked said
//	lore doctor ─▶ droppedStoreFindings: one note per store still dropped
//
// devco:D-1087 (owner 2026-12-12): the line is the whole story, never a
// passing note: the store, why, and the fix (who to ask, the exact
// command they run, then lore sync), plus the clone left on disk. doctor
// names it until the store is read again or its clone is forgotten; no
// other command repeats it.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/thesatellite-ai/lore/adapters/backend/git"
	"github.com/thesatellite-ai/lore/adapters/orgcfg"
	"github.com/thesatellite-ai/lore/adapters/osrename"
	"github.com/thesatellite-ai/lore/logic/orgconf"
	"github.com/thesatellite-ai/lore/logic/repourl"
	"github.com/thesatellite-ai/lore/logic/storeaddr"
)

// droppedStoresFile is <home>/state/dropped-stores.json.
const droppedStoresFile = "dropped-stores.json"

// droppedStore is one store a refresh stopped reading for this person.
type droppedStore struct {
	Org      string `json:"org"`
	URL      string `json:"url"`
	Branch   string `json:"branch,omitempty"`
	Audience string `json:"audience"`
	// Person is the email the person is known by in the org (the one an
	// admin puts back on the team); "" when unknown.
	Person string `json:"person,omitempty"`
	// Admins is the org's admins when the store was dropped: who to ask.
	Admins []string `json:"admins,omitempty"`
	// HadClone is set when the store's clone was on disk at the drop: once
	// it is gone the person has dealt with it and doctor stops naming it.
	HadClone bool `json:"had_clone,omitempty"`
	// Said is set once a sync printed the line: no later sync repeats it.
	Said bool `json:"said,omitempty"`
}

// droppedStoresPath is the record's file.
func droppedStoresPath(home string) string {
	return filepath.Join(home, "state", droppedStoresFile)
}

// droppedRestricted lists the restricted stores the entry's copy have
// lists that the person's copy mine leaves out while the current file
// full still lists them (for someone else: a team they left, or admins).
// A store taken out of the file altogether is not one: nobody reads it.
func droppedRestricted(org string, have, mine, full orgconf.Shared) []droppedStore {
	var out []droppedStore
	for _, h := range have.Stores {
		if _, kept := listedStore(mine, h.URL); kept {
			continue
		}
		if f, ok := listedStore(full, h.URL); ok && f.Restricted() {
			out = append(out, droppedStore{Org: org, URL: h.URL, Branch: h.Branch, Audience: f.Audience.String()})
		}
	}
	return out
}

// listedStore is the store of sh at url.
func listedStore(sh orgconf.Shared, url string) (orgconf.Store, bool) {
	for _, s := range sh.Stores {
		if storeaddr.Same(s.URL, url) {
			return s, true
		}
	}
	return orgconf.Store{}, false
}

// withDropWho fills each record of ds with the person (identity key
// human:<email>) and the org's admins, so the line names who to ask.
func withDropWho(ds []droppedStore, key string, admins []string) []droppedStore {
	person, _ := strings.CutPrefix(strings.ToLower(strings.TrimSpace(key)), "human:")
	if strings.Contains(person, ":") {
		person = ""
	}
	for i := range ds {
		ds[i].Person, ds[i].Admins = person, admins
	}
	return ds
}

// recordDroppedStores adds ds to the record (a store recorded before is
// replaced: it was read again in between). Best effort: a lost record
// only loses the line, never a row.
func recordDroppedStores(home string, ds []droppedStore) {
	if len(ds) == 0 || home == "" {
		return
	}
	all := readDroppedStores(home)
	for _, d := range ds {
		all = slices.DeleteFunc(all, func(o droppedStore) bool { return o.Org == d.Org && storeaddr.Same(o.URL, d.URL) })
		d.HadClone = droppedCloneDir(home, d) != ""
		all = append(all, d)
	}
	writeDroppedStores(home, all)
}

// writeDroppedStores writes the record (removed when empty). Best effort.
func writeDroppedStores(home string, ds []droppedStore) {
	p := droppedStoresPath(home)
	if len(ds) == 0 {
		_ = os.Remove(p) // best effort: worst case the line shows once more
		return
	}
	b, err := json.MarshalIndent(ds, "", "  ")
	if err != nil {
		return
	}
	if os.MkdirAll(filepath.Dir(p), 0o700) != nil {
		return
	}
	_ = osrename.WriteFile(p, append(b, '\n'), 0o600) // best effort, see above; a temp file of its own (devco:D-1079)
}

// readDroppedStores reads the record; missing or unreadable is empty.
func readDroppedStores(home string) []droppedStore {
	b, err := os.ReadFile(filepath.Clean(droppedStoresPath(home)))
	if err != nil {
		return nil
	}
	var out []droppedStore
	if json.Unmarshal(b, &out) != nil {
		return nil
	}
	return out
}

// liveDroppedStores is the record without the stores that are no longer
// dropped: read again (back in the person's org entry: added to the team,
// made an admin) or dealt with (the clone that was on disk is gone: lore
// store forget). changed reports whether it left any out.
func liveDroppedStores(home string) (live []droppedStore, changed bool) {
	ds := readDroppedStores(home)
	if len(ds) == 0 {
		return nil, false
	}
	cfg, _, err := orgcfg.LoadConfig(home)
	for _, d := range ds {
		if err == nil && cfg != nil && orgEntryLists(cfg, d) {
			continue
		}
		if d.HadClone && droppedCloneDir(home, d) == "" {
			continue
		}
		live = append(live, d)
	}
	return live, len(live) != len(ds)
}

// orgEntryLists reports whether d's org entry in cfg lists d's store.
func orgEntryLists(cfg *orgconf.Config, d droppedStore) bool {
	for i := range cfg.Orgs {
		if cfg.Orgs[i].Name == d.Org {
			_, ok := listedStore(orgconf.SharedOf(&cfg.Orgs[i]), d.URL)
			return ok
		}
	}
	return false
}

// droppedStoreNotes is the sync's one line per dropped store not said
// yet; each is then marked said, so no later sync says it again (doctor
// still names it, droppedStoreFindings).
func droppedStoreNotes(home string) []string {
	live, changed := liveDroppedStores(home)
	var notes []string
	for i := range live {
		if live[i].Said {
			continue
		}
		notes = append(notes, droppedStoreNote(home, live[i]))
		live[i].Said, changed = true, true
	}
	if changed {
		writeDroppedStores(home, live)
	}
	return notes
}

// droppedStoreFindings is doctor's note per store still dropped (devco:
// D-1087): the same line as the sync's, which already holds the fix (no
// Fix field: the line would say the command twice).
func droppedStoreFindings(home string) []DoctorFinding {
	live, _ := liveDroppedStores(home)
	out := make([]DoctorFinding, 0, len(live))
	for _, d := range live {
		out = append(out, DoctorFinding{Check: DoctorCheckOrgSource, Level: DoctorNote, Message: droppedStoreNote(home, d)})
	}
	return out
}

// droppedCloneDir is the store's clone folder when it is on disk, else "".
func droppedCloneDir(home string, d droppedStore) string {
	norm, err := repourl.NormalizeStore(d.URL)
	if err != nil {
		return ""
	}
	dir, _, err := git.CloneDirFor(home, git.Remote{Norm: norm}, d.Branch)
	if err != nil || dir == "" {
		return ""
	}
	if _, err := os.Stat(dir); err != nil {
		return ""
	}
	return dir
}

// droppedStoreNote says what changed, why, how to read the store again
// and what to do with the clone.
func droppedStoreNote(home string, d droppedStore) string {
	aud := orgconf.Audience(d.Audience)
	why := "you are not on it"
	switch {
	case aud == orgconf.AudienceAdmins:
		why = "you are not an admin of " + d.Org
	case aud.Unknown():
		why = "this lore cannot read that audience"
	}
	line := orgconf.Store{URL: d.URL}.ShortName() + ": no longer read: audience " + d.Audience + ", " + why
	if fix := droppedStoreFix(d); fix != "" {
		line += "; to read it again, " + droppedStoreAsk(d) + fix + ", then run lore sync"
	}
	if dir := droppedCloneDir(home, d); dir != "" {
		line += "; the clone at " + dir + " is left as it is: lore store forget --url " + d.URL + " --yes removes it"
	}
	return line
}

// droppedStoreAsk is who runs the fix: an admin of the org (named when
// known), or the person themselves for an upgrade.
func droppedStoreAsk(d droppedStore) string {
	if orgconf.Audience(d.Audience).Unknown() {
		return "run "
	}
	who := ""
	if len(d.Admins) > 0 {
		names := d.Admins
		if len(names) > maxDropAdmins {
			names = names[:maxDropAdmins]
		}
		who = " (" + strings.Join(names, ", ") + ")"
	}
	return "ask an admin of " + d.Org + who + " to run "
}

// maxDropAdmins bounds the admins the line names.
const maxDropAdmins = 3

// droppedStoreFix is the command that brings the store back: the admin
// puts the person on the team or makes them an admin; an audience this
// lore does not know needs the upgrade. "" when the person's email is not
// known (the admin cannot be told whom to add).
func droppedStoreFix(d droppedStore) string {
	aud := orgconf.Audience(d.Audience)
	if aud.Unknown() {
		return unknownAudienceFix
	}
	if d.Person == "" {
		return ""
	}
	if team, ok := aud.Team(); ok {
		return "lore team member add --handle @" + team + " --members " + d.Person + " --yes"
	}
	return "lore member edit --who " + d.Person + " --role admin --yes"
}

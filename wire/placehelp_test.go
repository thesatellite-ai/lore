package wire

// placehelp_test.go — devco:D-1146 (owner decision 17, bug hunt
// H-355): in a repo linked to a store folder every write with no --to goes
// to that folder, settings rows (variables, policies, resource kinds,
// resources, metadata keys, secret rules) included. The --help of a place
// flag said "default repo" while the write already went to the folder, so
// a person reading it chose --to repo, or believed the row was in the code
// repo's pull request. Every place flag whose help names a default place
// says the linked folder comes first.

import (
	"regexp"
	"strings"
	"testing"
	"time"
)

// placeFlags are the flags that name where a row is written or read: the
// place whose default the help states.
var placeFlags = map[string]bool{"to": true, "in": true, "store": true}

// defaultRepo matches a help text that gives the repo as the default
// place: "default repo", "default: repo", "default the repo", "(default:
// this repo's .lore/data)" and the like.
var defaultRepo = regexp.MustCompile(`(?i)\bdefault:?\s+(the\s+|this\s+)?repo\b`)

// placeHelpSaysRepoOnly reports whether a place flag's help gives the repo
// as its default place without naming the linked folder that comes first.
func placeHelpSaysRepoOnly(desc string) bool {
	return defaultRepo.MatchString(desc) && !strings.Contains(desc, "linked")
}

// TestPlaceHelpNamesTheLinkedFolder (devco:D-1146): no --to, --in or
// --store help of any command says the default place is the repo without
// the linked folder; the place a write with no --to takes in a linked repo
// is that folder (OrgResolution.DefaultTarget).
func TestPlaceHelpNamesTheLinkedFolder(t *testing.T) {
	t.Parallel()
	a, err := New(Options{RepoDir: t.TempDir(), Home: t.TempDir(), FlagActor: testEmail, Wall: time.Now})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close() })
	checked := 0
	for _, e := range a.Registry().Entries() {
		for _, f := range e.InputFields() {
			if !placeFlags[f.Flag] {
				continue
			}
			checked++
			if placeHelpSaysRepoOnly(f.Desc) {
				t.Errorf("%s --%s help %q gives the repo as the default place; in a repo linked to a store folder a write with no --%s goes to that folder (say: default: the store folder this repo is linked to, else repo)", e.Spec().Name, f.Flag, f.Desc, f.Flag)
			}
		}
	}
	if checked == 0 {
		t.Fatal("no command has a --to, --in or --store flag: the guard reads nothing")
	}
}

// TestPlaceHelpSaysRepoOnly pins the matcher on the phrasings the help
// used before devco:D-1090 and the one it uses now.
func TestPlaceHelpSaysRepoOnly(t *testing.T) {
	t.Parallel()
	for desc, want := range map[string]bool{
		"where the variable lives (repo, me, <store>, <store>/<folder>; default repo)": true,
		"the place (default: repo)":     true,
		"the place (default this repo)": true,
		"the place (default: the store folder this repo is linked to, else repo)":                                         false,
		"read this store: <org>, <org>/<folder>, repo, or a store's name (default every attached store)":                  false,
		"show this store's copy of the actor (default: the first attached store that has it, the repo first)":             false,
		"where the row is written: a name from .lore/stores.yaml, me, <store>/<folder>, or repo (this repo's .lore/data)": false,
	} {
		if got := placeHelpSaysRepoOnly(desc); got != want {
			t.Errorf("placeHelpSaysRepoOnly(%q) = %v, want %v", desc, got, want)
		}
	}
}

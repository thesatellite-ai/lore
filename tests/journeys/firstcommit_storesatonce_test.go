//go:build journeys && !windows

package journeys

// firstcommit_storesatonce_test.go: a person's first commit check after
// lore's caches and saved store checks went (an upgrade with new store
// rules does the same) checks the whole history of every store the repo reads. It does so side
// by side, and looks at the store clones' files meanwhile: one after the
// other they added up to 3 s on a laptop (public issue #102). The git on
// PATH here holds each history read until the other stores' have begun and
// a clone is being looked at, and says so when that never comes.

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/thesatellite-ai/lore/tests/fakeexec"
)

// meetingGit is a git whose reads of a store's whole history wait for each
// other, and for a look at a clone's files; it writes "alone" when one
// waited in vain.
const meetingGit = `#!/bin/sh
D=$MEET_DIR
case " $* " in
  *" log --reverse --topo-order -c "*)
    : > "$D/log.$$"
    n=0
    until [ "$(ls "$D" | grep -c '^log\.')" -ge 3 ] && [ "$(ls "$D" | grep -c '^status\.')" -ge 1 ]; do
      n=$((n + 1))
      if [ "$n" -ge 200 ]; then : > "$D/alone"; break; fi
      sleep 0.1
    done
    ;;
  *" status --porcelain=v2 -z --branch --untracked-files=all "*)
    : > "$D/status.$$"
    ;;
esac
exec "$LORE_TEAM_REAL_GIT" "$@"
`

func TestJourneyFirstCommitChecksStoresAtOnce(t *testing.T) {
	t.Parallel()
	tt := newTLTeam(t)
	w := tt.w
	lee := tt.person(tlLee)
	client, second := w.Remote("github.com/acme-co/clientco-notes"), w.Remote("github.com/acme-co/widgets-notes")
	shop := w.Remote("github.com/client-co/shop")
	const note = "the harbor warehouse vendor is paid one week late on purpose every quarter"
	tlStartTeam(t, lee, tt.repo[tlLee.Email].Dir, tlLeadSetup, tlOrg, tt.store.SSHURL(), tlLee, []string{tlFolders})
	tt.lore(tlLee, "store", "init", "--name", "clientco", "--url", client.SSHURL(), "--yes").OK(t)
	tt.lore(tlLee, "org", "store", "add", "--org", tlOrg, "--url", client.SSHURL(), "--push", "--yes").OK(t)
	// a second client store: a client store's check has always run beside
	// its org's, so with two stores the order they are read in, which is
	// chance, could hide a check that waits
	tt.lore(tlLee, "store", "init", "--name", "widgets", "--url", second.SSHURL(), "--yes").OK(t)
	tt.lore(tlLee, "org", "store", "add", "--org", tlOrg, "--url", second.SSHURL(), "--push", "--yes").OK(t)
	jPlainRepo(t, lee, shop, filepath.Join(lee.Home, "code", "shop-first"))
	c := lee.Clone(shop, "shop")
	lee.LoreIn(c, "org", "link", "--org", tlOrg, "--project", "shop", "--store", client.SSHURL(), "--yes").OK(t)
	lee.LoreIn(c, "org", "link", "--org", tlOrg, "--project", "shop-two", "--store", second.SSHURL(), "--yes").OK(t)
	lee.LoreIn(c, "memory", "add", "--body", note, "--to", "clientco", "--yes").OK(t)
	lee.LoreIn(c, "sync").OK(t)

	msg := filepath.Join(t.TempDir(), "COMMIT_EDITMSG")
	jWrite(t, msg, "Note: "+note+"\n")
	bin := t.TempDir()
	fakeexec.Write(t, filepath.Join(bin, "git"), meetingGit, 0o700)
	meet := t.TempDir()
	lee.SetEnv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	lee.SetEnv("MEET_DIR", meet)
	if err := os.RemoveAll(filepath.Join(lee.Home, ".lore", "cache")); err != nil {
		t.Fatal(err)
	}
	saved, err := filepath.Glob(filepath.Join(lee.Home, ".lore", "stores", "*", "*", ".git", "lore-authority.gob*"))
	if err != nil || len(saved) < 3 {
		t.Fatalf("saved store checks %v (%v), want one per store", saved, err)
	}
	for _, f := range saved {
		if err := os.Remove(f); err != nil {
			t.Fatal(err)
		}
	}
	r := lee.LoreIn(c, "check", "leaks", "--commit-msg", msg)
	if r.Code == 0 {
		t.Errorf("a commit message holding a store note passed:\n%s", r)
	}
	logs, err := filepath.Glob(filepath.Join(meet, "log.*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(logs) != 3 {
		t.Errorf("%d whole histories read, want each of the 3 stores' once", len(logs))
	}
	if _, err := os.Stat(filepath.Join(meet, "alone")); err == nil {
		t.Error("a store's history was checked, or its clone looked at, only after another's: the first commit waits for each in turn")
	}
}

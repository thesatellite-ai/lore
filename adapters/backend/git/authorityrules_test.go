package git

import (
	"crypto/sha256"
	"encoding/hex"
	"go/scanner"
	"go/token"
	"os"
	"strings"
	"testing"
)

// authorityRuleSources are the files whose code decides a replay's
// verdicts (authorityRules).
var authorityRuleSources = []string{
	"authority.go", "authorityahead.go", "authoritycarry.go", "authorityhold.go", "authorityindex.go", "authorityleft.go", "authoritymerge.go", "authoritymergeread.go", "authorityrole.go",
	"authoritystream.go", "authoritywindow.go",
}

// authorityRulesPin is the digest of authorityRuleSources' code (comments
// left out) for authorityRules. Renew it only together with a bump of
// authorityRules, or for an edit that judges no commit differently.
// Renewed for devco:D-1144 (a dry run's ctx passed to saveAuthority, and
// heldRecheck's mark not written on it): no verdict changed.
// Renewed for v0.1.116 (a merge's bases and row versions are read for many
// merges at once, authoritymergeread.go, and a history is read while its
// roster is waited for, authorityahead.go): no verdict changed.
// Renewed for v0.1.117 (each chunk of a history is read while the one
// before it is decided, and builtTimes takes the commits' dates from the
// replay's own log): no verdict changed.
const authorityRulesPin = "93eacd20a44c93e3c516454768898269e22727ffc13b2771057e2065e9b442fe"

// TestAuthorityRulesArePinned is devco:D-1118 (bug hunt H-274): a saved
// replay is used by every lore of the same authorityRules, upgrades
// included, so a change to the rules must bump it. An edit to the rule
// sources fails here until authorityRules is bumped (or the edit judges
// nothing differently) and the pin renewed.
func TestAuthorityRulesArePinned(t *testing.T) {
	h := sha256.New()
	fset := token.NewFileSet()
	for _, name := range authorityRuleSources {
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		// the token stream, comments left out (a comment judges nothing):
		// the same under every Go version, where gofmt's layout is not
		var sc scanner.Scanner
		sc.Init(fset.AddFile(name, -1, len(src)), src, nil, 0)
		h.Write([]byte(name + "\x00"))
		for {
			_, tok, lit := sc.Scan()
			if tok == token.EOF {
				break
			}
			h.Write([]byte(tok.String() + " " + lit + "\n"))
		}
		if sc.ErrorCount > 0 {
			t.Fatalf("%s does not scan", name)
		}
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != authorityRulesPin {
		t.Fatalf("the authority rule sources changed (authorityRules = %d). If a commit can get another verdict (held, refused, credited, an admin set), bump authorityRules in authoritydisk.go so every saved replay is replayed again; either way set authorityRulesPin to %q", authorityRules, got)
	}
}

// TestSavedReplayOutlivesAnUpgrade is devco:D-1118 (bug hunt H-274): the
// saved replay's stamp names the rules, not the lore executable, so the
// first command after an upgrade reads it instead of replaying the whole
// history (~200 s and ~950 MB at 1M commits).
func TestSavedReplayOutlivesAnUpgrade(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if s := binaryStamp(); s == "" || strings.Contains(s, exe) {
		t.Fatalf("the saved replay's stamp %q names the executable %s: every new lore replays the whole history", s, exe)
	}
}

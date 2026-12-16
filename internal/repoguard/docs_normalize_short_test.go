package repoguard

// devco:D-1111: the docs-index gate step failed once on GitHub with nothing
// wrong: `created res_…a5b0` came out as `created res_…7ab0` while the full
// id on the line before (`wrote …/res_<id>.json`) kept its stand-in. A short
// id printed with its last 4 hex was mapped to its full id only when exactly
// one full id on the transcript ended in those 4 hex; the 4 hex are random,
// so in rare runs a second resource shared them and the short form got a
// stand-in of its own. The head form (`act_055c2238`) has the same shape, and
// more often: a time-first id's first 8 hex are the same for every id made in
// the same minute. The normalisers must give the same text whether or not two
// ids happen to share the printed part.

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestDocsNormaliseShortIDSharedPart(t *testing.T) {
	t.Parallel()
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 is not installed; the docs runners need it and run in the full gate")
	}
	const (
		prod  = "res_019a8f2c11d27c3b9e0f4a5b6c7da5b0" // hub_prod
		other = "res_019a8f2c11d27c3b9e0f4a5b6c7d1234" // hub_stage in the usual world
		clash = "res_019a8f2c11d27c3b9e0f4a5b6c7ea5b0" // hub_stage in the rare world: hub_prod's last 4 hex
	)
	resources := func(stage string) string {
		return "$ lore resource add --kind host --name hub_prod\n" +
			"lore: wrote ~/work/infra/.lore/data/resources/" + prod + ".json\n" +
			"created res_…" + prod[len(prod)-4:] + "  host  repo:host/hub_prod\n" +
			"$ lore resource add --kind host --name hub_stage\n" +
			"lore: wrote ~/work/infra/.lore/data/resources/" + stage + ".json\n" +
			"created res_…" + stage[len(stage)-4:] + "  host  repo:host/hub_stage\n" +
			"$ lore resource check --name hub_prod\n" +
			"lore: wrote ~/work/infra/.lore/data/resources/" + prod + ".json\n" +
			"✓ checked hub_prod now (res_…" + prod[len(prod)-4:] + ")\n"
	}
	const (
		alice = "act_019a8f2c11d27c3b9e0f4a5b6c7d8e9f"
		bob   = "act_019a8f2d33d27c3b9e0f4a5b6c7d8e90" // made a minute later
		bobSo = "act_019a8f2c33d27c3b9e0f4a5b6c7d8e90" // made in the same minute: alice's head
	)
	actors := func(b string) string {
		return "$ lore secret list\n" +
			"holder=" + alice + "\t" + alice[:12] + "\n" +
			"holder=" + b + "\t" + b[:12] + "\n" +
			"holder=" + alice + "\t" + alice[:12] + "\n"
	}
	for _, script := range []string{"tests/docs/normalize.py", "tests/team/docs/normalize.py"} {
		run := func(text string) string {
			p := filepath.Join(t.TempDir(), "t.txt")
			if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
			out, err := exec.Command(py, filepath.Join(repoRoot, script), p).CombinedOutput()
			if err != nil {
				t.Fatalf("%s: %v\n%s", script, err, out)
			}
			got, err := os.ReadFile(p)
			if err != nil {
				t.Fatal(err)
			}
			return string(got)
		}
		if a, b := run(resources(other)), run(resources(clash)); a != b {
			t.Errorf("%s: two resources sharing their last 4 hex changed the transcript:\n%s\n---\n%s", script, a, b)
		}
		if a, b := run(actors(bob)), run(actors(bobSo)); a != b {
			t.Errorf("%s: two actors made in the same minute changed the transcript:\n%s\n---\n%s", script, a, b)
		}
	}
}

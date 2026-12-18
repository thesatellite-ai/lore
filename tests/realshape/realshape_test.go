package realshape

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestPlanMatchesEveryShape: devco:D-1124 (hunt H-386): the plan of every
// measured shape has exactly the shape's commits, rows and big commits on
// a base like the one lore makes (a few commits and rows already there).
func TestPlanMatchesEveryShape(t *testing.T) {
	for _, s := range Shapes() {
		b := Base{Commits: 2*s.Folders + 5, Rows: s.Folders + 3, EpochCommits: 1}
		p, err := MakePlan(s, b)
		if err != nil {
			t.Fatalf("shape %s: %v", s.Label, err)
		}
		commits, rows, biggest := p.Totals()
		if commits+b.Commits+b.EpochCommits != s.Commits || rows+b.Rows != s.Rows || !slices.Equal(biggest, s.Biggest) {
			t.Errorf("shape %s: the plan makes %d commits, %d rows, big commits %v; want %d, %d, %v",
				s.Label, commits+b.Commits+b.EpochCommits, rows+b.Rows, biggest, s.Commits, s.Rows, s.Biggest)
		}
		// no other commit is as big as the smallest big one
		small := slices.Min(s.Biggest)
		agent := 0
		for _, st := range p.Steps {
			if st.Kind != Big && st.Files >= small {
				t.Errorf("shape %s: a %v commit of %d files, as big as a big commit (%d)", s.Label, st.Kind, st.Files, small)
			}
			if st.Agent {
				agent++
			}
		}
		if agent < len(s.Biggest)+1 {
			t.Errorf("shape %s: %d agent-signed commits, want the big ones and some one-row ones", s.Label, agent)
		}
	}
}

// TestPlanRefusesABaseBeyondTheShape: a base that already holds the
// shape's commits or rows cannot be brought to it.
func TestPlanRefusesABaseBeyondTheShape(t *testing.T) {
	if _, err := MakePlan(D, Base{Commits: D.Commits}); err == nil {
		t.Error("a base with every commit of shape D was accepted")
	}
	if _, err := MakePlan(D, Base{Commits: 3, Rows: D.Rows}); err == nil {
		t.Error("a base with every row of shape D was accepted")
	}
	if err := (Shape{Label: "X", Folders: 1, Rows: 10, Commits: 20, Biggest: []int{50}}).Validate(); err == nil {
		t.Error("a shape whose big commit is bigger than its rows was accepted")
	}
}

// TestGeneratedStoreHasEveryShapesCounts builds every shape with git
// alone (seed rows written by hand, no lore) and measures it as the real
// stores were measured: the same counts exactly.
func TestGeneratedStoreHasEveryShapesCounts(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	ctx := context.Background()
	for _, s := range Shapes() {
		t.Run(s.Label, func(t *testing.T) {
			root := t.TempDir()
			env := gitEnv(root)
			clone, remote := filepath.Join(root, "clone"), filepath.Join(root, "remote.git")
			run(t, env, "", "init", "-q", "-b", "main", clone)
			in := Input{Branch: "main", Admin: Person{Name: "Ada Lund", Email: "ada@acme.example"}, Tool: "codex",
				Repos: []string{"github.com/acme-co/app", "github.com/acme-co/web"}, End: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC),
				SeedUpdated: "2026-01-05T09:00:00.000000000Z"}
			for i := range s.Folders {
				f := Folder{Name: fmt.Sprintf("client%02d", i+1), SeedID: fmt.Sprintf("mem_019a0000000070008000%012x", i+1), Table: "memories"}
				f.SeedBody = "seed note of folder " + f.Name
				f.Seed = fmt.Sprintf("{\n  \"id\": %q,\n  \"body\": %q,\n  \"updated_at\": %q\n}\n", f.SeedID, f.SeedBody, in.SeedUpdated)
				write(t, filepath.Join(clone, f.Name, f.Table, f.SeedID+".json"), f.Seed)
				write(t, filepath.Join(clone, f.Name, ".lore-folder.yaml"), "folder: "+f.Name+"\n")
				in.Folders = append(in.Folders, f)
			}
			run(t, env, clone, "add", "-A")
			run(t, env, clone, "commit", "-q", "-m", "seed")
			p, err := MakePlan(s, Base{Commits: 1, Rows: s.Folders})
			if err != nil {
				t.Fatal(err)
			}
			start := time.Now()
			st, err := Import(ctx, clone, env, p, in)
			if err != nil {
				t.Fatal(err)
			}
			took := time.Since(start)
			if st.Agent < len(s.Biggest) || len(st.Layers) != s.LayerRefs {
				t.Errorf("wrote %d agent commits and %d layer refs, want at least %d and %d", st.Agent, len(st.Layers), len(s.Biggest), s.LayerRefs)
			}
			run(t, env, "", "clone", "-q", "--bare", clone, remote)
			run(t, env, clone, "push", "-q", remote, "+refs/lore/*:refs/lore/*")
			if err := TopUpRefs(ctx, remote, env, "main", s.RemoteRefs); err != nil {
				t.Fatal(err)
			}
			c, err := Measure(ctx, clone, remote, env, "main", "")
			if err != nil {
				t.Fatal(err)
			}
			if err := s.Check(c); err != nil {
				t.Error(err)
			}
			if err := TopUpRefs(ctx, remote, env, "main", s.RemoteRefs-1); err == nil {
				t.Error("TopUpRefs accepted a remote that already holds more refs than wanted")
			}
			t.Logf("shape %s generated in %s: %s", s.Label, took.Round(time.Millisecond), c)
		})
	}
}

// gitEnv is a git environment that reads no config of the machine.
func gitEnv(home string) []string {
	return append(os.Environ(), "HOME="+home, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+filepath.Join(home, ".gitconfig"),
		"GIT_AUTHOR_NAME=Ada Lund", "GIT_AUTHOR_EMAIL=ada@acme.example", "GIT_COMMITTER_NAME=Ada Lund", "GIT_COMMITTER_EMAIL=ada@acme.example")
}

func run(t *testing.T, env []string, dir string, args ...string) {
	t.Helper()
	if dir != "" {
		args = append([]string{"-C", dir}, args...)
	}
	cmd := exec.Command("git", args...)
	cmd.Env = env
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
}

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

package host

// devco:D-1128 (bug hunt H-390): the code repo's merge driver config is
// read in one `git config --get-regexp`, with the answers `git config
// --get <key>` gives key by key (the first command after every upgrade
// asked four times).

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/thesatellite-ai/lore/adapters/gitref"
)

// countedGit is gitref.Exec counting its calls.
type countedGit struct{ n atomic.Int32 }

func (c *countedGit) Run(ctx context.Context, inv gitref.Invocation) ([]byte, error) {
	c.n.Add(1)
	return gitref.Exec{}.Run(ctx, inv)
}

func TestDriverConfigReadOnceD1128(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	gitT(t, dir, "init", "-q", "-b", "main")
	cases := []struct {
		name string
		set  [][2]string
	}{
		{"none set", nil},
		{"some set", [][2]string{{"merge.lore.name", "lore field-level row merge"}, {"merge.lore.driver", "'/opt/x y/lore' merge-driver %O %A %B %P"}}},
		{"a key set twice", [][2]string{{"merge.lore-keep-ours.driver", "old %O"}, {"merge.lore-keep-ours.driver", "new %O"}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			for _, kv := range mergeDriverConfig("lore") {
				_, _ = gitref.Exec{}.Run(ctx, gitref.Invocation{Dir: dir, Args: []string{"config", "--local", "--unset-all", kv[0]}})
			}
			for _, kv := range c.set {
				gitT(t, dir, "config", "--local", "--add", kv[0], kv[1])
			}
			g := &countedGit{}
			repo, err := gitref.Open(ctx, dir, g)
			if err != nil {
				t.Fatal(err)
			}
			s := &liveSession{repo: repo}
			g.n.Store(0)
			held := s.driverConfigHeld(ctx)
			for _, kv := range mergeDriverConfig("lore") {
				got, found := held(kv[0])
				want, err := gitref.Exec{}.Run(ctx, gitref.Invocation{Dir: dir, Args: []string{"config", "--local", "--get", kv[0]}})
				if found != (err == nil) || (found && got != trimNL(string(want))) {
					t.Errorf("%s: (%q, %v), git config --get says (%q, %v)", kv[0], got, found, trimNL(string(want)), err == nil)
				}
			}
			if n := g.n.Load(); n != 1 {
				t.Errorf("read the driver config with %d git calls, want 1", n)
			}
		})
	}
}

// trimNL drops git's trailing newline.
func trimNL(s string) string {
	for len(s) > 0 && (s[len(s)-1] == '\n' || s[len(s)-1] == '\r') {
		s = s[:len(s)-1]
	}
	return s
}

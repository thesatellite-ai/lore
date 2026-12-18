package realshape

import (
	"bufio"
	"context"
	"fmt"
	"os/exec"
	"slices"
	"strconv"
	"strings"
)

// Counts is a store measured the way the real shapes were: the store
// branch of a clone and the refs of its remote.
type Counts struct {
	Folders    int
	Rows       int
	Commits    int
	RemoteRefs int
	LayerRefs  int
	// Biggest is the file counts of the branch's three biggest commits,
	// smallest first (as the shapes list them).
	Biggest []int
}

// String is the counts in the shapes' own notation.
func (c Counts) String() string {
	b := make([]string, len(c.Biggest))
	for i, n := range c.Biggest {
		b[i] = strconv.Itoa(n)
	}
	return fmt.Sprintf("folders=%d rows=%d commits=%d remote_refs=%d layer_refs=%d biggest_commits_files=%s",
		c.Folders, c.Rows, c.Commits, c.RemoteRefs, c.LayerRefs, strings.Join(b, ","))
}

// git runs git in dir with env and returns its stdout.
func git(ctx context.Context, dir string, env []string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	cmd.Env = env
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("realshape: git %s: %w: %s", strings.Join(args, " "), err, stderr.String())
	}
	return string(out), nil
}

// IsRow reports whether a path of the store tree is a row file:
// <folder>/<table>/<id>.json, where the id is <prefix>_<hex>.
func IsRow(path string) bool {
	parts := strings.Split(path, "/")
	if len(parts) != 3 || !strings.HasSuffix(parts[2], ".json") || strings.HasPrefix(parts[0], ".") {
		return false
	}
	prefix, hex, ok := strings.Cut(strings.TrimSuffix(parts[2], ".json"), "_")
	return ok && len(prefix) >= 2 && len(hex) >= 16
}

// RowCounts is how many row files each folder of the tree at rev holds.
func RowCounts(ctx context.Context, dir string, env []string, rev string) (map[string]int, error) {
	out, err := git(ctx, dir, env, "ls-tree", "-r", "--name-only", rev)
	if err != nil {
		return nil, err
	}
	m := map[string]int{}
	for _, p := range strings.Split(strings.TrimSpace(out), "\n") {
		if IsRow(p) {
			m[p[:strings.IndexByte(p, '/')]]++
		}
	}
	return m, nil
}

// Measure counts the store branch of the clone at dir and the refs of
// its bare remote at remote. The org's own folder (orgFolder: the roster,
// teams and company rules; "" for none) is not one of the shape's
// folders: its rows count, the folder does not.
func Measure(ctx context.Context, dir, remote string, env []string, branch, orgFolder string) (Counts, error) {
	var c Counts
	rows, err := RowCounts(ctx, dir, env, branch)
	if err != nil {
		return c, err
	}
	for f, n := range rows {
		if f != orgFolder {
			c.Folders++
		}
		c.Rows += n
	}
	out, err := git(ctx, dir, env, "rev-list", "--count", branch)
	if err != nil {
		return c, err
	}
	if c.Commits, err = strconv.Atoi(strings.TrimSpace(out)); err != nil {
		return c, fmt.Errorf("realshape: rev-list --count: %w", err)
	}
	refs, err := git(ctx, remote, env, "for-each-ref", "--format=%(refname)")
	if err != nil {
		return c, err
	}
	for _, r := range strings.Fields(refs) {
		c.RemoteRefs++
		if strings.HasPrefix(r, "refs/lore/layer/") || strings.HasPrefix(r, "refs/lore/layer-trash/") {
			c.LayerRefs++
		}
	}
	// the file count of every commit (merges show none)
	cmd := exec.CommandContext(ctx, "git", "-C", dir, "log", "--no-renames", "--format=tformat:@", "--name-only", branch)
	cmd.Env = env
	var logErr strings.Builder
	cmd.Stderr = &logErr
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return c, fmt.Errorf("realshape: git log: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return c, fmt.Errorf("realshape: git log: %w", err)
	}
	var sizes []int
	n := -1
	sc := bufio.NewScanner(pipe)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		switch line := sc.Text(); {
		case line == "@":
			if n >= 0 {
				sizes = append(sizes, n)
			}
			n = 0
		case line != "":
			n++
		}
	}
	if n >= 0 {
		sizes = append(sizes, n)
	}
	if err := cmd.Wait(); err != nil {
		return c, fmt.Errorf("realshape: git log: %w: %s", err, logErr.String())
	}
	slices.Sort(sizes)
	c.Biggest = sizes[max(0, len(sizes)-3):]
	return c, nil
}

// TopUpRefs brings the bare remote at remote to want refs in all by adding
// refs/heads/stale/<n>, old store branches nobody writes any more, each at
// a commit of branch's history: the remote refs the measured stores hold
// besides their layers, signals and live refs. It fails when the remote
// already holds more than want.
func TopUpRefs(ctx context.Context, remote string, env []string, branch string, want int) error {
	refs, err := git(ctx, remote, env, "for-each-ref", "--format=%(refname)")
	if err != nil {
		return err
	}
	have := len(strings.Fields(refs))
	if have > want {
		return fmt.Errorf("realshape: the remote already holds %d refs, want %d", have, want)
	}
	if have == want {
		return nil
	}
	out, err := git(ctx, remote, env, "rev-list", "--first-parent", branch)
	if err != nil {
		return err
	}
	commits := strings.Fields(out)
	var b strings.Builder
	for k := range want - have {
		fmt.Fprintf(&b, "create refs/heads/stale/%03d %s\n", k, commits[(k*37+len(commits)/3)%len(commits)])
	}
	cmd := exec.CommandContext(ctx, "git", "-C", remote, "update-ref", "--stdin")
	cmd.Env = env
	cmd.Stdin = strings.NewReader(b.String())
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("realshape: update-ref: %w: %s", err, out)
	}
	return nil
}

// Check reports where measured counts differ from shape s.
func (s Shape) Check(c Counts) error {
	var bad []string
	want := Counts{Folders: s.Folders, Rows: s.Rows, Commits: s.Commits, RemoteRefs: s.RemoteRefs, LayerRefs: s.LayerRefs, Biggest: slices.Sorted(slices.Values(s.Biggest))}
	if c.Folders != want.Folders || c.Rows != want.Rows || c.Commits != want.Commits || c.RemoteRefs != want.RemoteRefs || c.LayerRefs != want.LayerRefs || !slices.Equal(c.Biggest, want.Biggest) {
		bad = append(bad, "got  "+c.String(), "want "+want.String())
	}
	if len(bad) > 0 {
		return fmt.Errorf("realshape: the store is not shape %s:\n  %s", s.Label, strings.Join(bad, "\n  "))
	}
	return nil
}

package git

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/thesatellite-ai/lore/adapters/backend/rowfs"
)

// Bounds of ProjectsBelow's walk: how many folders down from the folder
// it looks, and how many folders it reads at most. A lore project sits in
// an app or notes folder of its repo (notes/, svc/api/, apps/web/), well
// inside both; the bounds keep a command at the top of a huge tree fast.
const (
	ProjectsBelowDepth = 4
	projectsBelowMax   = 4000
)

// projectsBelowSkip are folder names never looked into: dependency trees
// that hold no project of the repo's own.
var projectsBelowSkip = map[string]bool{"node_modules": true, "vendor": true}

// ProjectsBelow lists the lore projects below dir: each folder under dir
// (dir itself excluded) up to ProjectsBelowDepth folders down whose .lore/
// holds lore data (.lore/data/_meta.json), as an absolute path with
// symlinks resolved, sorted. The lore home (home) never counts, as for
// projectRoot. It reads folders in process and starts no git, so a command
// in a repo with no project costs no git process for it (devco:D-418
// budgets): hidden folders (.git, .cache, ...), node_modules and vendor,
// symlinked folders, a nested git repo (a submodule, another clone) and the
// inside of a project found are not looked into, and the walk stops after
// projectsBelowMax folders.
//
// Why: a command run at the top of a repo whose only lore project sits in
// a subfolder (mono/notes/.lore) found no project on its way up and said
// "no lore project here" (devco:D-1159, public #53); the caller runs it in
// the one project below instead, and names the several when there are more.
func ProjectsBelow(ctx context.Context, dir, home string) ([]string, error) {
	base, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	if real, rerr := filepath.EvalSymlinks(base); rerr == nil {
		base = real
	}
	homeLore := ""
	if home != "" {
		homeLore = filepath.Clean(home)
		if real, rerr := filepath.EvalSymlinks(homeLore); rerr == nil {
			homeLore = real
		}
	}
	type folder struct {
		path  string
		depth int
	}
	var roots []string
	queue := []folder{{base, 0}}
	for read := 0; len(queue) > 0 && read < projectsBelowMax; read++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		f := queue[0]
		queue = queue[1:]
		entries, rerr := os.ReadDir(f.path)
		if rerr != nil {
			continue // unreadable: nothing of it counts
		}
		if f.depth > 0 {
			if hasEntry(entries, gitDirFolder) {
				continue // a nested git repo: its projects are its own
			}
			if hasEntry(entries, rowfs.LoreDir) && isProject(f.path, homeLore) {
				roots = append(roots, f.path)
				continue // a project's folders belong to it
			}
		}
		if f.depth == ProjectsBelowDepth {
			continue
		}
		for _, e := range entries {
			name := e.Name()
			if !e.IsDir() || strings.HasPrefix(name, ".") || projectsBelowSkip[name] {
				continue // files, symlinks, hidden and dependency folders
			}
			queue = append(queue, folder{filepath.Join(f.path, name), f.depth + 1})
		}
	}
	slices.Sort(roots)
	return roots, nil
}

// hasEntry reports whether entries holds name.
func hasEntry(entries []os.DirEntry, name string) bool {
	return slices.ContainsFunc(entries, func(e os.DirEntry) bool { return e.Name() == name })
}

// isProject reports whether root/.lore holds lore data and is not the
// lore home.
func isProject(root, homeLore string) bool {
	lore := filepath.Join(root, rowfs.LoreDir)
	if homeLore != "" && (lore == homeLore || strings.HasPrefix(lore, homeLore+string(filepath.Separator))) {
		return false
	}
	fi, err := os.Stat(filepath.Join(lore, "data", "_meta.json"))
	return err == nil && !fi.IsDir()
}

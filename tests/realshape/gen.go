package realshape

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/thesatellite-ai/lore/logic/branchlayer"
)

// Person signs generated commits: the store's admin, whose name an
// agent's commits carry as "<name> via <tool>".
type Person struct {
	Name  string
	Email string
}

// Folder is one folder of the store and the row file lore wrote there
// (the seed): every generated row of the folder is a copy of it, its id
// and body replaced, so the row format is always the current one.
type Folder struct {
	// Name is the folder's name in the store (its top directory).
	Name string
	// SeedID is the seed row's id (its file name without .json), SeedBody
	// its body text and Seed the file's content.
	SeedID   string
	SeedBody string
	Seed     string
	// Table is the seed's table directory (memories).
	Table string
}

// Input is everything the generated history is made from besides its plan.
type Input struct {
	// Branch is the store branch the history continues (main).
	Branch string
	// Folders are the folders rows go to, round robin: the shape's first
	// Shape.Folders of them.
	Folders []Folder
	// Admin signs the commits; an agent's commits are "<Admin.Name> via
	// <Tool>" <agent.auto/<Tool>/<hex>@lore.invalid>.
	Admin Person
	Tool  string
	// Repos are the normalized remotes the layer refs belong to.
	Repos []string
	// End is the time of the last generated commit; commits are three
	// minutes apart before it.
	End time.Time
	// SeedUpdated is the seeds' updated_at, which a big commit's rewrite
	// of a row changes (as a re-signing writes a new version).
	SeedUpdated string
}

// Stats is what Write wrote.
type Stats struct {
	Commits int // commits on the branch
	Rows    int // new row files
	Agent   int // agent-signed commits
	// Biggest is the file counts of the big commits, in order.
	Biggest []int
	// Layers is the layer refs written (open and trashed).
	Layers []string
}

// NoteText is the body of generated row n at revision rev in folder f:
// made-up words, the same every run, so a test can quote a row.
func NoteText(n, rev int, f string) string {
	return fmt.Sprintf("imported note %d: the nightly billing worker retries the export queue before deploy %d of %s (rev %d)", n, n, f, rev)
}

// RowID is the id of generated row n of a folder whose seed id is seedID:
// the seed's id with its last 12 hex digits replaced.
func RowID(seedID string, n int) string {
	return fmt.Sprintf("%s%012x", seedID[:len(seedID)-12], 0x100000+n)
}

// writer writes one fast-import stream.
type writer struct {
	w      *bufio.Writer
	in     Input
	at     int64
	stats  Stats
	rows   []int          // generated row numbers, in write order
	rev    map[int]int    // row number -> its latest revision
	folder map[int]string // row number -> its folder
}

// Write writes plan p as one git fast-import stream to w, continuing
// in.Branch (the stream's first commit's parent is the branch's tip), then
// p.Shape's layer refs, each one commit on top of the new tip. It ends
// with "done": run git fast-import with --done.
func Write(w io.Writer, p Plan, in Input) (Stats, error) {
	if len(in.Folders) < p.Shape.Folders {
		return Stats{}, fmt.Errorf("realshape: shape %s needs %d folders, got %d", p.Shape.Label, p.Shape.Folders, len(in.Folders))
	}
	if in.Branch == "" || in.Admin.Email == "" || in.Tool == "" || len(in.Repos) == 0 {
		return Stats{}, fmt.Errorf("realshape: Input needs Branch, Admin, Tool and Repos")
	}
	g := &writer{w: bufio.NewWriterSize(w, 1<<20), in: in, rev: map[int]int{}, folder: map[int]string{}}
	g.at = in.End.Add(-time.Duration(len(p.Steps)+p.Shape.LayerRefs) * 3 * time.Minute).Unix()
	folders := in.Folders[:p.Shape.Folders]
	ref := "refs/heads/" + in.Branch
	from := ref + "^0"
	next := 0
	for i, st := range p.Steps {
		files := map[string]string{}
		subject := "lore: memory add"
		switch st.Kind {
		case Add:
			for range st.Files {
				f := folders[next%len(folders)]
				g.folder[next] = f.Name
				g.rows = append(g.rows, next)
				g.rev[next] = i
				path, body := g.row(f, next, i)
				files[path] = body
				next++
			}
			if st.Files > 1 {
				subject = fmt.Sprintf("lore: import %d memories", st.Files)
			}
		case Edit:
			n := g.rows[(i*7919)%len(g.rows)]
			g.rev[n] = i
			path, body := g.row(g.folderOf(n), n, i)
			files[path] = body
			subject = "lore: memory edit"
		case Big:
			// a re-signing batch: st.Files existing rows, their text kept,
			// a new version each
			off := (i * 977) % len(g.rows)
			for k := range st.Files {
				n := g.rows[(off+k)%len(g.rows)]
				path, body := g.row(g.folderOf(n), n, g.rev[n])
				files[path] = strings.Replace(body, in.SeedUpdated, time.Unix(g.at, 0).UTC().Format("2006-01-02T15:04:05.000000000Z"), 1)
			}
			subject = fmt.Sprintf("lore: re-sign %d rows of the store's history", st.Files)
			g.stats.Biggest = append(g.stats.Biggest, st.Files)
		}
		g.commit(ref, from, subject, st.Agent, files)
		from = ""
	}
	g.stats.Commits = len(p.Steps)
	g.stats.Rows = next
	for j := range p.Shape.LayerRefs {
		f := folders[j%len(folders)]
		key := branchlayer.Key{StoreBranch: in.Branch, Folder: f.Name, RepoKey: branchlayer.RepoKey(in.Repos[j%len(in.Repos)]), Branch: fmt.Sprintf("feat/change-%03d", j)}
		lref := key.Ref()
		if j >= p.Shape.OpenLayers() {
			lref = key.TrashRef(time.Unix(g.at, 0))
		}
		facts := branchlayer.Facts{Repo: in.Repos[j%len(in.Repos)], Folder: f.Name, Branch: key.Branch, BaseBranch: in.Branch, Started: time.Unix(g.at, 0)}
		n := 900000 + j
		path, body := g.row(f, n, 0)
		body = strings.Replace(body, NoteText(n, 0, f.Name), fmt.Sprintf("layer note %d of branch %s", j, key.Branch), 1)
		g.commit(lref, ref, "lore: memory add\n\n"+facts.Trailers(), false, map[string]string{path: body})
		g.stats.Layers = append(g.stats.Layers, lref)
	}
	fmt.Fprint(g.w, "done\n")
	if err := g.w.Flush(); err != nil {
		return Stats{}, fmt.Errorf("realshape: write the stream: %w", err)
	}
	return g.stats, nil
}

// folderOf is the folder generated row n lives in.
func (g *writer) folderOf(n int) Folder {
	for _, f := range g.in.Folders {
		if f.Name == g.folder[n] {
			return f
		}
	}
	return g.in.Folders[0]
}

// row is generated row n of folder f at revision rev: its path and content.
func (g *writer) row(f Folder, n, rev int) (string, string) {
	id := RowID(f.SeedID, n)
	body := strings.Replace(f.Seed, f.SeedBody, NoteText(n, rev, f.Name), 1)
	return f.Name + "/" + f.Table + "/" + id + ".json", strings.ReplaceAll(body, f.SeedID, id)
}

// commit writes one commit of files on ref (from: its parent, "" for the
// ref's last commit), signed by the admin or, for agent, by their agent.
func (g *writer) commit(ref, from, subject string, agent bool, files map[string]string) {
	name, email := g.in.Admin.Name, g.in.Admin.Email
	if agent {
		name = g.in.Admin.Name + " via " + g.in.Tool
		email = fmt.Sprintf("agent.auto/%s/%08x@lore.invalid", g.in.Tool, len(g.in.Admin.Email)*2654435761%(1<<32))
		subject += "\n\nLore-Agent: " + g.in.Tool
		g.stats.Agent++
	}
	fmt.Fprintf(g.w, "commit %s\nauthor %s <%s> %d +0000\ncommitter %s <%s> %d +0000\ndata %d\n%s\n", ref, name, email, g.at, name, email, g.at, len(subject), subject)
	if from != "" {
		fmt.Fprintf(g.w, "from %s\n", from)
	}
	for _, p := range sortedKeys(files) {
		fmt.Fprintf(g.w, "M 100644 inline %s\ndata %d\n%s\n", p, len(files[p]), files[p])
	}
	g.at += 180
}

// sortedKeys is m's keys in order, so a stream is the same every run.
func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// Import writes plan p into the git repository at dir with one git
// fast-import (git runs with env), and resets nothing: the caller checks
// the branch out again.
func Import(ctx context.Context, dir string, env []string, p Plan, in Input) (Stats, error) {
	cmd := exec.CommandContext(ctx, "git", "-C", dir, "fast-import", "--quiet", "--done")
	cmd.Env = env
	var stderr strings.Builder
	cmd.Stderr = &stderr
	pipe, err := cmd.StdinPipe()
	if err != nil {
		return Stats{}, fmt.Errorf("realshape: fast-import: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return Stats{}, fmt.Errorf("realshape: fast-import: %w", err)
	}
	st, werr := Write(pipe, p, in)
	_ = pipe.Close()
	if err := cmd.Wait(); err != nil {
		return Stats{}, fmt.Errorf("realshape: git fast-import: %w: %s", err, stderr.String())
	}
	if werr != nil {
		return Stats{}, werr
	}
	return st, nil
}

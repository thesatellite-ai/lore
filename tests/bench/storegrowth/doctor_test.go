//go:build bench

package storegrowth

// doctor_test.go — lore doctor on a long history (devco:D-1012, bug hunt
// H-274): on a generated 1M-commit store doctor once ran 21+ minutes at
// 3.3 GB RSS, because some checks walked or loaded the whole history.
// Doctor must stay cheap whatever the history length (spec §8: no
// full-history walks): at 1M commits under 30 s, and under 350 MB RSS
// at any size (bug hunt H-278: 100k commits under 8 s); the first doctor
// after the clone stays under 10 s and 450 MB up to 100k commits, under
// 60 s at 1M (bug hunt H-403: it builds no cache of the folders only
// lists read), and the first lore sql after it, which builds that cache,
// under 30 s at 100k commits and 120 s at 1M, under 1.5 GB. A warm doctor
// (the third run over the same store) stays under 10 s at 100k commits,
// 30 s at 1M, and under 300 MB of its own (bug hunt H-385).
//
// Per size it seeds and generates the store, clones it with lore sync,
// then times lore doctor (and its peak RSS) and checks the two planted
// changes are still held back, so a speed-up that drops a check fails.
//
// Run: LORE_BENCH_BIN=<lore> STOREGROWTH_COMMITS=1000,100000 go test
// -tags bench -run '^TestBenchDoctor$' -timeout 300m ./tests/bench/storegrowth/
// (under testlock + machine-limits on a shared machine). A run with
// STOREGROWTH_DOCTOR_MAX=30s fails when doctor is slower.

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// doctorMaxRSS is the most memory doctor may hold at any size (H-274;
// H-278, devco:D-1016: 350 MB, from ~500 MB at 100k commits).
const doctorMaxRSS = 350 << 20

// doctorFirstMaxRSS is the most memory the first doctor after the clone
// may hold, at up to 100k commits (126k rows). Why (bug hunt H-400,
// devco:D-1138): that doctor built the whole cache from nothing, ~790 MB,
// then ~550-600 MB; since bug hunt H-403 (devco:D-1141) its copied_id
// check builds no cache of the folders only lists read: ~300 MB.
const doctorFirstMaxRSS = 450 << 20

// doctorFirstBigMaxRSS is that bound past 100k commits (1M commits: 1.26M
// rows, ~1.05 GB in H-397's runs; H-400's target < 1.5 GB).
const doctorFirstBigMaxRSS = 1536 << 20

// firstSQLMaxRSS is the most memory the first lore sql after the doctors
// may hold at any size: it builds the cache of every folder the lens reads
// from nothing (bug hunt H-403, devco:D-1141: the build lore doctor no
// longer does as a side effect).
const firstSQLMaxRSS = 1536 << 20

// firstDoctorMax is the longest the first doctor after the clone may take
// at n commits, firstSQLMax the first lore sql after it (bug hunt H-403,
// devco:D-1141: a 1.26M-row store's first doctor took 142-147 s, ~108 s of
// it building the cache of every folder for copied_id, which reads none).
func firstDoctorMax(n int) time.Duration {
	if n <= 100_000 {
		return 10 * time.Second
	}
	return 60 * time.Second
}

func firstSQLMax(n int) time.Duration {
	if n <= 100_000 {
		return 30 * time.Second
	}
	return 120 * time.Second
}

// doctorWarmOwnRSS is the most memory lore itself (its own VmHWM, not its
// git children) may hold in a warm doctor, one run after another over an
// unchanged store, at any size. Why (bug hunt H-385, devco:D-1123): what
// a warm doctor read grew with the store's rows (every row file listed,
// grepped and read, the whole cache quick-checked): ~600 MB at 1.25M rows.
const doctorWarmOwnRSS = 300 << 20

// doctorWarmMax is the longest a warm doctor may take at n commits:
// 10 s up to 100k commits, 30 s up to 1M (bug hunt H-385). A run with
// STOREGROWTH_DOCTOR_WARM_MAX=<duration> sets it for every size.
func doctorWarmMax(t *testing.T, n int) time.Duration {
	if s := os.Getenv("STOREGROWTH_DOCTOR_WARM_MAX"); s != "" {
		d, err := time.ParseDuration(s)
		if err != nil {
			t.Fatalf("STOREGROWTH_DOCTOR_WARM_MAX: %v", err)
		}
		return d
	}
	if n <= 100_000 {
		return 10 * time.Second
	}
	return 30 * time.Second
}

func TestBenchDoctor(t *testing.T) {
	bin := os.Getenv("LORE_BENCH_BIN")
	if bin == "" {
		t.Skip("LORE_BENCH_BIN is not set")
	}
	sizes := []int{1000}
	if s := os.Getenv("STOREGROWTH_COMMITS"); s != "" {
		sizes = nil
		for _, f := range strings.Split(s, ",") {
			n, err := strconv.Atoi(strings.TrimSpace(f))
			if err != nil || n < 100 {
				t.Fatalf("STOREGROWTH_COMMITS: %q is not a size of at least 100", f)
			}
			sizes = append(sizes, n)
		}
	}
	var limit time.Duration
	if s := os.Getenv("STOREGROWTH_DOCTOR_MAX"); s != "" {
		d, err := time.ParseDuration(s)
		if err != nil {
			t.Fatalf("STOREGROWTH_DOCTOR_MAX: %v", err)
		}
		limit = d
	}
	var b strings.Builder
	b.WriteString("| Commits | Generate | First clone (lore sync) | First lore doctor | Its peak RSS | lore doctor | Peak RSS | Warm lore doctor | lore's own peak | First lore sql | Its peak RSS | Held back |\n|---|---|---|---|---|---|---|---|---|---|---|---|\n")
	for _, n := range sizes {
		w := newWorld(t, bin)
		plan := w.seed(n)
		t0 := time.Now()
		if _, err := Import(context.Background(), w.bare, plan); err != nil {
			t.Fatal(err)
		}
		gen := time.Since(t0)
		if err := os.RemoveAll(w.clone); err != nil {
			t.Fatal(err)
		}
		clone := w.lore("sync")
		if clone.err != nil || clone.over {
			t.Fatalf("first clone: %v\n%s", clone.err, clone.out)
		}
		// The first run after a clone fills the read caches, as a person's
		// first doctor would; it is bound like the second (devco:D-1118).
		first, firstRSS := w.doctorRSS()
		r, rss := w.doctorRSS()
		// a third run over the same store: everything a doctor keeps
		// between runs is kept now, so it reads nothing that did not change
		// (devco:D-1123); lore's own peak, its git children apart
		warm, warmOwn := w.timedOwnRSS(w.app, w.loreBin(), "doctor")
		// the first query: it builds the cache of every folder the lens
		// reads, which no doctor built (devco:D-1141)
		sql, sqlRSS := w.timedRSS(w.app, w.loreBin(), "sql", "--query", "select count(*) from memories_all")
		if sql.err != nil {
			t.Errorf("%d commits: the first lore sql: %v\n%s", n, sql.err, sql.out)
		}
		held := w.held()
		fmt.Fprintf(&b, "| %d | %s | %s | %s | %.0f MB | %s | %.0f MB | %s | %.0f MB | %s | %.0f MB | %s |\n", n, FormatDuration(gen), FormatDuration(clone.wall), FormatDuration(first.wall), float64(firstRSS)/(1<<20), FormatDuration(r.wall), float64(rss)/(1<<20), FormatDuration(warm.wall), float64(warmOwn)/(1<<20), FormatDuration(sql.wall), float64(sqlRSS)/(1<<20), held.Value)
		if max := firstDoctorMax(n); first.wall > max {
			t.Errorf("%d commits: the first lore doctor took %s (limit %s)", n, FormatDuration(first.wall), max)
		}
		if max := firstSQLMax(n); sql.over || sql.wall > max {
			t.Errorf("%d commits: the first lore sql took %s (limit %s)", n, FormatDuration(sql.wall), max)
		}
		if sqlRSS > firstSQLMaxRSS {
			t.Errorf("%d commits: the first lore sql peaked at %.0f MB RSS (limit %d MB)", n, float64(sqlRSS)/(1<<20), firstSQLMaxRSS>>20)
		}
		if max := doctorWarmMax(t, n); warm.over || warm.wall > max {
			t.Errorf("%d commits: a warm lore doctor took %s (limit %s)", n, FormatDuration(warm.wall), max)
		}
		if warmOwn > doctorWarmOwnRSS {
			t.Errorf("%d commits: a warm lore doctor peaked at %.0f MB of its own (limit %d MB)", n, float64(warmOwn)/(1<<20), doctorWarmOwnRSS>>20)
		}
		for _, run := range []struct {
			name string
			r    result
			rss  int64
		}{{"first lore doctor", first, firstRSS}, {"lore doctor", r, rss}} {
			if run.r.over || (limit > 0 && run.r.wall > limit) {
				t.Errorf("%d commits: %s took %s (limit %s)", n, run.name, FormatDuration(run.r.wall), limit)
			}
			rssLimit := int64(doctorMaxRSS)
			if run.name == "first lore doctor" {
				rssLimit = doctorFirstMaxRSS
				if n > 100_000 {
					rssLimit = doctorFirstBigMaxRSS
				}
			}
			if run.rss > rssLimit {
				t.Errorf("%d commits: %s peaked at %.0f MB RSS (limit %d MB)", n, run.name, float64(run.rss)/(1<<20), rssLimit>>20)
			}
		}
		if os.Getenv("STOREGROWTH_KEEP") != "" {
			w.writeEnv()
		}
	}
	out := os.Getenv("STOREGROWTH_OUT")
	if out == "" {
		out = filepath.Join("..", "..", "..", "tmp", "bench")
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(out, "doctor.md")
	mustWrite(t, path, b.String())
	t.Logf("report: %s\n%s", path, b.String())
}

// doctorRSS runs lore doctor once and returns it with its peak RSS.
func (w *world) doctorRSS() (result, int64) {
	r, rss := w.timedRSS(w.app, w.loreBin(), "doctor")
	return r, rss
}

// writeEnv writes env.sh into a kept world (STOREGROWTH_KEEP): it sets
// the world's environment and enters the app repo, so lore doctor can be
// profiled again on the same store without generating it again.
func (w *world) writeEnv() {
	var env strings.Builder
	for _, kv := range w.env {
		k, v, _ := strings.Cut(kv, "=")
		env.WriteString("export " + k + "=" + strconv.Quote(v) + "\n")
	}
	env.WriteString("cd " + strconv.Quote(w.app) + "\n")
	mustWrite(w.t, filepath.Join(w.root, "env.sh"), env.String())
}

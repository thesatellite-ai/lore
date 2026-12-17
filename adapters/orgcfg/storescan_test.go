package orgcfg

import (
	"context"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

// TestStoreScanKeptMatchesWholeListing is devco:D-1123 (bug hunt H-385):
// every lore command listed every path of each store clone (~90 MB held at
// 1.25M rows). Kept per clone, the scan at the same commit lists nothing,
// one after a few commits reads only their tree diff, and after every step
// of seeded lifecycles (row files added and removed, stray files added and
// removed, the marker removed and put back, a squash to a new root with
// the old history pruned) it equals a whole listing.
func TestStoreScanKeptMatchesWholeListing(t *testing.T) {
	ctx := context.Background()
	for _, seed := range []uint64{1, 2, 3} {
		t.Run(strconv.FormatUint(seed, 10), func(t *testing.T) {
			dir := t.TempDir()
			testGit(t, dir, "init", "-q", "-b", "main")
			keep := filepath.Join(t.TempDir(), "scan.json")
			rng := rand.New(rand.NewPCG(seed, 3))
			put := func(p string) {
				full := filepath.Join(dir, filepath.FromSlash(p))
				if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(full, []byte(p+strconv.Itoa(rng.IntN(1000))), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			put(storeMarkerFile)
			put("org/memories/mem_0.json")
			testGit(t, dir, "add", "-A")
			testGit(t, dir, "commit", "-q", "-m", "start")
			if _, err := scanStoreTreeKept(ctx, dir, testGit(t, dir, "rev-parse", "HEAD"), keep); err != nil { // the first scan: read whole, kept
				t.Fatal(err)
			}
			strays := 0
			for i := range 30 {
				files := strings.Fields(testGit(t, dir, "ls-files"))
				did := ""
				switch k := rng.IntN(8); {
				case k < 3:
					put("org/memories/mem_" + strconv.Itoa(i+1) + ".json")
					did = "row added"
				case k == 3:
					put("src/stray_" + strconv.Itoa(i) + ".go")
					did = "stray added"
				case k == 4 && len(files) > 1:
					p := files[rng.IntN(len(files))]
					testGit(t, dir, "rm", "-q", p)
					did = "removed " + p
				case k == 5:
					if _, err := os.Stat(filepath.Join(dir, storeMarkerFile)); err == nil {
						testGit(t, dir, "rm", "-q", storeMarkerFile)
						did = "marker removed"
					} else {
						put(storeMarkerFile)
						did = "marker back"
					}
				case k == 6:
					testGit(t, dir, "checkout", "-q", "--orphan", "fresh"+strconv.Itoa(i))
					testGit(t, dir, "add", "-A")
					testGit(t, dir, "commit", "-q", "--allow-empty", "-m", "squash")
					for _, br := range strings.Fields(testGit(t, dir, "for-each-ref", "--format=%(refname)", "refs/heads")) {
						if br != "refs/heads/fresh"+strconv.Itoa(i) {
							testGit(t, dir, "update-ref", "-d", br)
						}
					}
					testGit(t, dir, "reflog", "expire", "--expire=now", "--all")
					testGit(t, dir, "gc", "-q", "--prune=now")
					did = "squash to a new root"
				default:
					put("org/memories/mem_0.json")
					did = "row rewritten"
				}
				if did != "squash to a new root" {
					testGit(t, dir, "add", "-A")
					testGit(t, dir, "commit", "-q", "--allow-empty", "-m", did)
				}
				rev := testGit(t, dir, "rev-parse", "HEAD")
				before := storeScansRead.Load()
				kept, err := scanStoreTreeKept(ctx, dir, rev, keep)
				if err != nil {
					t.Fatal(err)
				}
				whole, err := storeScanWhole(ctx, dir, rev)
				if err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(kept, whole) {
					t.Fatalf("step %d (%s): kept %+v, whole listing %+v", i, did, kept, whole)
				}
				strays += len(whole.bad)
				if did != "squash to a new root" && storeScansRead.Load()-before != 1 { // the whole listing above only
					t.Fatalf("step %d (%s): the kept scan listed the whole tree", i, did)
				}
				again := storeScansRead.Load()
				if k2, err := scanStoreTreeKept(ctx, dir, rev, keep); err != nil || !reflect.DeepEqual(k2, whole) || storeScansRead.Load() != again {
					t.Fatalf("step %d: the same commit again: %+v %v, listed %d times", i, k2, err, storeScansRead.Load()-again)
				}
			}
			if strays == 0 {
				t.Fatal("no step held a stray file: the lifecycle tested nothing of them")
			}
		})
	}
}

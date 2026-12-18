package app

import (
	"context"
	"runtime"
	"runtime/debug"
	"testing"
	"time"
)

// gcPercentNow is the collector's percent pace, unchanged.
func gcPercentNow() int {
	p := debug.SetGCPercent(100)
	debug.SetGCPercent(p)
	return p
}

// TestCacheBuildPaceGivesRoom (bug hunt H-284, devco:D-1022): while a
// cache build from nothing runs, the percent pace is off and the soft
// limit is buildLimitFor what the last collection kept, more room than a
// small floor gives. Before, lore doctor's build collected every ~100 MB
// allocated (42% of its CPU). When the last of two overlapping builds ends
// in a command other than doctor, the build's pace stays to the end of the
// command (devco:D-1141, bug hunt H-403: the CLI's GOGC 400 came back and
// the first lore sql of a 1.26M-row store peaked at 1.45-1.7 GB after its
// build); a later build keeps the command's own recorded pace.
func TestCacheBuildPaceGivesRoom(t *testing.T) {
	const floor = 4 << 20
	followForTest(t, floor) // percent pace 100
	prevKept, prevKeep := keptBuildPace.Load(), keepBuildRoom.Load()
	keptBuildPace.Store(false)
	keepBuildRoom.Store(false)
	t.Cleanup(func() {
		keptBuildPace.Store(prevKept)
		keepBuildRoom.Store(prevKeep)
	})
	end1 := beginCacheBuild()
	end2 := beginCacheBuild()
	if p := gcPercentNow(); p != -1 {
		t.Fatalf("percent pace during a build: %d, want off", p)
	}
	waitLimit := func(ok func(limit, live int64) bool) (int64, int64) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for {
			runtime.GC()
			time.Sleep(10 * time.Millisecond) // the follower runs after the collection
			live, _ := liveHeap()
			limit := debug.SetMemoryLimit(-1)
			if ok(limit, live) || time.Now().After(deadline) {
				return limit, live
			}
		}
	}
	if limit, live := waitLimit(func(l, v int64) bool { return l == buildLimitFor(v, floor, 100) }); limit != buildLimitFor(live, floor, 100) || limit < live+minBuildRoom {
		t.Fatalf("soft limit during a build: %d MB over %d MB kept, want %d MB", limit>>20, live>>20, buildLimitFor(live, floor, 100)>>20)
	}
	end1()
	end1() // an end runs once
	if p := gcPercentNow(); p != -1 {
		t.Fatalf("one of two builds ended: percent pace %d, want still off", p)
	}
	end2()
	if p := gcPercentNow(); p != -1 || !keptBuildPace.Load() {
		t.Fatalf("after the builds: percent pace %d (kept %v), want the build's pace kept (off) to the end of the command", p, keptBuildPace.Load())
	}
	if limit, live := waitLimit(func(l, v int64) bool { return l == buildLimitFor(v, floor, 100) }); limit != buildLimitFor(live, floor, 100) {
		t.Fatalf("soft limit after the builds: %d MB over %d MB kept, want the build's %d MB", limit>>20, live>>20, buildLimitFor(live, floor, 100)>>20)
	}
	end3 := beginCacheBuild() // a later build: the command's own pace stays recorded
	end3()
	if p := buildPercent(); p != 100 {
		t.Fatalf("a second build recorded the command's pace as %d, want its own 100", p)
	}
}

// TestDoctorKeepsRoomAfterItsBuild is devco:D-1132 (bug hunt H-394): in
// lore doctor, once its cache build from nothing ends, the percent pace is
// back and the soft limit follows afterBuildLimitFor (as much room as the
// heap keeps) instead of the floor that left the checks after a 1.26M-row
// build ~30 MB of room. Another command gets its own pace back
// (TestCacheBuildPaceGivesRoom). Not parallel: the GC settings are the
// process's.
func TestDoctorKeepsRoomAfterItsBuild(t *testing.T) {
	const floor = 48 << 20
	followForTest(t, floor) // percent pace 100
	prevKeep, prevBuilt := keepBuildRoom.Load(), builtFromNothing.Load()
	keepBuildRoom.Store(true)
	builtFromNothing.Store(false)
	t.Cleanup(func() {
		keepBuildRoom.Store(prevKeep)
		builtFromNothing.Store(prevBuilt)
	})
	kept := keep(40 << 20) // just under the floor, like the 1.26M-row doctor's ~160 MB under 192
	end := beginCacheBuild()
	end()
	if p := gcPercentNow(); p != 100 || cacheBuilding.Load() {
		t.Fatalf("doctor after its build: percent pace %d (building %v), want the command's 100 back", p, cacheBuilding.Load())
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		runtime.GC()
		time.Sleep(10 * time.Millisecond) // the follower runs after the collection
		live, _ := liveHeap()
		limit, want := debug.SetMemoryLimit(-1), afterBuildLimitFor(live, floor, 100)
		if limit == want && want >= 2*live && want > limitFor(live, floor) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("doctor after its build: soft limit %d MB over %d MB kept, want %d MB (the floor's %d MB leaves little room)", limit>>20, live>>20, want>>20, limitFor(live, floor)>>20)
		}
	}
	runtime.KeepAlive(kept)
}

// TestAfterBuildLimitFor: never below the command's own limit, never below
// its percent pace's target; with the percent pace off, its own.
func TestAfterBuildLimitFor(t *testing.T) {
	for _, c := range []struct {
		live, floor int64
		percent     int
		want        int64
	}{
		{160 << 20, 192 << 20, 100, 320 << 20},
		{50 << 20, 192 << 20, 100, 192 << 20},
		{600 << 20, 192 << 20, 100, 1200 << 20},
		{160 << 20, 192 << 20, -1, 200 << 20},
		{160 << 20, 192 << 20, 50, 240 << 20},
	} {
		if got := afterBuildLimitFor(c.live, c.floor, c.percent); got != c.want {
			t.Errorf("afterBuildLimitFor(%d MB, %d MB, %d) = %d MB, want %d MB", c.live>>20, c.floor>>20, c.percent, got>>20, c.want>>20)
		}
	}
}

// TestBuildLimitFor: a build's room is as much as the kept heap (H-400), between
// minBuildRoom and cacheBuildRoom, and never less than the command's own
// pace (its soft limit or its GOGC target, whichever is lower) up to
// buildOwnPaceCap: a CLI command's GOGC 400 no longer lets a build's heap
// grow to five times what it keeps (H-403).
func TestBuildLimitFor(t *testing.T) {
	const mb = 1 << 20
	for _, c := range []struct {
		name        string
		live, floor int64
		percent     int
		want        int64
	}{
		{"big build under doctor after a replay", 150 * mb, 256 * mb, 50, 300 * mb},
		{"small build under doctor: doctor's own pace", 50 * mb, 256 * mb, 100, 100 * mb},
		{"kept heap past the cap", 1024 * mb, 256 * mb, 50, 1024*mb + 384*mb},
		{"CLI pace counts up to buildOwnPaceCap only (H-403)", 100 * mb, 2048 * mb, 400, 256 * mb},
		{"CLI pace, big kept heap: the build's room (H-403)", 200 * mb, 2048 * mb, 400, 400 * mb},
		{"tiny heap: the least room", 4 * mb, 256 * mb, 100, 36 * mb},
		{"percent off: the follower's limit", 100 * mb, 256 * mb, -1, 256 * mb},
		{"room as much as the kept heap, not twice (H-400)", 200 * mb, 256 * mb, 100, 400 * mb},
	} {
		if got := buildLimitFor(c.live, c.floor, c.percent); got != c.want {
			t.Errorf("%s: buildLimitFor(%d MB, %d MB, %d) = %d MB, want %d MB", c.name, c.live/mb, c.floor/mb, c.percent, got/mb, c.want/mb)
		}
	}
}

// TestCacheBuildPaceLeavesPersonsTuning: a person's GOGC or GOMEMLIMIT
// keeps the CLI from pacing a cache build; without either it is paced.
func TestCacheBuildPaceLeavesPersonsTuning(t *testing.T) {
	paced := func(env map[string]string) bool {
		ctx := withCacheBuildPace(context.Background(), func(k string) string { return env[k] }, nil)
		return ctx != context.Background()
	}
	if !paced(nil) {
		t.Error("no GOGC or GOMEMLIMIT: the cache build is not paced")
	}
	if paced(map[string]string{"GOGC": "200"}) || paced(map[string]string{"GOMEMLIMIT": "1GiB"}) {
		t.Error("a person's GOGC or GOMEMLIMIT was overridden by the cache-build pace")
	}
}

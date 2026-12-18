package app

// gcbuild.go — the collector's pace while a command builds a store's cache
// from nothing (bug hunt H-284, devco:D-1022). Such a build (a new machine,
// a removed ~/.lore/cache, lore search rebuild, lore doctor's first run)
// reads and writes every row of the store once: on a compacted store of
// 1.26M row files it allocated ~185 MB/s for minutes while keeping
// ~150 MB. Under lore doctor's 256 MB soft limit, and GOGC 50 once a long
// history was replayed (git backend), the collector ran about every
// 100 MB allocated and took 42% of the CPU. While a build runs
// (engine.CacheBuildPace) the heap may grow by what the last collection
// kept, up to cacheBuildRoom, before the next one, and never less than the
// command's own pace allows; the pace the command had comes back when the
// last build ends. Room in proportion to the kept heap: a fixed 384 MB
// raised a 20,000-row store's first doctor from ~310 to ~500 MB for no
// time gained; twice the kept heap put a 126k-row store's first doctor at
// ~800 MB for no time gained either (H-400: as much again). A person's
// GOGC or GOMEMLIMIT wins: no pace is set then.

import (
	"context"
	"runtime/debug"
	"sync"
	"sync/atomic"

	"github.com/thesatellite-ai/lore/engine"
)

// cacheBuildRoom is the most room a cache build gets above what the last
// collection kept (as much as the kept heap, up to this); minBuildRoom the
// least.
const (
	cacheBuildRoom = 384 << 20
	minBuildRoom   = 32 << 20
)

// buildOwnPaceCap is the most of the command's own pace a cache build
// keeps (buildLimitFor): a build may always collect at the command's own
// limit when that is lower, never later than this. Why (bug hunt H-403,
// devco:D-1141): a CLI command's own pace (GOGC 400: a collection when the
// heap is five times what it keeps, up to 2 GiB) is meant for commands of
// a tenth of a second; once lore doctor stopped building the cache of a
// store attached whole, the first lore sql, search or ask built it under
// that pace and peaked at ~1.2 GB on a 120k-row store, where doctor's
// build of the same cache peaked at ~550 MB in the same time.
const buildOwnPaceCap = 256 << 20

// cacheBuilding is set while at least one cache build runs; the live-heap
// follower (gcfollow.go) then sets buildLimitFor.
var cacheBuilding atomic.Bool

// keepBuildRoom makes a command that built a cache from nothing keep, for
// the rest of its run, a soft limit no lower than its percent pace's own
// target (afterBuildLimitFor: GOGC 100, as much room as the heap keeps)
// once the last build ends; the build's percent pace and cores go back.
// Set for lore doctor (paceDoctorGC). Why (bug hunt H-394, devco:D-1132):
// after the first doctor's build from nothing a 1.26M-row store kept
// ~160 MB, just under doctor's 192 MiB floor, so the limit left ~30 MB of
// room while its checks read every row file of the folders the repo does
// not attach and every row's writer fields: the collector ran every few
// dozen MB allocated and took 40-80% of doctor's four cores for the last
// ~45 s. The whole build's room (buildLimitFor) also ended the collector's
// work, but kept ~150 MB more beside the git grep of the writer scan,
// which put lore and its git over 1.5 GB.
var keepBuildRoom atomic.Bool

// builtFromNothing is set when the last cache build of a keepBuildRoom
// command ended: the follower then sets afterBuildLimitFor.
var builtFromNothing atomic.Bool

// keptBuildPace is set when the last cache build of any other command
// ended: the rest of the command runs at the build's pace (percent pace
// off, buildLimitFor after each collection). Why (bug hunt H-403,
// devco:D-1141): the first lore sql on a 1.26M-row store, which builds the
// cache lore doctor no longer builds, kept its heap near twice what it
// held during the build (~600 MB), then went back to the CLI's GOGC 400
// for the lens and the query after it: the heap grew to five times the
// ~230 MB the build left (1.1 GB) and lore peaked at 1.45-1.7 GB. A
// command that built a cache from nothing is a long one; the CLI's pace is
// for commands of a tenth of a second.
var keptBuildPace atomic.Bool

// afterBuildLimitFor is the soft memory limit after a keepBuildRoom
// command's build: its own (limitFor), never below what its percent pace
// would allow (live plus percent of it; -1: off, its own alone).
func afterBuildLimitFor(live, floor int64, percent int) int64 {
	own := limitFor(live, floor)
	if percent < 0 {
		return own
	}
	return max(own, live+live*int64(percent)/100)
}

// buildPace counts the builds running and keeps the GOGC to put back.
var buildPace struct {
	sync.Mutex
	running int
	percent int
}

// buildLimitFor is the soft memory limit while a cache build runs, for a
// heap that keeps live bytes, in a command whose own pace is floor (the
// follower's) and percent (its GOGC before the build; -1: off): where the
// command would collect (the lower of its soft limit and its percent
// target), or live plus as much again (minBuildRoom to cacheBuildRoom of
// room), whichever is higher; the command's own pace counts up to
// buildOwnPaceCap only (H-403). The percent pace is off during the build, so
// this limit alone decides when the collector runs. Why as much again, not
// twice (bug hunt H-400, devco:D-1138): the limit counts only Go's heap,
// and the build's SQLite page caches come on top; with twice the kept heap
// a 126k-row store's first doctor peaked at ~800 MB, with as much again
// ~650 MB in the same time, and a big store's room is cacheBuildRoom
// either way.
func buildLimitFor(live, floor int64, percent int) int64 {
	own := limitFor(live, floor)
	if percent >= 0 {
		own = min(own, live+live*int64(percent)/100)
	}
	return max(min(own, buildOwnPaceCap), live+min(cacheBuildRoom, max(minBuildRoom, live)))
}

// buildPercent is the GOGC the command had before its first running
// build, for the follower.
func buildPercent() int {
	buildPace.Lock()
	defer buildPace.Unlock()
	return buildPace.percent
}

// beginCacheBuild is the engine.CacheBuildPace the CLI installs: it turns
// the collector's percent pace off for the first build that starts (the
// soft limit paces it, buildLimitFor) and returns the end, which puts the
// pace back when the last build ends (the follower sets the limit again
// after the next collection). Without the live-heap follower (a
// person's GOMEMLIMIT) it changes nothing.
func beginCacheBuild() (end func()) {
	return beginCacheBuildPace(buildProcs())
}

// beginCacheBuildPace is beginCacheBuild once the build's cores are set
// (buildProcs); procs ends them, with the pace.
func beginCacheBuildPace(procs func()) (end func()) {
	if heapFloor.Load() <= 0 {
		return procs
	}
	buildPace.Lock()
	if buildPace.running == 0 {
		if keptBuildPace.Load() {
			debug.SetGCPercent(-1) // already off since the last build: the command's own pace stays recorded
		} else {
			buildPace.percent = debug.SetGCPercent(-1)
		}
		if live, ok := liveHeap(); ok { // the room from now, not after the next collection
			debug.SetMemoryLimit(buildLimitFor(live, heapFloor.Load(), buildPace.percent))
		}
		cacheBuilding.Store(true)
	}
	buildPace.running++
	buildPace.Unlock()
	return sync.OnceFunc(func() {
		procs()
		buildPace.Lock()
		defer buildPace.Unlock()
		buildPace.running--
		if buildPace.running == 0 {
			cacheBuilding.Store(false)
			if !keepBuildRoom.Load() { // keptBuildPace: the build's pace to the end of the command
				keptBuildPace.Store(true)
				if live, ok := liveHeap(); ok {
					debug.SetMemoryLimit(buildLimitFor(live, heapFloor.Load(), buildPace.percent))
				}
				return
			}
			debug.SetGCPercent(buildPace.percent) // doctor: its own pace, with afterBuildLimitFor's room
			builtFromNothing.Store(true)
			if live, ok := liveHeap(); ok { // the room from now, not after the next collection
				debug.SetMemoryLimit(afterBuildLimitFor(live, heapFloor.Load(), buildPace.percent))
			}
		}
	})
}

// withCacheBuildPace is ctx carrying cacheBuildPace (none: ctx as it is).
func withCacheBuildPace(ctx context.Context, getenv func(string) string, progress *buildProgress) context.Context {
	p := cacheBuildPace(getenv, progress)
	if p == nil {
		return ctx
	}
	return engine.WithCacheBuildPace(ctx, p)
}

// cacheBuildPace is what a cache build from nothing starts: beginCacheBuild,
// unless the environment chose its own GOGC or GOMEMLIMIT (the person's
// tuning wins), and the progress lines of a build on a terminal (progress;
// nil: none, buildprogress.go), whatever the tuning. nil when neither.
func cacheBuildPace(getenv func(string) string, progress *buildProgress) engine.CacheBuildPace {
	pace := getenv("GOGC") == "" && getenv("GOMEMLIMIT") == ""
	switch {
	case !pace && progress == nil:
		return nil
	case !pace:
		return progress.begin
	case progress == nil:
		return beginCacheBuild
	}
	return func() func() {
		endLines := progress.begin()
		endPace := beginCacheBuild()
		return func() {
			endPace()
			endLines()
		}
	}
}

package app

import (
	"runtime"
	"runtime/debug"
	"testing"

	opsdoctor "github.com/thesatellite-ai/lore/ops/doctor"
)

// TestCapDoctorProcs: `lore doctor` runs on at most min(4, CPUs) cores; a
// lower GOMAXPROCS is kept, and any other command is left alone. Not
// parallel: GOMAXPROCS is the process's.
func TestCapDoctorProcs(t *testing.T) {
	prev := runtime.GOMAXPROCS(0)
	t.Cleanup(func() { runtime.GOMAXPROCS(prev) })

	high := opsdoctor.MaxParallel() + 8
	for _, args := range [][]string{{"doctor"}, {"doctor", "--all"}, {"--json", "doctor", "run", "--all"}} {
		runtime.GOMAXPROCS(high)
		capDoctorProcs(args)
		if got := runtime.GOMAXPROCS(0); got != opsdoctor.MaxParallel() {
			t.Fatalf("lore %v: GOMAXPROCS %d, want %d", args, got, opsdoctor.MaxParallel())
		}
	}
	runtime.GOMAXPROCS(1)
	capDoctorProcs([]string{"doctor", "--all"})
	if got := runtime.GOMAXPROCS(0); got != 1 {
		t.Fatalf("a lower GOMAXPROCS was raised to %d", got)
	}
	runtime.GOMAXPROCS(high)
	capDoctorProcs([]string{"memory", "list"})
	if got := runtime.GOMAXPROCS(0); got != high {
		t.Fatalf("lore memory list: GOMAXPROCS %d, want it left at %d", got, high)
	}
}

// TestPaceDoctorGC (bug hunt H-277, devco:D-1015; H-278, devco:D-1016):
// `lore doctor` collects at the Go default pace under doctorMemLimit, not
// the CLI's gcPercent and gcLimit, so its memory stays near what it keeps;
// GOGC or GOMEMLIMIT set in the environment wins, and any other command
// keeps the CLI's pace. Not parallel: the GC settings are the process's.
func TestPaceDoctorGC(t *testing.T) {
	prev := debug.SetGCPercent(gcPercent)
	prevLimit := debug.SetMemoryLimit(gcLimit)
	prevFloor, prevKeep := heapFloor.Load(), keepBuildRoom.Load()
	t.Cleanup(func() {
		debug.SetGCPercent(prev)
		debug.SetMemoryLimit(prevLimit)
		heapFloor.Store(prevFloor)
		keepBuildRoom.Store(prevKeep)
	})
	none := func(string) string { return "" }
	reset := func() {
		debug.SetGCPercent(gcPercent)
		heapFloor.Store(0)
		debug.SetMemoryLimit(gcLimit)
		keepBuildRoom.Store(false)
	}

	for _, args := range [][]string{{"doctor"}, {"--json", "doctor", "run", "--all"}} {
		reset()
		if p, l := paceDoctorGC(args, none); !p || !l {
			t.Fatalf("lore %v: GC pace set %v, memory limit set %v", args, p, l)
		}
		if !keepBuildRoom.Load() {
			t.Fatalf("lore %v: a cache build's room does not stay after the build (H-394)", args)
		}
		if got := debug.SetGCPercent(gcPercent); got != doctorGCPercent {
			t.Fatalf("lore %v: GC percent %d, want %d", args, got, doctorGCPercent)
		}
		if got := debug.SetMemoryLimit(-1); got != doctorMemLimit {
			t.Fatalf("lore %v: memory limit %d, want %d", args, got, doctorMemLimit)
		}
	}
	reset()
	if p, l := paceDoctorGC([]string{"memory", "list"}, none); p || l || debug.SetGCPercent(gcPercent) != gcPercent || debug.SetMemoryLimit(-1) != gcLimit || keepBuildRoom.Load() {
		t.Fatal("lore memory list: GC pace changed, want the CLI's")
	}
	reset()
	env := map[string]string{"GOGC": "300", "GOMEMLIMIT": "1GiB"}
	if p, l := paceDoctorGC([]string{"doctor"}, func(k string) string { return env[k] }); p || l || keepBuildRoom.Load() {
		t.Fatal("GOGC or GOMEMLIMIT in the environment overridden")
	}
	if debug.SetMemoryLimit(-1) != gcLimit {
		t.Fatal("GOMEMLIMIT in the environment: memory limit changed")
	}
}

// TestCacheBuildGetsTheCoresBack is devco:D-1129 (bug hunt H-391): lore
// doctor's cap of min(4, CPUs) cores also held the cache build of its
// first run, which reads and writes every row: a 1.26M-row store's four
// readers, decoders, cache writer and collector shared four cores for
// minutes. While a build from nothing runs, a capped process uses up to
// buildProcsMax of the cores it had, and the cap is back once the last
// overlapping build ends; an uncapped command is left as it is. Not
// parallel: GOMAXPROCS is the process's.
func TestCacheBuildGetsTheCoresBack(t *testing.T) {
	prev := runtime.GOMAXPROCS(0)
	prevFrom := uncappedProcs.Load()
	t.Cleanup(func() { runtime.GOMAXPROCS(prev); uncappedProcs.Store(prevFrom) })

	capped := opsdoctor.MaxParallel()
	had := buildProcsMax + 8
	runtime.GOMAXPROCS(had)
	uncappedProcs.Store(0)
	capDoctorProcs([]string{"doctor"})
	if got := runtime.GOMAXPROCS(0); got != capped {
		t.Fatalf("doctor: GOMAXPROCS %d, want the cap %d", got, capped)
	}
	endA := buildProcs()
	if got := runtime.GOMAXPROCS(0); got != buildProcsMax {
		t.Fatalf("during a cache build: GOMAXPROCS %d, want %d (the cores the process had, at most buildProcsMax)", got, buildProcsMax)
	}
	endB := buildProcs() // a second build overlapping the first
	endA()
	if got := runtime.GOMAXPROCS(0); got != buildProcsMax {
		t.Fatalf("one of two builds ended: GOMAXPROCS %d, want %d until the last ends", got, buildProcsMax)
	}
	endB()
	endB() // an end called twice changes nothing
	if got := runtime.GOMAXPROCS(0); got != capped {
		t.Fatalf("after the builds: GOMAXPROCS %d, want the cap %d back", got, capped)
	}

	// a process with few cores keeps what it had
	runtime.GOMAXPROCS(capped + 1)
	uncappedProcs.Store(0)
	capDoctorProcs([]string{"doctor"})
	end := buildProcs()
	if got := runtime.GOMAXPROCS(0); got != capped+1 {
		t.Fatalf("a process that had %d cores: GOMAXPROCS %d during the build", capped+1, got)
	}
	end()

	// an uncapped command keeps its cores during a build
	runtime.GOMAXPROCS(had)
	uncappedProcs.Store(0)
	capDoctorProcs([]string{"memory", "list"})
	end = buildProcs()
	if got := runtime.GOMAXPROCS(0); got != had {
		t.Fatalf("lore memory list during a build: GOMAXPROCS %d, want it left at %d", got, had)
	}
	end()
	if got := runtime.GOMAXPROCS(0); got != had {
		t.Fatalf("lore memory list after a build: GOMAXPROCS %d, want %d", got, had)
	}
}

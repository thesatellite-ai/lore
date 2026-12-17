package app

import (
	"runtime"
	"runtime/debug"
	"sync"
	"sync/atomic"

	opsdoctor "github.com/thesatellite-ai/lore/ops/doctor"
)

// doctorCommand is the command whose process is capped to
// opsdoctor.MaxParallel cores.
const doctorCommand = "doctor"

// capDoctorProcs caps the Go scheduler to opsdoctor.MaxParallel (min(4,
// CPUs)) for `lore doctor`, before anything starts: its probes already run
// at most that many at once (wire/setupprobe.go), and the cap keeps the
// rest of the run (cache reads, the garbage collector) on as many cores.
// A lower GOMAXPROCS the person set is kept. Other commands are left as
// they are: a long-lived `lore api` or a store rebuild may use every core.
func capDoctorProcs(args []string) {
	if commandName(args) != doctorCommand {
		return
	}
	if n := opsdoctor.MaxParallel(); runtime.GOMAXPROCS(0) > n {
		uncappedProcs.Store(int32(runtime.GOMAXPROCS(n)))
	}
}

// uncappedProcs is the GOMAXPROCS capDoctorProcs lowered (0: none
// lowered). A cache build from nothing gets the cores back while it runs
// (buildProcs).
var uncappedProcs atomic.Int32

// buildProcsMax bounds the cores a capped command's cache build takes: the
// one cache writer, the store readers (engine refreshReaders, at most
// four), the decoders a chunk ahead and the collector.
const buildProcsMax = 8

// buildProcs is told when a cache build from nothing starts in this
// process and returns its end. Why (bug hunt H-391, devco:D-1129): lore
// doctor's cap of four cores also held its first run's cache build, the
// one part of it that reads and writes every row: on a 1.26M-row store
// the four store readers, the decoders, the cache writer and the
// collector shared four cores for minutes. While a build runs a capped
// process uses up to buildProcsMax of the cores it had; the cap comes back
// when the last build ends, before doctor's own checks.
func buildProcs() (end func()) {
	from := int(uncappedProcs.Load())
	if from == 0 {
		return func() {}
	}
	procsPace.Lock()
	defer procsPace.Unlock()
	if procsPace.running == 0 {
		procsPace.capped = runtime.GOMAXPROCS(max(runtime.GOMAXPROCS(0), min(from, buildProcsMax)))
	}
	procsPace.running++
	return sync.OnceFunc(func() {
		procsPace.Lock()
		defer procsPace.Unlock()
		procsPace.running--
		if procsPace.running == 0 {
			runtime.GOMAXPROCS(procsPace.capped)
		}
	})
}

// procsPace counts the builds running under buildProcs and keeps the cap
// to put back.
var procsPace struct {
	sync.Mutex
	running int
	capped  int
}

// doctorGCPercent is `lore doctor`'s GOGC: the Go default, not the CLI's
// gcPercent. Why (bug hunt H-277, devco:D-1015): gcPercent lets the heap
// grow five times past what a collection keeps, which suits a command of a
// tenth of a second; doctor runs for seconds over every row of every
// attached store, so at 100k commits it kept ~150 MB and peaked at ~1 GB
// RSS. At the Go default it peaks at about twice what it keeps, for ~8%
// more CPU and the same wall time.
const doctorGCPercent = 100

// doctorMemLimit is `lore doctor`'s soft memory limit: the CLI's gcLimit
// (2 GiB) lowered. Why (bug hunt H-278, devco:D-1016): at the Go default
// pace doctor's heap still grew to about twice what it kept (~210 MB kept
// at 100k commits, ~400 MB heap, ~480 MB RSS) because its checks allocate
// fast between collections; under this limit the collector runs earlier
// once the heap nears it (~340 MB RSS, same wall time). It is a floor: a
// store whose doctor keeps more than this gets a limit a quarter above
// what it keeps (followLiveHeap, bug hunt H-280: under the fixed limit a
// 1.26M-row store's doctor spent 45+ minutes collecting). 192 MiB since
// bug hunt H-385 (devco:D-1123): once doctor stopped reading every row of
// the store each run, what it keeps fell well below the limit, and a warm
// doctor's own peak (~310 MB at 100k commits) was the limit plus the
// process's other memory, not its data.
const doctorMemLimit = 192 << 20

// paceDoctorGC sets doctorGCPercent and doctorMemLimit for `lore doctor`
// unless the environment chose its own GOGC or GOMEMLIMIT (the person's
// tuning wins, as with gcDefaults). It reports what it set, for the test.
func paceDoctorGC(args []string, getenv func(string) string) (percent bool, limit bool) {
	if commandName(args) != doctorCommand {
		return false, false
	}
	if getenv("GOGC") == "" {
		debug.SetGCPercent(doctorGCPercent)
		percent = true
	}
	if getenv("GOMEMLIMIT") == "" {
		followLiveHeap(doctorMemLimit) // gcfollow.go: a big store's doctor gets room above what it keeps (H-280)
		limit = true
	}
	// gcbuild.go (H-394): after a cache build from nothing, doctor's checks
	// get as much room as the heap keeps (no build, nothing changes)
	keepBuildRoom.Store(percent && limit)
	return percent, limit
}

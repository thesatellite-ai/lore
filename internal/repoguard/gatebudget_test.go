package repoguard

// gatebudget_test.go — devco D-779: every gate part of a measured suite
// finishes well inside its go test -timeout. The journey catch-all
// (journey-rest, about 210 tests at -parallel 2) and the stories catch-all
// grew past their 15 minutes one test at a time; go test then killed the
// step with about 85 journeys never started, and no gate had run them for
// a day before anyone saw it. Raising a limit only hides the next growth,
// so the guard works on measured times instead.
//
// tests/lib/gate-test-times.tsv holds each test's measured wall seconds
// and whether it runs in parallel (tests/lib/test-times.sh writes it from
// a go test -json run). For every GATE_STEPS step that runs go test on a
// measured suite, the guard estimates the step's wall time the way go test
// schedules it (the serial tests one after another, then the parallel ones
// -parallel at a time, never shorter than the longest of them) and fails
// when that is over 70 % of the step's -timeout. The parallel counted is
// the one the step really gets: its -parallel, but never more than the
// cores its GATE_STEPS line asks of the load budget. The stories catch-all
// ran at -parallel 8 on a 4-core share; counted at 8 it looked like 6m38s
// (44 %), and it took 866 s of its 900 in the gate (devco D-784): on a
// full gate the other steps hold every other core, so tests past the
// step's share wait for a core instead of running beside each other.
// Counted that way it was 9m44s, still under 70 %: the table's times come
// from a quieter machine than a full gate, so each step's count is also
// multiplied by its gate slowdown, how much slower than counted it really
// ran in a full gate: its suite's (gateSlowdown), or its own where it ran
// far from the suite's (stepSlowdown, devco D-811). A test with no row counts
// as its suite's mean, so a new test is in the sum the day it is added;
// re-measure (test-times.sh) when many are new. The fix for a failure is
// to split the part (another test:<suite>:<part> task with its own -run,
// its GATE_STEPS line, and its pattern in the catch-all's -skip) or to
// raise its PARALLEL and the cores of its GATE_STEPS line together when
// its tests allow it, never to raise the timeout alone. The limit is before the machine factor (tests/lib/testtime.sh),
// which every part keeps.

import (
	"bufio"
	"bytes"
	"cmp"
	"fmt"
	"go/build/constraint"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// budgetShare is the part of a step's -timeout its measured tests may
// fill: the rest is room for a slower day (the gate's load swings from 60
// to over 150 on the gate server, and every step slows with it).
const budgetShare = 0.70

// roomShare is how full a step may be after a test is moved into it, the
// fill the parts are balanced to (devco D-1088). The stories catch-all sat
// at 98 % of the 70 % bar, so every new story that landed there failed the
// full gate (H-344, H-349) and its fixer had to guess which part could take
// it; a move that only fills the next part to the bar starts that again.
const roomShare = 0.60

// gateSlowdown is, per measured suite, how much slower than the guard's
// count its gate parts really ran in a full gate: the step's wall in the
// gate's timings (tmp/check/timings.tsv, or the ✓ lines of its log) over
// the step's estimate (go test -v -run TestGateStepsFitTheirTimeout ./internal/repoguard/
// prints it), the worst part of the suite, rounded up. A suite not listed
// counts at 1; a step in stepSlowdown counts at its own factor instead.
// Raise it when a gate shows a part slower than counted; lower it only
// after re-measuring the suite (tests/lib/test-times.sh).
// Measured in the gate of dev 64ce92d8 (devco D-784): the journey parts
// took 0.6 to 0.8 of their count (journey-rest-ah 255 s of 433 s,
// journey-rest-in 239 s of 381 s, journey-teamlead 226 s of 276 s), so
// they stay at 1. Measured in the gate of dev 218fb420 at load mean 154
// (devco D-811): the stories parts that are many tests ran about 3.3
// times their count (the stories catch-all 891 s of 266 s, stories-ww
// 447 s of 134 s, the A-to-O part past 900 s of 317 s), so the suite
// counts at 3.4. Their count is capped at the cores of the step's
// GATE_STEPS line, and on a box that busy each of those cores is shared
// about three ways.
var gateSlowdown = map[string]float64{"tests/stories": 3.4}

// stepSlowdown is a gate step's own factor where it ran far from its
// suite's (devco D-811), by GATE_STEPS name. Story WW's two matrices are
// one top-level test each whose places run as parallel subtests: the
// table's time is already the whole matrix side by side, so a busy box
// slows them much less than the suite's many-test parts (in the same gate
// stories-ww-writes took 545 s of 366 s counted, 1.49, and
// stories-ww-stand 232 s of 268 s, 0.87). A split or new step is not
// listed and counts at its suite's factor, the safe one, until a gate
// measures it; TestGateStepsFitTheirTimeout fails when a name here is no
// longer a step on a measured suite.
var stepSlowdown = map[string]float64{"stories-ww-writes": 1.5, "stories-ww-stand": 1.5}

// slowdowns is the factor every step is counted at: a step's own
// (stepSlowdown) when it has one, else its suite's (gateSlowdown).
type slowdowns struct {
	suite map[string]float64 // suite folder → factor
	step  map[string]float64 // GATE_STEPS name → factor, over the suite's
}

// of is sel's factor, never under 1.
func (s slowdowns) of(sel gateSelector) float64 {
	if f, ok := s.step[sel.step]; ok {
		return max(f, 1)
	}
	return max(s.suite[sel.dir], 1)
}

// gateSlowdowns is the factor table the real guard counts with.
var gateSlowdowns = slowdowns{suite: gateSlowdown, step: stepSlowdown}

// staleStepSlowdowns lists every stepSlowdown name that is no longer a
// gate step on a measured suite: a renamed or split step would otherwise
// lose its measured factor without a word, and the name would sit there
// for a step that may come back with other tests.
func staleStepSlowdowns(sels []gateSelector, times map[string]map[string]testTime, step map[string]float64) []string {
	var out []string
	for name := range step {
		if !slices.ContainsFunc(sels, func(s gateSelector) bool { _, ok := times[s.dir]; return ok && s.step == name }) {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

// measuredSuites must have rows in the table: the two suites whose gate
// parts outgrew their limit (D-779). A suite with rows is checked whether
// listed here or not.
var measuredSuites = []string{"tests/journeys", "tests/stories"}

// gateTestTimes is the measured table, from the repo root.
var gateTestTimes = filepath.Join(repoRoot, "tests", "lib", "gate-test-times.tsv")

// testTime is one measured top-level test.
type testTime struct {
	secs     float64
	parallel bool
}

// readTestTimes parses the table: suite folder → test name → time.
func readTestTimes(t *testing.T, text string) map[string]map[string]testTime {
	t.Helper()
	out := map[string]map[string]testTime{}
	sc := bufio.NewScanner(strings.NewReader(text))
	for n := 1; sc.Scan(); n++ {
		line := sc.Text()
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Split(line, "\t")
		if len(f) != 4 || (f[3] != "parallel" && f[3] != "serial") {
			t.Fatalf("%s:%d: want <suite> <test> <seconds> parallel|serial, tab-separated: %q", gateTestTimes, n, line)
		}
		secs, err := strconv.ParseFloat(f[2], 64)
		if err != nil || secs < 0 {
			t.Fatalf("%s:%d: bad seconds %q", gateTestTimes, n, f[2])
		}
		if out[f[0]] == nil {
			out[f[0]] = map[string]testTime{}
		}
		out[f[0]][f[1]] = testTime{secs: secs, parallel: f[3] == "parallel"}
	}
	return out
}

// stepEstimate is a gate step's estimated wall time on a measured suite.
type stepEstimate struct {
	step       string
	wall       time.Duration
	timeout    time.Duration
	tests      int
	unmeasured int
	longest    []string // the five longest tests, "Name 123s"
}

// estimate adds up the tests sel runs, as go test schedules them: every
// serial top-level test first, one after another, then the parallel ones
// at most effectiveParallel(sel) at a time (a perfect packing, but never
// shorter than the longest one), times slow, the step's gate slowdown
// (slowdowns.of; under 1 counts as 1). tests are the suite's test names.
func estimate(sel gateSelector, tests []string, times map[string]testTime, slow float64) stepEstimate {
	return estimateOf(sel, selectedBy(sel, tests), times, slow)
}

// selectedBy is the names of tests that sel runs, in their order.
func selectedBy(sel gateSelector, tests []string) []string {
	var out []string
	for _, name := range tests {
		if sel.selects(name) {
			out = append(out, name)
		}
	}
	return out
}

// estimateOf is estimate over names sel is taken to run, whether its
// filter picks them or not: the guard's what-if when it weighs moving a
// test from one part to another (roomFor).
func estimateOf(sel gateSelector, names []string, times map[string]testTime, slow float64) stepEstimate {
	mean := suiteMean(times)
	par := effectiveParallel(sel)
	e := stepEstimate{step: sel.step, timeout: sel.timeout}
	var serial, parSum, parMax float64
	type named struct {
		name string
		secs float64
	}
	var run []named
	for _, name := range names {
		e.tests++
		tt, ok := times[name]
		if !ok {
			e.unmeasured++
			tt = testTime{secs: mean, parallel: true}
		}
		run = append(run, named{name, tt.secs})
		if tt.parallel {
			parSum += tt.secs
			parMax = max(parMax, tt.secs)
		} else {
			serial += tt.secs
		}
	}
	secs := (serial + max(parMax, parSum/float64(par))) * max(slow, 1)
	e.wall = time.Duration(secs * float64(time.Second)).Round(time.Second)
	slices.SortFunc(run, func(a, b named) int { return cmp.Compare(b.secs, a.secs) })
	for _, r := range run[:min(5, len(run))] {
		e.longest = append(e.longest, fmt.Sprintf("%s %.0fs", r.name, r.secs))
	}
	return e
}

// suiteMean is the mean measured time of a suite's tests, what a test
// with no row counts as.
func suiteMean(times map[string]testTime) float64 {
	var mean float64
	for _, tt := range times {
		mean += tt.secs
	}
	if len(times) > 0 {
		mean /= float64(len(times))
	}
	return mean
}

// roomFor says where the tests of an over-full step can go (devco
// D-1088): the fixer of a new story used to read the estimates and guess
// a part and a name for it. The tests with no row first (the new ones,
// counted at the suite's mean), then the longest, each test is offered to
// the other step on the suite that still fits roomShare of its -timeout
// with it and with the moves already offered, until the step fits
// budgetShare again. Of the steps with room it takes the one whose rename
// changes the name least, then the emptiest; each offer names a test name
// that only that step's filter picks, so the rename alone moves the test.
// It says so when no step has room: then a new part is due.
func roomFor(over gateSelector, sels []gateSelector, suiteTests map[string][]string, times map[string]map[string]testTime, slow slowdowns) []string {
	tests := suiteTests[over.dir]
	tt := times[over.dir]
	mean := suiteMean(tt)
	secsOf := func(name string) float64 {
		if r, ok := tt[name]; ok {
			return r.secs
		}
		return mean
	}
	left := selectedBy(over, tests)
	order := slices.Clone(left)
	measured := func(name string) bool { _, ok := tt[name]; return ok }
	slices.SortStableFunc(order, func(a, b string) int {
		if ma, mb := measured(a), measured(b); ma != mb {
			if mb {
				return -1
			}
			return 1
		}
		return cmp.Compare(secsOf(b), secsOf(a))
	})
	// added is what each target has been offered so far.
	added := map[string][]string{}
	var out []string
	limit := time.Duration(float64(over.timeout) * budgetShare)
	var homeless []string
	for _, name := range order {
		if estimateOf(over, left, tt, slow.of(over)).wall <= limit {
			break
		}
		type offer struct {
			to            gateSelector
			newName       string
			before, after time.Duration
			fill          float64 // after over to's -timeout
		}
		var best *offer
		for _, to := range sels {
			if to.dir != over.dir || to.step == over.step || to.timeout <= 0 {
				continue
			}
			names := append(selectedBy(to, tests), added[to.step]...)
			after := estimateOf(to, append(slices.Clone(names), name), tt, slow.of(to)).wall
			if after > time.Duration(float64(to.timeout)*roomShare) {
				continue
			}
			newName := renameInto(name, to, sels, tests)
			if newName == "" {
				continue
			}
			o := offer{to: to, newName: newName, before: estimateOf(to, names, tt, slow.of(to)).wall, after: after, fill: float64(after) / float64(to.timeout)}
			if best == nil || len(o.newName) < len(best.newName) || (len(o.newName) == len(best.newName) && o.fill < best.fill) {
				best = &o
			}
		}
		if best == nil {
			homeless = append(homeless, fmt.Sprintf("%s (%.0fs)", name, secsOf(name)))
			continue
		}
		added[best.to.step] = append(added[best.to.step], name)
		left = slices.DeleteFunc(left, func(n string) bool { return n == name })
		out = append(out, fmt.Sprintf("move %s (%.0fs) to %s, %s of its %s now and %s with it: rename it %s (%s picks it, no other step does)",
			name, secsOf(name), best.to.step, best.before, best.to.timeout, best.after, best.newName, best.to.filter()))
	}
	if rest := estimateOf(over, left, tt, slow.of(over)); rest.wall > limit {
		out = append(out, fmt.Sprintf("no step on %s has room under %.0f%% of its -timeout for %s, and %s still needs %s after the moves above: add a part",
			over.dir, roomShare*100, strings.Join(homeless, ", "), over.step, rest.wall))
	}
	return out
}

// renameInto is the shortest test name that keeps as much of name as it
// can and that to's filter runs while no other step on the suite does,
// "" when it finds none. It is built from the names to already runs: one
// of their prefixes, longer than the part it shares with name, then the
// rest of name (TestStoryWMore into a part run by '^TestStory[A-N]'
// becomes TestStoryAWMore).
func renameInto(name string, to gateSelector, sels []gateSelector, tests []string) string {
	taken := map[string]bool{}
	for _, n := range tests {
		taken[n] = true
	}
	only := func(cand string) bool {
		if taken[cand] || !to.selects(cand) {
			return false
		}
		return !slices.ContainsFunc(sels, func(s gateSelector) bool {
			return s.dir == to.dir && s.step != to.step && s.selects(cand)
		})
	}
	best, bestShared := "", -1
	for _, n := range selectedBy(to, tests) {
		shared := commonPrefixLen(name, n)
		for k := shared + 1; k <= len(n); k++ {
			cand := n[:k] + name[shared:]
			if !only(cand) {
				continue
			}
			if shared > bestShared || (shared == bestShared && (len(cand) < len(best) || (len(cand) == len(best) && cand < best))) {
				best, bestShared = cand, shared
			}
			break
		}
	}
	return best
}

// commonPrefixLen is how many leading bytes a and b share.
func commonPrefixLen(a, b string) int {
	n := 0
	for n < len(a) && n < len(b) && a[n] == b[n] {
		n++
	}
	return n
}

// filter is sel's go test -run and -skip as the Taskfile gives them, "every
// test" when it has neither.
func (s gateSelector) filter() string {
	var f []string
	if s.run != nil {
		f = append(f, "-run '"+s.run.String()+"'")
	}
	if s.skip != nil {
		f = append(f, "-skip '"+s.skip.String()+"'")
	}
	if len(f) == 0 {
		return "every test"
	}
	return strings.Join(f, " ")
}

// effectiveParallel is how many of sel's tests run side by side on a full
// gate: its -parallel, capped at the cores its GATE_STEPS line asks for
// (devco D-784), and 1 when it gives no -parallel (counted at its slowest).
func effectiveParallel(sel gateSelector) int {
	par := sel.parallel
	if sel.cores > 0 && sel.cores < par {
		par = sel.cores
	}
	return max(par, 1)
}

// overBudget lists every step on a measured suite whose estimate is over
// budgetShare of its timeout, or that has no -timeout to hold it to.
func overBudget(sels []gateSelector, suiteTests map[string][]string, times map[string]map[string]testTime, slow slowdowns) []string {
	var out []string
	for _, sel := range sels {
		tt, ok := times[sel.dir]
		if !ok {
			continue
		}
		e := estimate(sel, suiteTests[sel.dir], tt, slow.of(sel))
		if e.tests == 0 {
			continue
		}
		if e.timeout <= 0 {
			out = append(out, fmt.Sprintf("%s runs %d tests of %s with no -timeout: give it one (through tests/lib/testtime.sh)", e.step, e.tests, sel.dir))
			continue
		}
		limit := time.Duration(float64(e.timeout) * budgetShare)
		if e.wall <= limit {
			continue
		}
		msg := fmt.Sprintf("%s: %d tests of %s (%d not measured, counted at the suite's mean) need about %s at -parallel %d (%d cores, gate slowdown %.2g), over %.0f%% of its %s -timeout (%s); longest: %s",
			e.step, e.tests, sel.dir, e.unmeasured, e.wall, sel.parallel, sel.cores, slow.of(sel), budgetShare*100, e.timeout, limit.Round(time.Second), strings.Join(e.longest, ", "))
		msg += ". Move tests to a step with room (a rename its filter picks), split the part (a test:<suite>:<part> task with its own -run, a GATE_STEPS line, its pattern in the catch-all's -skip) or raise its PARALLEL with its cores; never the timeout alone (devco D-779)"
		if moves := roomFor(sel, sels, suiteTests, times, slow); len(moves) > 0 {
			msg += ". Where its tests fit (each step at most " + strconv.Itoa(int(roomShare*100)) + "% of its -timeout after the move, devco D-1088):\n  " + strings.Join(moves, "\n  ")
		}
		out = append(out, msg)
	}
	return out
}

// unmeasuredSteps lists every step on a measured suite where more than
// half of the tests it runs have no row (a part made of a single
// unmeasured test included). The suite mean stands in for one new test,
// not for a whole part: the persona parts (journey-teamlead and the
// rest) were never measured, so the guard counted journey-teamlead's 15
// tests at the mean, about 1m53s, while it really took 367 s (devco
// D-783). Such a step is measured with its own go test -json run before
// its estimate means anything.
func unmeasuredSteps(sels []gateSelector, suiteTests map[string][]string, times map[string]map[string]testTime) []string {
	var out []string
	for _, sel := range sels {
		tt, ok := times[sel.dir]
		if !ok {
			continue
		}
		e := estimate(sel, suiteTests[sel.dir], tt, 1)
		if e.tests == 0 || e.unmeasured*2 <= e.tests {
			continue
		}
		out = append(out, fmt.Sprintf("%s: %d of its %d tests of %s have no measured time, so its estimate (%s) is the suite's mean, not the part: measure it (go test -json with the part's -run, then tests/lib/test-times.sh %s <file>)",
			e.step, e.unmeasured, e.tests, sel.dir, e.wall, sel.dir))
	}
	return out
}

// TestGateStepsFitTheirTimeout is the D-779 guard on the real Taskfile
// and the measured table.
func TestGateStepsFitTheirTimeout(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(loreTaskfile)
	if err != nil {
		t.Fatal(err)
	}
	table, err := os.ReadFile(gateTestTimes)
	if err != nil {
		t.Fatalf("%v: the gate's measured test times are missing (tests/lib/test-times.sh writes them)", err)
	}
	times := readTestTimes(t, string(table))
	suiteTests := map[string][]string{}
	for _, tc := range taggedSuiteTests(t) {
		suiteTests[tc.dir] = append(suiteTests[tc.dir], tc.name)
	}
	for _, dir := range measuredSuites {
		if len(times[dir]) < len(suiteTests[dir])/2 {
			t.Errorf("%s has %d measured tests of %d: re-measure it (go test -json, then tests/lib/test-times.sh %s <file>)", dir, len(times[dir]), len(suiteTests[dir]), dir)
		}
	}
	sels := gateSelectors(t, raw)
	for _, dir := range measuredSuites {
		if !slices.ContainsFunc(sels, func(s gateSelector) bool { return s.dir == dir && s.timeout > 0 && s.parallel > 0 }) {
			t.Errorf("no gate step on %s was read with its -parallel and -timeout: the Taskfile parser no longer reads them", dir)
		}
	}
	// go test -v shows every measured step's estimate, the numbers to
	// read when re-balancing the parts.
	for _, sel := range sels {
		if tt, ok := times[sel.dir]; ok {
			e := estimate(sel, suiteTests[sel.dir], tt, gateSlowdowns.of(sel))
			t.Logf("%-18s %3d tests  about %-6s of %s at -parallel %d on %d cores, slowdown %.2g", e.step, e.tests, e.wall, e.timeout, sel.parallel, sel.cores, gateSlowdowns.of(sel))
		}
	}
	for _, msg := range unmeasuredSteps(sels, suiteTests, times) {
		t.Errorf("%s (devco D-783)", msg)
	}
	for _, name := range staleStepSlowdowns(sels, times, stepSlowdown) {
		t.Errorf("stepSlowdown names %s, which is no gate step on a measured suite: rename it with its step, or drop it (devco D-811)", name)
	}
	for _, msg := range overBudget(sels, suiteTests, times, gateSlowdowns) {
		t.Error(msg)
	}
}

// TestGateBudgetBites: a catch-all part at -parallel 2 whose tests fill
// more than 70 % of its 15 minutes is flagged, a test with no row counts at
// the suite's mean, and the same tests split over two parts pass.
func TestGateBudgetBites(t *testing.T) {
	t.Parallel()
	var tests []string
	times := map[string]testTime{}
	for i := range 20 {
		name := fmt.Sprintf("TestJourneyCase%02d", i)
		tests = append(tests, name)
		times[name] = testTime{secs: 61, parallel: true}
	}
	tests = append(tests, "TestJourneyNew") // no row: counts as the mean, 61 s
	all := map[string]map[string]testTime{"tests/journeys": times}
	suite := map[string][]string{"tests/journeys": tests}

	one := []byte(`vars:
  GATE_STEPS: |
    journey-rest  2  test:journeys:rest PARALLEL=2
tasks:
  test:journeys:part:
    cmds:
      - "go test -tags journeys -count=1 -parallel {{.PARALLEL | default 16}} -timeout $({{.TEST_TIME}} 15m) {{.FILTER}} ./tests/journeys/"
  test:journeys:rest:
    cmds:
      - task: test:journeys:part
        vars: {PART: rest, FILTER: "-skip '^TestFrame'"}
`)
	sels := gateSelectors(t, one)
	if len(sels) != 1 || sels[0].parallel != 2 || sels[0].timeout != 15*time.Minute {
		t.Fatalf("the step line's PARALLEL and the part's -timeout must be read: %+v", sels)
	}
	// 21 tests x 61 s at -parallel 2 = 640 s, over 70 % of 900 s (630 s);
	// the 20 measured ones alone (610 s) fit, so the unmeasured test tips it.
	got := overBudget(sels, suite, all, slowdowns{})
	if len(got) != 1 || !strings.Contains(got[0], "journey-rest") || !strings.Contains(got[0], "1 not measured") {
		t.Fatalf("an over-full part must be flagged naming the unmeasured test: %v", got)
	}
	times["TestJourneyNew"] = testTime{secs: 1, parallel: true}
	if got := overBudget(sels, suite, all, slowdowns{}); len(got) != 0 {
		t.Fatalf("(20 x 61 s + 1 s) / 2 = 611 s fits 630 s: %v", got)
	}
	times["TestJourneyNew"] = testTime{secs: 120, parallel: false}
	if got := overBudget(sels, suite, all, slowdowns{}); len(got) != 1 {
		t.Fatalf("a serial test adds its whole time (120 + 610 s): %v", got)
	}

	split := []byte(`vars:
  GATE_STEPS: |
    journey-rest-a  2  test:journeys:rest-a PARALLEL=2
    journey-rest    2  test:journeys:rest PARALLEL=2
tasks:
  test:journeys:part:
    cmds:
      - "go test -tags journeys -count=1 -parallel {{.PARALLEL | default 16}} -timeout $({{.TEST_TIME}} 15m) {{.FILTER}} ./tests/journeys/"
  test:journeys:rest-a:
    cmds:
      - task: test:journeys:part
        vars: {PART: rest-a, FILTER: "-run '^TestJourneyCase0'"}
  test:journeys:rest:
    cmds:
      - task: test:journeys:part
        vars: {PART: rest, FILTER: "-skip '^Test(Frame|JourneyCase0)'"}
`)
	if got := overBudget(gateSelectors(t, split), suite, all, slowdowns{}); len(got) != 0 {
		t.Fatalf("the same tests over two parts fit: %v", got)
	}

	// A part whose tests mostly have no row is flagged as unmeasured,
	// even when the suite mean makes it look small (devco D-783: the
	// persona parts counted at the mean); one new test in a measured part
	// is not.
	persona := []byte(`vars:
  GATE_STEPS: |
    journey-teamlead  3  test:journeys:teamlead PARALLEL=2
    journey-rest      3  test:journeys:rest PARALLEL=3
tasks:
  test:journeys:part:
    cmds:
      - "go test -tags journeys -count=1 -parallel {{.PARALLEL | default 16}} -timeout $({{.TEST_TIME}} 15m) {{.FILTER}} ./tests/journeys/"
  test:journeys:teamlead:
    cmds:
      - task: test:journeys:part
        vars: {PART: teamlead, FILTER: "-run '^TestJourneyTeamLead'"}
  test:journeys:rest:
    cmds:
      - task: test:journeys:part
        vars: {PART: rest, FILTER: "-skip '^Test(Frame|JourneyTeamLead)'"}
`)
	personaTests := append(slices.Clone(tests), "TestJourneyTeamLeadA", "TestJourneyTeamLeadB", "TestJourneyTeamLeadC")
	personaSuite := map[string][]string{"tests/journeys": personaTests}
	got = unmeasuredSteps(gateSelectors(t, persona), personaSuite, all)
	if len(got) != 1 || !strings.HasPrefix(got[0], "journey-teamlead: 3 of its 3 tests") {
		t.Fatalf("a part with no measured test must be flagged, the catch-all with one new test not: %v", got)
	}
	for _, n := range []string{"TestJourneyTeamLeadA", "TestJourneyTeamLeadB"} {
		times[n] = testTime{secs: 120, parallel: false}
	}
	if got := unmeasuredSteps(gateSelectors(t, persona), personaSuite, all); len(got) != 0 {
		t.Fatalf("2 of 3 measured is enough: %v", got)
	}

	// A step counts at the cores of its GATE_STEPS line when they are
	// fewer than its -parallel (devco D-784): the stories catch-all at
	// -parallel 8 on 4 cores. 20 tests x 61 s fit at -parallel 2 on 2
	// cores (610 s) but not at -parallel 8 on 1 core (1220 s), which the
	// old count (-parallel only) let through at 153 s.
	times["TestJourneyNew"] = testTime{secs: 1, parallel: true}
	narrow := bytes.Replace(one, []byte("journey-rest  2  test:journeys:rest PARALLEL=2"), []byte("journey-rest  1  test:journeys:rest PARALLEL=8"), 1)
	if sels := gateSelectors(t, narrow); len(sels) != 1 || sels[0].cores != 1 || sels[0].parallel != 8 {
		t.Fatalf("the step line's cores and PARALLEL must be read: %+v", sels)
	}
	if got := overBudget(gateSelectors(t, narrow), suite, all, slowdowns{}); len(got) != 1 || !strings.Contains(got[0], "-parallel 8 (1 cores,") {
		t.Fatalf("a part with -parallel 8 on 1 core runs its tests one at a time and must be flagged: %v", got)
	}
	if got := overBudget(gateSelectors(t, one), suite, all, slowdowns{}); len(got) != 0 {
		t.Fatalf("-parallel 2 on 2 cores (611 s) fits 630 s: %v", got)
	}
	// The suite's gate slowdown multiplies the count: the same 611 s at
	// 1.5 (a suite whose parts ran half again slower in a full gate than
	// counted, as the stories did in devco D-784) is 917 s, over 630 s.
	slow := slowdowns{suite: map[string]float64{"tests/journeys": 1.5}}
	if got := overBudget(gateSelectors(t, one), suite, all, slow); len(got) != 1 || !strings.Contains(got[0], "gate slowdown 1.5") {
		t.Fatalf("a suite's gate slowdown must count: %v", got)
	}
	if got := overBudget(gateSelectors(t, split), suite, all, slow); len(got) != 0 {
		t.Fatalf("split over two parts, each part fits even at 1.5: %v", got)
	}

	// A step's own slowdown wins over its suite's (devco D-811): in a busy
	// gate the stories' many-test parts ran 3.3 times their count while
	// story WW's matrices ran 1.5 times, which one factor per suite cannot
	// hold. Each split part here counts 305 s; at the old suite factor 1.5
	// (458 s) both fit 630 s, at the measured 3.4 (1037 s) both are over,
	// and the part with its own measured 1.5 fits again while the other,
	// at its suite's factor, is flagged.
	splitSels := gateSelectors(t, split)
	old := slowdowns{suite: map[string]float64{"tests/journeys": 1.5}}
	if got := overBudget(splitSels, suite, all, old); len(got) != 0 {
		t.Fatalf("at the old suite factor 1.5 each part fits: %v", got)
	}
	perStep := slowdowns{suite: map[string]float64{"tests/journeys": 3.4}, step: map[string]float64{"journey-rest-a": 1.5}}
	got = overBudget(splitSels, suite, all, perStep)
	if len(got) != 1 || !strings.HasPrefix(got[0], "journey-rest:") || !strings.Contains(got[0], "gate slowdown 3.4") {
		t.Fatalf("the part with no factor of its own counts at its suite's 3.4 and is flagged, the part with its own 1.5 is not: %v", got)
	}
	if f := perStep.of(splitSels[0]); f != 1.5 {
		t.Fatalf("journey-rest-a counts at its own 1.5, got %v", f)
	}
	if f := (slowdowns{step: map[string]float64{"journey-rest-a": 0.8}}).of(splitSels[0]); f != 1 {
		t.Fatalf("a factor under 1 counts as 1, got %v", f)
	}
	// A step factor whose step was renamed or split away is reported, so a
	// measured factor never silently stops applying.
	if got := staleStepSlowdowns(splitSels, all, map[string]float64{"journey-rest-a": 1.5, "journey-gone": 1.5}); !slices.Equal(got, []string{"journey-gone"}) {
		t.Fatalf("want only journey-gone reported as stale: %v", got)
	}

	// The default of {{.PARALLEL | default N}} stands in when the step
	// sets none, and a part that passes PARALLEL on keeps the step's.
	dflt := []byte(`vars:
  GATE_STEPS: |
    stories-ww  3  test:stories:ww PARALLEL=6
    stories     4  test:stories:rest
tasks:
  test:stories:part:
    cmds:
      - "go test -tags 'stories journeys' -count=1 -parallel {{.PARALLEL | default 8}} -timeout $({{.TEST_TIME}} 15m) {{.FILTER}} ./tests/stories/"
  test:stories:ww:
    cmds:
      - task: test:stories:part
        vars: {PART: ww, FILTER: "-run '^TestStoryWW'", PARALLEL: "{{.PARALLEL}}"}
  test:stories:rest:
    cmds:
      - task: test:stories:part
        vars: {PART: rest, FILTER: "-skip '^TestStoryWW'", PARALLEL: "{{.PARALLEL}}"}
`)
	sels = gateSelectors(t, dflt)
	if len(sels) != 2 || sels[0].parallel != 6 || sels[1].parallel != 8 {
		t.Fatalf("want -parallel 6 from the step line and 8 from the default: %+v", sels)
	}
}

// TestGateBudgetNamesRoom: an over-full part's failure names the part
// with room and a test name only that part picks (devco D-1088), so the
// fixer of a new story renames it once instead of guessing; a part that
// the move would fill past roomShare is not offered, and with no room
// anywhere the failure says a new part is due.
func TestGateBudgetNamesRoom(t *testing.T) {
	t.Parallel()
	raw := []byte(`vars:
  GATE_STEPS: |
    stories     4  test:stories:rest PARALLEL=8
    stories-an  4  test:stories:an PARALLEL=8
    stories-o   4  test:stories:o PARALLEL=8
tasks:
  test:stories:part:
    cmds:
      - "go test -tags 'stories journeys' -count=1 -parallel {{.PARALLEL | default 8}} -timeout $({{.TEST_TIME}} 15m) {{.FILTER}} ./tests/stories/"
  test:stories:rest:
    cmds:
      - task: test:stories:part
        vars: {PART: rest, FILTER: "-skip '^TestStory[A-O]'", PARALLEL: "{{.PARALLEL}}"}
  test:stories:an:
    cmds:
      - task: test:stories:part
        vars: {PART: an, FILTER: "-run '^TestStory[A-N]'", PARALLEL: "{{.PARALLEL}}"}
  test:stories:o:
    cmds:
      - task: test:stories:part
        vars: {PART: o, FILTER: "-run '^TestStoryO'", PARALLEL: "{{.PARALLEL}}"}
`)
	sels := gateSelectors(t, raw)
	// The catch-all: 400 + 250 s of serial stories, over 630 s (70 % of
	// 15 m). stories-an: 100 s, so the 400 s story leaves it at 500 s, under
	// 540 s (60 %). stories-o: 500 s, full.
	times := map[string]testTime{
		"TestStoryWBig":  {secs: 400},
		"TestStoryWMid":  {secs: 250},
		"TestStoryAOne":  {secs: 100},
		"TestStoryOFull": {secs: 500},
	}
	tests := []string{"TestStoryWBig", "TestStoryWMid", "TestStoryAOne", "TestStoryOFull"}
	suite := map[string][]string{"tests/stories": tests}
	all := map[string]map[string]testTime{"tests/stories": times}
	got := overBudget(sels, suite, all, slowdowns{})
	if len(got) != 1 || !strings.HasPrefix(got[0], "stories:") {
		t.Fatalf("the catch-all alone is over: %v", got)
	}
	want := "move TestStoryWBig (400s) to stories-an, 1m40s of its 15m0s now and 8m20s with it: rename it TestStoryAWBig (-run '^TestStory[A-N]' picks it, no other step does)"
	if !strings.Contains(got[0], want) {
		t.Fatalf("the failure must name stories-an and the rename that moves the story there:\nwant %s\n got %s", want, got[0])
	}
	if strings.Contains(got[0], "TestStoryWMid") && strings.Contains(got[0], "move TestStoryWMid") {
		t.Fatalf("one move brings the catch-all to 250 s, no second one is offered: %s", got[0])
	}
	// A story too long for any part is passed over for a shorter one that
	// fits: with the 400 s story at 700 s, the 250 s one goes to stories-an
	// (350 s) and the catch-all is still over, which the failure says.
	times["TestStoryWBig"] = testTime{secs: 700}
	got = overBudget(sels, suite, all, slowdowns{})
	if len(got) != 1 || !strings.Contains(got[0], "move TestStoryWMid (250s) to stories-an") || !strings.Contains(got[0], "room under 60% of its -timeout for TestStoryWBig (700s), and stories still needs 11m40s") {
		t.Fatalf("the shorter story must be offered and the rest reported: %v", got)
	}
	times["TestStoryWBig"] = testTime{secs: 400}
	// The name offered is picked by stories-an alone.
	for _, s := range sels {
		if s.selects("TestStoryAWBig") != (s.step == "stories-an") {
			t.Fatalf("TestStoryAWBig must run in stories-an only, %s says %v", s.step, s.selects("TestStoryAWBig"))
		}
	}
	// Into a catch-all (a -skip only), the rename keeps the story's family.
	if got := renameInto("TestStoryOFull", sels[0], sels, tests); got != "TestStoryWOFull" {
		t.Fatalf("into the catch-all: want TestStoryWOFull, got %q", got)
	}
	// stories-an at 300 s would be 700 s with the story, past 540 s: no step
	// has room, and the failure says a part is due.
	times["TestStoryAOne"] = testTime{secs: 300}
	got = overBudget(sels, suite, all, slowdowns{})
	if len(got) != 1 || !strings.Contains(got[0], "no step on tests/stories has room under 60% of its -timeout for TestStoryWBig (400s), TestStoryWMid (250s), and stories still needs 10m50s after the moves above: add a part") || strings.Contains(got[0], "rename it Test") {
		t.Fatalf("with no room anywhere the failure must say so and offer no move: %v", got)
	}

	// The story that tipped the part over is the new one, with no row: it
	// is offered first, before the longer measured ones (the H-344 and
	// H-349 fixers had to move their own new story), here to stories-an
	// (100 s, and the new story at the suite's mean of 312.5 s).
	times["TestStoryAOne"] = testTime{secs: 100}
	times["TestStoryWMid"] = testTime{secs: 220}
	withNew := append(slices.Clone(tests), "TestStoryWNew")
	got = overBudget(sels, map[string][]string{"tests/stories": withNew}, all, slowdowns{})
	if len(got) != 1 || !strings.Contains(got[0], "\n  move TestStoryWNew (") || !strings.Contains(got[0], "rename it TestStoryAWNew ") {
		t.Fatalf("the unmeasured story must be the first offered: %v", got)
	}
}

// TestGateRunTwiceBites: a story two parts both pick is flagged with both
// parts (devco D-1088), the race re-run of teame2e is not.
func TestGateRunTwiceBites(t *testing.T) {
	t.Parallel()
	raw := []byte(`vars:
  GATE_STEPS: |
    stories-an  4  test:stories:an
    stories     4  test:stories:rest
tasks:
  test:stories:an:
    cmds:
      - "go test -tags 'stories journeys' -run '^TestStory[A-N]' ./tests/stories/"
  test:stories:rest:
    cmds:
      - "go test -tags 'stories journeys' -skip '^TestStory[A-M]' ./tests/stories/"
`)
	expr, err := constraint.Parse("//go:build stories && journeys")
	if err != nil {
		t.Fatal(err)
	}
	tests := []suiteTest{
		{dir: "tests/stories", file: "a_test.go", name: "TestStoryAOne", expr: expr},
		{dir: "tests/stories", file: "n_test.go", name: "TestStoryNOne", expr: expr},
		{dir: "tests/stories", file: "w_test.go", name: "TestStoryWOne", expr: expr},
	}
	sels := gateSelectors(t, raw)
	got := runTwice(tests, sels, onceSuites)
	if len(got) != 1 || got[0] != "tests/stories/n_test.go: TestStoryNOne runs in stories-an, stories" {
		t.Fatalf("TestStoryNOne runs in both parts: %v", got)
	}
	if got := runTwice(tests, sels, []string{"tests/teame2e"}); len(got) != 0 {
		t.Fatalf("a suite not listed is not checked: %v", got)
	}
}

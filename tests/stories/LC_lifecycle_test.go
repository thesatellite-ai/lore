//go:build stories && !windows

package stories

// LC_lifecycle_test.go — the lifecycle generator (devco:D-1084; page
// LC-lifecycle.md, steps in lifecycle.go). It walks a synthetic repo
// through ORDERS of the steps of a repo's life and, after every step, runs
// lore sync, lore doctor, lore ask and a code commit and reads back every
// row written so far: nothing refuses that should not, no row is lost.
//
// Which orders run:
//
//	every named order (lcNamed: the reported histories, #271 and #272)
//	+ LORE_LIFECYCLE_SAMPLE orders (default lcSample) drawn with a seed from
//	  every order of every set in lcSets that respects the steps' dependencies
//	LORE_LIFECYCLE_SEED=<n>   the seed (default: today's date, YYYYMMDD,
//	                          so each day's gate tries other orders)
//	LORE_LIFECYCLE_ALL=1      every generated order (slow; not in the gate)
//	LORE_LIFECYCLE_ORDER=a,b  only that order (what a failure prints)
//
// The seed and the number of orders are logged on every run; a failure
// prints its order and the one line that replays it.

import (
	"math/rand/v2"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

// lcSample is how many generated orders the gate runs beside the named ones.
const lcSample = 6

const (
	envLCOrder  = "LORE_LIFECYCLE_ORDER"
	envLCSeed   = "LORE_LIFECYCLE_SEED"
	envLCSample = "LORE_LIFECYCLE_SAMPLE"
	envLCAll    = "LORE_LIFECYCLE_ALL"
)

// lcPick returns the generated orders this run takes: every one with all,
// else n drawn with seed (no repeats).
func lcPick(seed uint64, n int, all bool) [][]string {
	var every [][]string
	for _, set := range lcSets {
		every = append(every, lcOrders(set)...)
	}
	if all || n >= len(every) {
		return every
	}
	r := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
	idx := r.Perm(len(every))[:n]
	out := make([][]string, 0, n)
	for _, i := range idx {
		out = append(out, every[i])
	}
	return out
}

// lcRun walks one order: each step, then the checks.
func lcRun(t *testing.T, order []string) {
	w := lcNew(t, order)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("replay this order alone: %s", w.replay())
		}
	})
	for i, name := range order {
		w.s.Step("LC/"+strconv.Itoa(i+1)+"-"+name, func() {
			lcSteps[name].Run(w)
			w.check()
		})
	}
}

func TestStoryLCLifecycle(t *testing.T) {
	t.Parallel()
	if one := os.Getenv(envLCOrder); one != "" {
		order := strings.Split(one, ",")
		if why := lcValid(order); why != "" {
			t.Fatalf("%s=%s: %s", envLCOrder, one, why)
		}
		t.Run(strings.Join(order, "."), func(t *testing.T) { lcRun(t, order) })
		return
	}
	for _, n := range lcNamed {
		order := strings.Split(n.Order, ",")
		if why := lcValid(order); why != "" {
			t.Fatalf("named order %s: %s", n.Name, why)
		}
		t.Run("named/"+n.Name, func(t *testing.T) { lcRun(t, order) })
	}
	seed, _ := strconv.ParseUint(time.Now().UTC().Format("20060102"), 10, 64)
	if v := os.Getenv(envLCSeed); v != "" {
		s, err := strconv.ParseUint(v, 10, 64)
		if err != nil {
			t.Fatalf("%s=%q: not a number", envLCSeed, v)
		}
		seed = s
	}
	n := lcSample
	if v := os.Getenv(envLCSample); v != "" {
		c, err := strconv.Atoi(v)
		if err != nil || c < 0 {
			t.Fatalf("%s=%q: not a count", envLCSample, v)
		}
		n = c
	}
	picked := lcPick(seed, n, os.Getenv(envLCAll) == "1")
	t.Logf("lifecycle: %d named orders + %d generated (%s=%d, %s=%d)", len(lcNamed), len(picked), envLCSeed, seed, envLCSample, n)
	for _, order := range picked {
		t.Run("gen/"+strings.Join(order, "."), func(t *testing.T) { lcRun(t, order) })
	}
}

// TestLCOrdersRespectDependencies checks the generator itself: every set has
// orders, every generated and named order is valid, a step out of its turn
// is refused, and a seed always draws the same orders.
func TestLCOrdersRespectDependencies(t *testing.T) {
	total := 0
	for _, set := range lcSets {
		orders := lcOrders(set)
		if len(orders) == 0 {
			t.Errorf("set %v has no order that respects its steps' dependencies", set)
		}
		for _, o := range orders {
			if why := lcValid(o); why != "" {
				t.Errorf("generated order %v: %s", o, why)
			}
		}
		total += len(orders)
	}
	for _, n := range lcNamed {
		if why := lcValid(strings.Split(n.Order, ",")); why != "" {
			t.Errorf("named order %s: %s", n.Name, why)
		}
	}
	for _, bad := range []string{"move,init", "migrate,old", "init,old", "rows,init", "init,rows,rows", "init,nope"} {
		if lcValid(strings.Split(bad, ",")) == "" {
			t.Errorf("order %s was accepted", bad)
		}
	}
	a, b := lcPick(42, lcSample, false), lcPick(42, lcSample, false)
	if len(a) != lcSample || strings.Join(a[0], ",") != strings.Join(b[0], ",") || strings.Join(a[len(a)-1], ",") != strings.Join(b[len(b)-1], ",") {
		t.Errorf("seed 42 drew different orders: %v vs %v", a, b)
	}
	t.Logf("%d generated orders in %d sets", total, len(lcSets))
}

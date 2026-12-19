//go:build journeys && !windows

package journeys

// realshape_doctoraftersync_test.go — devco:D-1155 (bug hunt H-417): the Mac
// canaries of v0.1.100 and v0.1.101 ran lore sync, then lore doctor in a
// repo whose stores' read caches no command had built (since D-1145 a sync
// builds none), and that doctor took 7.79 and 7.49 s against 4.27-4.57 s
// for a doctor on built caches: it built every attached cache from
// nothing for checks that only compare what a cache holds. Here, on shape
// A: caches no command built, a teammate's row, lore sync, then lore
// doctor builds no cache, says so in one note, and stays within the
// after-sync budget; the next cache reader (lore search) builds them and
// the doctor after it has no note.

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/thesatellite-ai/lore/internal/testtime"
	"github.com/thesatellite-ai/lore/tests/realshape"
)

func TestJourneyRealShapeDoctorAfterSync(t *testing.T) {
	t.Parallel()
	w := NewWorld(t)
	rs := jRealShape(t, w, realshape.A)
	lap := rs.lap
	doctor := func(label string) (string, time.Duration, time.Duration) {
		t.Helper()
		start := time.Now()
		r := lap.LoreIn(rs.shop, "doctor")
		took := time.Since(start)
		if r.Code > 1 { // 1: findings; a crash is a failure
			t.Fatalf("lore doctor (%s): exit %d\n%s", label, r.Code, r.Out())
		}
		t.Logf("lore doctor %s: %.2fs wall, %.2fs CPU", label, took.Seconds(), r.CPU.Seconds())
		return r.Out(), took, r.CPU
	}
	var afterSync time.Duration
	w.Step("doctor-after-sync-on-caches-no-command-built", func() {
		if err := os.RemoveAll(lap.LorePath("cache")); err != nil {
			t.Fatal(err)
		}
		jRSMateRow(t, rs, 1)
		lap.LoreIn(rs.shop, "sync").OK(t)
		var out string
		out, _, afterSync = doctor("after sync")
		if !strings.Contains(out, jRSUnbuiltNote) {
			t.Errorf("lore doctor after a sync on caches no command built did not say it left them unbuilt (%q):\n%s", jRSUnbuiltNote, out)
		}
		// a second doctor builds none either
		if out, _, _ := doctor("again"); !strings.Contains(out, jRSUnbuiltNote) {
			t.Errorf("a second lore doctor built the read caches:\n%s", out)
		}
	})
	w.Step("a-cache-reader-builds-them-and-doctor-checks-them", func() {
		lap.LoreIn(rs.shop, "search", "dock").OK(t)
		out, _, built := doctor("on built caches")
		if strings.Contains(out, jRSUnbuiltNote) {
			t.Errorf("lore doctor after lore search still found read caches unbuilt:\n%s", out)
		}
		// the canary's bar: doctor after a sync costs no more than a doctor
		// on built caches (doctor-2 <= doctor-1); before the fix it built
		// every cache, about twice the CPU
		if bar := built*jDoctorAfterSyncRatio/100 + testtime.SpeedBar(jDoctorAfterSyncSlack); afterSync > bar {
			t.Errorf("lore doctor after sync took %.2fs CPU, more than %d%% of a doctor on built caches (%.2fs) plus %s: it built the read caches (H-417)",
				afterSync.Seconds(), jDoctorAfterSyncRatio, built.Seconds(), testtime.SpeedBar(jDoctorAfterSyncSlack))
		}
	})
}

// jDoctorAfterSyncRatio (percent) and jDoctorAfterSyncSlack bound a
// doctor after sync by the CPU of a doctor on built caches: the doctor
// check cache (60 s) and the run's own noise vary a few tenths either way.
const (
	jDoctorAfterSyncRatio = 125
	jDoctorAfterSyncSlack = 500 * time.Millisecond
)

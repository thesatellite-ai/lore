package leakcheck

import (
	"fmt"
	"reflect"
	"testing"
)

// TestPrepareWindowsParallelSameD1142 is devco:D-1142 (bug hunt H-405):
// PrepareWindows splits a big set of rows over the cores. Every row gets
// exactly the windows TextWindows gives it alone, and the rows the text
// rule does not read (roster, team, project and repo key rows) get none,
// whatever the size of the set.
func TestPrepareWindowsParallelSameD1142(t *testing.T) {
	for _, n := range []int{1, prepareWindowsPerWorker - 1, 3*prepareWindowsPerWorker + 7} {
		rows := make([]IndexRow, n)
		for i := range rows {
			rows[i] = IndexRow{ID: fmt.Sprintf("mem_%032x", i), Table: "memories",
				Texts: []string{fmt.Sprintf("the widgets of demo-app number %d ship from the north dock on friday", i), "alice keeps the spare badge"}}
			switch i % 7 {
			case 1:
				rows[i].Table = tableActors
			case 2:
				rows[i].Table = tableProjects
			case 3:
				rows[i].RepoKey = true
			}
		}
		PrepareWindows(rows)
		for i, r := range rows {
			skip := r.RepoKey || r.Table == tableActors || r.Table == tableTeams || r.Table == tableProjects
			if skip {
				if r.WindowsSet || r.Windows != nil {
					t.Fatalf("%d rows: row %d (%s) got windows", n, i, r.Table)
				}
				continue
			}
			if want := TextWindows(r.Texts); !r.WindowsSet || !reflect.DeepEqual(r.Windows, want) {
				t.Fatalf("%d rows: row %d windows %v (set %v), want %v", n, i, r.Windows, r.WindowsSet, want)
			}
		}
	}
}

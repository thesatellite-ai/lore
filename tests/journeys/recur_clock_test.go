//go:build journeys && !windows

package journeys

// recur_clock_test.go — round 7 track T (devco:T-8, T-9, T-10, T-16). Ana
// runs a 09:00 weekly standup from New York: the reminder and the
// recurring task keep 09:00 across the March DST change, the task's time
// shows in task show and --json, a monthly "on last" series started on
// Jan 30 never lists two January dates, and the trash names who deleted
// rows and carries no spec id in its errors. A recurring task's next
// instance (a hashed id) lists after the tasks made before it, never by its
// id's digits (devco:D-460), and the step makes them at distinct times, as a
// person does, so the order never falls to the ids (devco:D-1137).

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestJourneyRecurringKeepsTheClock(t *testing.T) {
	t.Parallel()
	if _, err := time.LoadLocation("America/New_York"); err != nil {
		t.Skip("no tz database")
	}
	w := NewWorld(t)
	ana := w.Persona("Ana Vale", "ana@eastcoast.example")
	lap := ana.Laptop()
	lap.SetEnv("TZ", "America/New_York")
	repo := lap.Clone(w.Remote("github.com/eastcoast-dev/app"), "app")
	id := regexp.MustCompile(`(rmd|tsk|mem)_[0-9a-f]{32}`)

	w.Step("day1/weekly-reminder-keeps-09:00-across-dst", func() {
		lap.LoreIn(repo, "init").OK(t)
		out := lap.LoreIn(repo, "reminder", "add", "--due", "2027-03-13 + 09:00", "--recurrence", "7d", "--message", "standup").OK(t)
		lap.LoreIn(repo, "reminder", "done", "--id", id.FindString(out.Stdout)).OK(t)
		lap.LoreIn(repo, "reminder", "list", "--json").OK(t).Says(t, "2027-03-20T13:00:00Z").Never(t, "2027-03-20T14:00:00Z")
	})

	w.Step("day1/task-due-time-is-kept", func() {
		out := lap.LoreIn(repo, "task", "add", "--title", "standup", "--due", "2027-03-12 + 09:00", "--recur", "every week", "--commitment", "accepted").OK(t)
		tsk := id.FindString(out.Stdout)
		lap.LoreIn(repo, "task", "show", "--id", tsk).OK(t).Says(t, "2027-03-12 09:00 EST")
		lap.LoreIn(repo, "task", "show", "--id", tsk, "--json").OK(t).Says(t, "2027-03-12T14:00:00Z")
		lap.LoreIn(repo, "task", "done", "--id", tsk, "--no-lesson").OK(t).Says(t, "2027-03-19 09:00 EDT")
	})

	w.Step("day1/month-on-last-never-twice-in-a-month", func() {
		lap.LoreIn(repo, "task", "add", "--title", "payroll check", "--due", "2026-01-30", "--recur", "every month on last", "--commitment", "accepted").OK(t).
			Says(t, "next: 2026-01-30, 2026-02-28, 2026-03-31").Never(t, "2026-01-31")
	})

	w.Step("day1/next-instance-lists-in-creation-order", func() {
		// Ana adds the tasks a minute apart, as a person does. The World's
		// clock stands still between commands, so without w.Advance every
		// row is created at the same instant, task list falls back to the
		// ids for the tie, and the next instance's hashed id sorts before the
		// clock-stamped ids of the tasks made before it about once in 160
		// runs (devco:D-1137). createdAt below checks that premise, so the
		// step cannot pass by luck again.
		var made []string
		for _, title := range []string{"write the notes", "book the room"} {
			w.Advance(time.Minute)
			made = append(made, id.FindString(lap.LoreIn(repo, "task", "add", "--title", title).OK(t).Stdout))
		}
		w.Advance(time.Minute)
		out := lap.LoreIn(repo, "task", "add", "--title", "water the plants", "--recur", "every week").OK(t)
		w.Advance(time.Minute)
		recurring := id.FindString(out.Stdout)
		lap.LoreIn(repo, "task", "done", "--id", recurring, "--no-lesson").OK(t)
		var listed struct {
			Data []struct {
				ID    string `json:"id"`
				Title string `json:"title"`
			} `json:"data"`
		}
		if err := json.Unmarshal([]byte(lap.LoreIn(repo, "task", "list", "--json").OK(t).Stdout), &listed); err != nil {
			t.Fatalf("task list --json: %v", err)
		}
		for _, r := range listed.Data {
			if r.Title == "water the plants" && r.ID != recurring {
				made = append(made, r.ID)
			}
		}
		createdAt := func(tsk string) time.Time {
			var shown struct {
				Data struct {
					CreatedAt time.Time `json:"created_at"`
				} `json:"data"`
			}
			if err := json.Unmarshal([]byte(lap.LoreIn(repo, "task", "show", "--id", tsk, "--json").OK(t).Stdout), &shown); err != nil {
				t.Fatalf("task show --id %s --json: %v", tsk, err)
			}
			return shown.Data.CreatedAt
		}
		if len(made) != 3 {
			t.Fatalf("want the two tasks and the next instance, got %q", made)
		}
		for i := 1; i < len(made); i++ {
			if a, b := createdAt(made[i-1]), createdAt(made[i]); !a.Before(b) {
				t.Errorf("the tasks were made a minute apart, but %s was created at %s and %s at %s: the list order would fall to the ids", made[i-1], a, made[i], b)
			}
		}
		list := lap.LoreIn(repo, "task", "list").OK(t).Stdout
		var order []string
		for _, title := range []string{"write the notes", "book the room", "water the plants"} {
			if i := strings.Index(list, title); i >= 0 {
				order = append(order, title)
				list = list[i:]
			}
		}
		if len(order) != 3 {
			t.Errorf("task list: want the two tasks then the next instance, in that order; got the order %q", order)
		}
	})

	w.Step("day1/trash-names-the-deleter", func() {
		var mems []string
		for _, b := range []string{"one", "two"} {
			mems = append(mems, id.FindString(lap.LoreIn(repo, "memory", "add", "--body", "note "+b).OK(t).Stdout))
		}
		for _, m := range mems {
			lap.LoreIn(repo, "memory", "delete", "--id", m, "--yes").OK(t)
		}
		stats := lap.LoreIn(repo, "trash", "stats").OK(t)
		if by := stats.Stdout[strings.Index(stats.Stdout, "by deleter"):]; strings.Contains(strings.SplitN(by, "tomb", 2)[0], "act_") {
			t.Errorf("stats names an act_ id:\n%s", stats.Stdout)
		}
		lap.LoreIn(repo, "trash", "purge", "--id", mems[0], "--confirm").OK(t)
		lap.LoreIn(repo, "trash", "restore", "--id", mems[0]).Refused(t, "E_PURGED", "purged rows never come back").Never(t, "(DQ4)")
	})
}

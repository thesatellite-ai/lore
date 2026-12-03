package task_test

import (
	"context"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/internal/opstest"
	"github.com/thesatellite-ai/lore/op"
	opstask "github.com/thesatellite-ai/lore/ops/task"
)

// TestListAssigneeTeamHandleD1070: task list --assignee with a team's
// @handle lists the tasks assigned to that team (devco:D-1070, bug hunt
// H-333); a person's @handle still names the person, and a handle on no
// roster keeps the person lookup's refusal.
func TestListAssigneeTeamHandleD1070(t *testing.T) {
	t.Parallel()
	h := opstest.New(t, repoClient(false))
	ann := newActor(h, "Ann")
	front := newTeam(h, "@frontend", ann)
	ft := &fakeTeam{people: map[string]string{"@ann": ann}, teams: map[string]string{"@frontend": front}, board: &fakeBoard{}}
	ctx := opstask.WithTeam(context.Background(), ft)
	mustCtx(h, ctx, opstask.OpAdd, `{"title":"fix the login layout","assign":["@frontend"]}`)
	mustCtx(h, ctx, opstask.OpAdd, `{"title":"renew the cert","assign":["@ann"]}`)
	add(h, "nobody's", "")

	got := resultText(mustCtx(h, ctx, opstask.OpList, `{"assignee":"@frontend"}`))
	if !strings.Contains(got, "fix the login layout") || strings.Contains(got, "renew the cert") || strings.Contains(got, "nobody's") {
		t.Errorf("--assignee @frontend = %q, want the team's task alone", got)
	}
	got = resultText(mustCtx(h, ctx, opstask.OpList, `{"assignee":"@ann"}`))
	if !strings.Contains(got, "renew the cert") || strings.Contains(got, "fix the login layout") {
		t.Errorf("--assignee @ann = %q, want ann's task alone", got)
	}
	if _, err := runCtx(h, ctx, opstask.OpList, `{"assignee":"@nobody"}`); err == nil {
		t.Error("--assignee @nobody was not refused")
	}
}

// resultText is res's human text.
func resultText(res op.Result) string {
	s, _ := res.Text()
	return s
}

package orgcfg

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/logic/orgresolve"
)

// initIDLinks is a store holding links made by `lore org link` in a repo
// that ran `lore init` first: each link names the remote under the
// project id init gave the repo, not the remote's own id.
type initIDLinks struct {
	remoteLinks
	pids []string // project ids linked at remoteLinks.remote
}

func (l *initIDLinks) Links(_ context.Context, pid string, remotes []string) (orgresolve.LinkResult, error) {
	out := orgresolve.LinkResult{Status: orgresolve.LinkStatusKnown}
	for _, rm := range remotes {
		if rm == l.remote && slices.Contains(l.pids, pid) {
			out.Links = append(out.Links, orgresolve.Link{Entry: "acme", StoreURL: "github.com/acme/notes", Folder: l.folder, Remote: rm, Own: true, Default: true})
		}
	}
	return out, nil
}

func (l *initIDLinks) ProjectsAtRemotes(_ context.Context, remotes []string) ([]string, error) {
	if slices.Contains(remotes, l.remote) {
		return l.pids, nil
	}
	return nil, nil
}

var _ RemoteProjects = (*initIDLinks)(nil)

// TestGatherCloneWithIgnoredLoreFindsInitLink (devco:D-1086, hunt H-349):
// alice ran `lore init`, then `lore org link`, and keeps /.lore/ out of
// git; bob's clone has no _meta.json. Gather finds the link by the remote
// every clone shares and takes the project id it names, so bob reads the
// linked folder as alice does. Two project ids at one remote decide
// nothing (listed in RemoteProjectIDs); a clone with its own id keeps it.
func TestGatherCloneWithIgnoredLoreFindsInitLink(t *testing.T) {
	ctx := context.Background()
	home := t.TempDir()
	writeFile(t, ConfigPath(home), "orgs:\n  - name: acme\n    identity: {key: human:bob@example.com}\n    stores:\n      - url: https://github.com/acme/notes\n        org_folder: org\n    own:\n      - github.com/acme/*\n")
	const remote = "github.com/acme/demo-app"
	const initID = "prj_init_of_alice"
	src := &initIDLinks{remoteLinks: remoteLinks{remote: remote, folder: "demo-app"}, pids: []string{initID}}

	s, err := Gather(ctx, In{Home: home, Dir: gitRepo(t, "git@github.com:acme/demo-app.git", ""), Links: src})
	if err != nil || s.ResolveErr != nil {
		t.Fatalf("Gather: %v %v", err, s.ResolveErr)
	}
	if s.ProjectID != initID || s.LinkedByRemote != remote {
		t.Fatalf("bob's clone: project %q by remote %q, want %q by %q", s.ProjectID, s.LinkedByRemote, initID, remote)
	}
	if len(s.Result.Links) != 1 || s.Result.Links[0].Folder != "demo-app" || s.Result.Role != orgresolve.RoleOwn {
		t.Fatalf("bob's clone: links %+v role %q, want the demo-app folder as an own repo", s.Result.Links, s.Result.Role)
	}

	// two projects linked at the remote: nothing is guessed
	src.pids = []string{initID, "prj_other"}
	two, err := Gather(ctx, In{Home: home, Dir: gitRepo(t, "git@github.com:acme/demo-app.git", ""), Links: src})
	if err != nil || two.ProjectID != "" || len(two.Result.Links) != 0 || len(two.RemoteProjectIDs) != 2 {
		t.Fatalf("two project ids at one remote: project %q links %+v listed %v err %v", two.ProjectID, two.Result.Links, two.RemoteProjectIDs, err)
	}
	if !strings.Contains(two.Result.LinkDetail, "links of 2 projects") {
		t.Fatalf("whoami's links line does not say why the clone is not linked: %q", two.Result.LinkDetail)
	}

	// alice's clone keeps the id in its _meta.json
	src.pids = []string{initID}
	own, err := Gather(ctx, In{Home: home, Dir: gitRepo(t, "git@github.com:acme/demo-app.git", initID), Links: src})
	if err != nil || own.ProjectID != initID || own.LinkedByRemote != "" || len(own.Result.Links) != 1 {
		t.Fatalf("alice's clone: project %q by remote %q links %+v err %v", own.ProjectID, own.LinkedByRemote, own.Result.Links, err)
	}
}

package wire

// doctor_worktreeorgs.go — `lore doctor` on a clone whose worktrees sit in
// folders of different orgs (public issue #96): one clone then has two
// answers for its guards, its default store and its identity, and
// lore.clientrepo keeps the stricter one for all of them
// (clientmark_worktrees.go). Nothing repairs it: which folders a setup
// covers is the person's choice, so the row names each worktree with its
// org and the ways out.

import (
	"context"
	"strings"
)

// DoctorCheckWorktreeOrgs is the JSON check name of the row.
const DoctorCheckWorktreeOrgs DoctorCheck = "worktree_orgs"

// worktreeOrgsFix is the row's fix step.
const worktreeOrgsFix = "keep every worktree of a clone under the same setup's folders: in ~/.lore/config.yaml (add the other folder there, or `git worktree move` the worktree); `lore whoami --explain` in each says which rule chose its org"

// DoctorWorktreeOrgs warns when the live worktrees of this clone resolve to
// different orgs. It reads this machine's config only, never a store: a
// store link names the project, which every worktree shares and which is
// asked before a setup's folders, so a linked repo is not compared.
func (a *App) DoctorWorktreeOrgs(ctx context.Context) ([]DoctorFinding, error) {
	top := gitTopLevel(ctx, a.projectDir())
	if top == "" {
		return nil, nil
	}
	trees := cloneWorktrees(ctx, top)
	if len(trees) < 2 || (a.opts.RepoLinkTarget != nil && a.opts.RepoLinkTarget(ctx) != "") {
		return nil, nil
	}
	orgs := map[string]bool{}
	var said []string
	for _, dir := range trees {
		s, err := NewOrgResolution(a.opts.Home, dir, nil).gatherWithSetup(ctx)
		if err != nil || s.ResolveErr != nil {
			continue // lore whoami there names the refusal
		}
		org := s.Result.OrgName()
		orgs[org] = true
		if org == "" {
			org = "no org"
		}
		said = append(said, dir+" ("+org+")")
	}
	if len(orgs) < 2 {
		return nil, nil
	}
	return []DoctorFinding{{Check: DoctorCheckWorktreeOrgs, Level: DoctorWarning,
		Message: "worktrees of this clone resolve to different orgs: " + strings.Join(said, ", ") + "; they share one git config, so " + ClientRepoGitKey + " stays set for all of them while any is a client repo",
		Fix:     worktreeOrgsFix}}, nil
}

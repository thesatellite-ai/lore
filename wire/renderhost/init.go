package renderhost

// init.go — the tool-file part of `lore init` (TOOL NEUTRAL, Q-R2-4): wire
// the AI tools this repo already uses (their files exist), else AGENTS.md,
// pointing each at .lore/LORE.md, and record the chosen profiles as the
// repo's context.targets policy row. Moved from the old binary's
// wireToolFiles so cmd/lore's init does the same.

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/thesatellite-ai/lore/engine"
	"github.com/thesatellite-ai/lore/logic/policy"
	"github.com/thesatellite-ai/lore/logic/toolprofile"
	"github.com/thesatellite-ai/lore/model/value"
	"github.com/thesatellite-ai/lore/ops/settings"
	"github.com/thesatellite-ai/lore/schema"
	"github.com/thesatellite-ai/lore/store"
)

// Field names of a policies row (schema.Builtin) init reads and updates.
const (
	policyFieldKey   = "key"
	policyFieldValue = "value"
)

// WireToolFiles stitches the lore pointer block into each context target of
// the repo at root (values from --target, else the repo's context.targets
// row, else toolprofile.Resolve), prints the chosen targets to w and records
// them as the repo's context.targets row. Init never asks which tools to
// wire (Q-R2-4): it prints what it chose and why, and --target overrides it.
// fromSetup names the setup whose tools values are ("" when values are
// --target), so the printed reason names the setup, not a flag nobody
// typed (devco J-2).
func (h *Host) WireToolFiles(ctx context.Context, w *strings.Builder, root string, values []string, fromSetup string) error {
	if fromSetup != "" {
		// D-711: the setup's tools are not --target values; they take part
		// by the one rule (toolprofile.RepoTargets), so a tool the repo
		// does not use is named, not written.
		values = nil
	}
	// devco:D-1164: init saves what it picks as the committed
	// context.targets row, so every clone renders the same targets after
	// it; a tool file git ignores may choose here (nil local), unlike a
	// plain render's choice with no row.
	pick, err := h.pickTargets(ctx, root, values, func(ctx context.Context) ([]string, bool, error) {
		return h.contextTargetsOf(ctx, h.app)
	}, nil)
	if err != nil {
		return err
	}
	reason := initTargetReason(len(values) > 0, pick.sel.Reason)
	switch {
	case len(values) > 0 && fromSetup != "":
		reason = setupReason(fromSetup)
	case len(values) == 0 && pick.sel.Reason == toolprofile.ReasonSetup:
		reason = setupReason(pick.setup)
	}
	fmt.Fprintf(w, "%s context targets: %s (%s)\n", h.decor.muted("·"), describeTargets(pick.targets), reason)
	for _, v := range pick.sel.ViaImport { // I-14: one pointer, loaded once
		fmt.Fprintf(w, "%s %s\n", h.decor.muted("·"), v.Note())
	}
	h.skippedLines(w, pick)
	out := filepath.Join(root, filepath.FromSlash(toolprofile.CanonicalOutput))
	if err := h.stitchRepoPointers(ctx, w, root, pick.targets, out); err != nil { // D-500
		return err
	}
	h.ignoredPointerLines(ctx, w, root, pick.targets) // devco:S-2
	// devco:S-1: say now, not after the first render, that the committed
	// LORE.md came from rows this repo does not have.
	if line := h.OrphanRenderLine(ctx, root); line != "" {
		fmt.Fprintf(w, "%s %s\n", h.decor.warn("!"), line)
	}
	if len(values) == 0 && pick.sel.Reason == toolprofile.ReasonSetting {
		return nil // the row already says it (a re-init over shared data)
	}
	var names []string
	var listed []toolprofile.Profile
	for _, t := range pick.targets {
		if t.known && !slices.Contains(names, t.profile.Name) {
			names = append(names, t.profile.Name)
			listed = append(listed, t.profile)
		} else if !t.known {
			fmt.Fprintf(w, "%s %s is not a tool profile, so it is wired but not saved in %s\n", h.decor.muted("·"), t.file, policy.KeyContextTargets)
		}
	}
	if len(names) == 0 {
		return nil
	}
	if err := h.shareOwnProfiles(ctx, w, listed); err != nil { // devco:D-1168
		return err
	}
	if err := h.writeRepoList(ctx, policy.KeyContextTargets, names); err != nil {
		return err
	}
	fmt.Fprintf(w, "%s saved as %s; change with: lore policy set --key %s --value <profiles> --yes\n", h.decor.muted("·"), policy.KeyContextTargets, policy.KeyContextTargets)
	if missing := h.MissingAgentHooks(ctx, root, names); len(missing) > 0 {
		fmt.Fprintf(w, "%s "+agentHooksNextF, h.decor.muted("·"), strings.Join(missing, ", "), agentHooksCmd)
	}
	return nil
}

// SetupToolsHere is the part of the applying setup's tools that the repo
// at root gets by the one target rule (toolprofile.RepoTargets with no
// context.targets row, D-711): every setup tool in a repo that uses no
// tool yet, else only the setup tools the repo already uses. Init names
// these as the files the setup chose; empty when none.
func (h *Host) SetupToolsHere(ctx context.Context, root string) (setup string, profiles, files []string) {
	names, setup := h.setupTools(ctx)
	if len(names) == 0 {
		return "", nil, nil
	}
	reg, err := h.loadToolRegistry(ctx)
	if err != nil {
		return "", nil, nil
	}
	sel, err := reg.RepoTargets(toolprofile.RepoTargetsIn{Setup: names, Probe: rootProbe{root: root}})
	if err != nil {
		return "", nil, nil
	}
	for _, p := range sel.Profiles {
		if slices.Contains(names, p.Name) {
			profiles, files = append(profiles, p.Name), append(files, p.PointerFile)
		}
	}
	if len(profiles) == 0 {
		return "", nil, nil
	}
	return setup, profiles, files
}

// addContextTargets is render --add-target: the repo's effective targets
// (its context.targets row, else the detected tool files) plus add, saved
// as the context.targets row, so the render that follows wires them and
// every later plain render keeps them. Every value must be a tool profile
// (a file name is refused: the row holds profiles only); a profile already
// in the targets is left alone and nothing is written when none is new.
func (h *Host) addContextTargets(ctx context.Context, w *strings.Builder, root string, add []string) error {
	reg, err := h.loadToolRegistry(ctx)
	if err != nil {
		return err
	}
	if err := reg.CheckNames(add); err != nil {
		return err
	}
	pick, err := h.resolveTargets(ctx, root, nil, h.coreContextTargets)
	if err != nil {
		return err
	}
	var names []string
	for _, t := range pick.targets {
		// devco:D-1169: generic stood in for a list the repo did not have;
		// the first listed tool replaces it.
		if pick.sel.Reason == toolprofile.ReasonDefault && t.profile.Name == toolprofile.NameGeneric {
			continue
		}
		if t.known && !slices.Contains(names, t.profile.Name) {
			names = append(names, t.profile.Name)
		}
	}
	var added []string
	for _, a := range add {
		p, _ := reg.Lookup(a)
		if !slices.Contains(names, p.Name) {
			names = append(names, p.Name)
			added = append(added, p.Name)
		}
	}
	var listed []toolprofile.Profile
	for _, a := range add {
		p, _ := reg.Lookup(a)
		listed = append(listed, p)
	}
	if err := h.shareOwnProfiles(ctx, w, listed); err != nil {
		return err
	}
	if len(added) == 0 {
		fmt.Fprintf(w, "%s %s already in %s\n", h.decor.muted("·"), strings.Join(add, ", "), policy.KeyContextTargets)
		return nil
	}
	if err := h.writeRepoList(ctx, policy.KeyContextTargets, names); err != nil {
		return err
	}
	fmt.Fprintf(w, "%s added %s to %s (now %s)\n", h.decor.muted("·"), strings.Join(added, ", "), policy.KeyContextTargets, strings.Join(names, ", "))
	return nil
}

// shareOwnProfiles saves the definition of each profile of listed that only
// this machine's config.yaml defines in the repo's context.profiles
// setting (devco:D-1168), so every clone wires the same tracked files for
// it; one the repo already defines is left as it is. Running --add-target
// again for a profile a row listed before is how such a repo moves its
// definition into the repo.
func (h *Host) shareOwnProfiles(ctx context.Context, w *strings.Builder, listed []toolprofile.Profile) error {
	var fresh []string
	for _, p := range listed {
		if p.MachineOnly() {
			fresh = append(fresh, toolprofile.SharedItem(p))
		}
	}
	if len(fresh) == 0 {
		return nil
	}
	shared, err := h.sharedProfiles(ctx)
	if err != nil {
		return err
	}
	items := make([]string, 0, len(shared)+len(fresh))
	for _, p := range shared {
		items = append(items, toolprofile.SharedItem(p))
	}
	if err := h.writeRepoList(ctx, policy.KeyContextProfiles, append(items, fresh...)); err != nil {
		return err
	}
	fmt.Fprintf(w, "%s saved %s in %s, so every clone wires the same files for it\n", h.decor.muted("·"), strings.Join(fresh, ", "), policy.KeyContextProfiles)
	return nil
}

// initTargetReason says in words why init chose its targets.
func initTargetReason(fromFlag bool, r toolprofile.Reason) string {
	if fromFlag {
		return "from --target"
	}
	return describeReason(r)
}

// writeRepoList sets the repo's policy row of the set-shaped key
// (context.targets, context.profiles) to items (updating the live row when
// there is one). In a repo linked to a store
// folder the row goes to that folder (D-736: a linked repo's .lore/data
// holds no rows); a copy the repo still holds from before is set to the
// same value, so it never outvotes the folder's and `lore doctor --fix`
// removes it as one the folder already holds.
func (h *Host) writeRepoList(ctx context.Context, key policy.Key, items []string) error {
	fields, err := settings.RepoListFields(key, items)
	if err != nil {
		return err
	}
	to, linked := h.app.LinkedFolderStore(ctx)
	// devco:D-1175: context.targets and context.profiles choose the
	// repo's committed files, so a repo with a committed render keeps them
	// in its own rows, which every clone has; the linked folder is
	// attached on some machines only.
	if !linked || h.app.HasCommittedRender(ctx) {
		return h.setRepoList(ctx, key, store.SourceRepo, fields, true)
	}
	if err := h.setRepoList(ctx, key, to, fields, true); err != nil {
		return err
	}
	return h.setRepoList(ctx, key, store.SourceRepo, fields, false)
}

// setRepoList updates the live row of key in in to fields' value; with
// none there it creates one when create, else does nothing.
func (h *Host) setRepoList(ctx context.Context, key policy.Key, in store.Source, fields map[string]value.Value, create bool) error {
	rows, err := h.app.List(ctx, in, schema.TablePolicies)
	if err != nil {
		return err
	}
	for _, r := range rows {
		if k, ok := r.Fields[policyFieldKey].(value.Text); ok && !r.Deleted && k.String() == string(key) {
			_, err = h.app.Update(ctx, engine.Ref{Store: in, Table: schema.TablePolicies, ID: r.ID}, map[string]value.Value{policyFieldValue: fields[policyFieldValue]})
			return err
		}
	}
	if !create {
		return nil
	}
	_, err = h.app.Create(ctx, in, schema.TablePolicies, fields)
	return err
}

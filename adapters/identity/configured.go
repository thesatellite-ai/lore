package identity

// configured.go — the identity the person set in lore's own config, for
// what must not change with the folder lore runs in (devco:D-1166, H-427):
// a store clone's git user.name/user.email. The full chain (Resolve) ends
// in git config user.email of the repo lore runs in and then the OS user
// at the host name (alice@laptop.local), so a store clone given "the lore
// identity" took whichever repo `lore fix` ran in, flipping its email
// between repos, and a repo with no email wrote a host-made address.
//
//	in.Org (an org repo's entry)   ─▶ StepOrg
//	in.Setup (the active solo setup's identity) ─▶ StepSetup
//	config.yaml identity:          ─▶ StepTop
//	~/.lore/identity.yaml (0.1.17) ─▶ StepLegacy (not when it is an org key)
//	anything else                  ─▶ none: the caller says so, never guesses

import "strings"

// Configured is the identity the person set in lore's config (see the
// file comment); ok is false when none is set. It never reads git, the
// environment, the OS user or the machine, and writes nothing.
func Configured(in Inputs) (Resolved, bool) {
	if o := in.Org; o != nil {
		key := strings.TrimSpace(o.Identity.Key)
		if key == "" {
			return Resolved{}, false
		}
		r := fromKey(key, o.Identity.Name, StepOrg)
		r.Kind, r.Org, r.Handle = KindHuman, o.Name, o.Identity.Handle
		return r, true
	}
	if st := in.Setup; st != nil && strings.TrimSpace(st.Entry.Key) != "" {
		r := fromKey(strings.TrimSpace(st.Entry.Key), st.Entry.Name, StepSetup)
		r.Handle, r.Setup = st.Entry.Handle, st.Setup
		r.Aliases = append([]string(nil), st.Aliases...)
		return r, true
	}
	if top := in.Config.Identity; strings.TrimSpace(top.Key) != "" {
		r := fromKey(strings.TrimSpace(top.Key), top.Name, StepTop)
		r.Handle = top.Handle
		return r, true
	}
	if r, ok := legacyFile(in.Home); ok {
		for _, o := range in.Config.Orgs {
			if k := strings.TrimSpace(o.Identity.Key); k != "" && k == r.StableKey {
				return Resolved{}, false // an org's key is that org's, as in the chain
			}
		}
		return r, true
	}
	return Resolved{}, false
}

// Guessed reports a step whose identity lore made up rather than read
// from a choice the person made: the OS user at the host name, the
// machine id, a salt. Its address is no one's mailbox, so nothing lore
// writes into git (a store clone's config, a commit's author) carries it.
func (s Step) Guessed() bool {
	switch s {
	case StepOSUser, StepMachine, StepSalt, StepEphemeral:
		return true
	}
	return false
}

package gitcommit

// guessed.go — an e-mail address nobody chose (devco:D-1170, H-431): the
// OS user at this machine's host name, as git makes one up when no
// user.email is set (alice@laptop.local, alice@build.(none)) and as an
// older lore wrote one into a store clone's .git/config. lore treats a
// store clone's repo-local user.email that is one of these as its own to
// replace with the identity set in lore's config: the person never picked
// it, so it is not the "person's own identity for this clone" a clone
// keeps (adapters/backend/git cloneidentity.go), and lore doctor flags it.

import (
	"os"
	"strings"
)

// IsGuessedAddress reports whether email is an address made up from the
// machine rather than one a person chose: its domain is this machine's
// host name (whole or its first label), a name git invents when it has no
// domain (".(none)", ".localdomain", "localhost"), or an mDNS ".local"
// name (RFC 6762: never a mail domain).
func IsGuessedAddress(email string) bool {
	host, _ := os.Hostname() // "" checks only the made-up domains
	return isGuessedAddressOn(email, host)
}

// isGuessedAddressOn is IsGuessedAddress with the host name given.
func isGuessedAddressOn(email, host string) bool {
	e := strings.ToLower(strings.TrimSpace(email))
	at := strings.LastIndexByte(e, '@')
	if at <= 0 || at == len(e)-1 {
		return false
	}
	domain := e[at+1:]
	switch {
	case domain == "localhost",
		strings.HasSuffix(domain, ".(none)"),
		strings.HasSuffix(domain, ".localdomain"),
		strings.HasSuffix(domain, ".local"):
		return true
	}
	host = strings.ToLower(strings.TrimSpace(host))
	if host == "" {
		return false
	}
	short, _, _ := strings.Cut(host, ".")
	return domain == host || domain == short
}

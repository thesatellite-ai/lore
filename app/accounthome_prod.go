//go:build !loretest

package app

import "github.com/thesatellite-ai/lore/adapters/lorehome"

// accountHome is the account's home from the user database: a release
// build lets no environment variable say which home is the real one.
func accountHome() string { return lorehome.AccountHome() }

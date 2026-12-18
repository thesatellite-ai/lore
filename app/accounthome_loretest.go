//go:build loretest

package app

import (
	"os"

	"github.com/thesatellite-ai/lore/adapters/lorehome"
)

// envTestAccountHome stands in for the account's home in the user database
// (test builds only, like LORE_NOW): no test can make a folder the
// account's passwd home, so without it no journey could watch
// LORE_REFUSE_REAL_HOME=1 refuse a run whose HOME is that home
// (devco:D-1140).
const envTestAccountHome = "LORE_TEST_ACCOUNT_HOME"

// accountHome is lorehome.AccountHome, or LORE_TEST_ACCOUNT_HOME when set.
func accountHome() string {
	if v := os.Getenv(envTestAccountHome); v != "" {
		return v
	}
	return lorehome.AccountHome()
}

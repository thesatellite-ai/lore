package rowfs

import (
	"os"
	"testing"

	"github.com/thesatellite-ai/lore/internal/testenv"
)

// TestMain runs every test of this package with the macOS temp-folder
// shape (devco D-413): $TMPDIR is a symlink to the real folder, as macOS
// /var links to /private/var, so a path compared without model/fspath
// fails on the Linux gate too.
//
// With queueWaiterEnv set the binary is the waiting writer process of
// TestStoreLockKilledWaiterDoesNotBlockTheQueue, not a test run.
func TestMain(m *testing.M) {
	if dir := os.Getenv(queueWaiterEnv); dir != "" {
		os.Exit(runQueueWaiter(dir))
	}
	cleanup := testenv.LinkTemp("lore-rowfs-")
	code := m.Run()
	cleanup()
	os.Exit(code)
}

//go:build machines && !windows

package machines

// The tests of this package start from a clean lore environment: the
// caller's LORE_HOME, LORE_SETUP and the other lore settings, GIT_* and the
// XDG folders are dropped before the first test (devco:D-1153).
import _ "github.com/thesatellite-ai/lore/internal/testenv/hermetic"

//go:build loretest

package app

import (
	"os"

	"github.com/thesatellite-ai/lore/wire"
)

// envTestPanic makes a test build panic once the app is built: "plain"
// panics as is, "locked" panics while holding the App's lock, the shape
// that made Close wait for ever (panicexit.go, devco:D-1060).
const envTestPanic = "LORE_TEST_PANIC"

// testPanic panics when envTestPanic asks for it.
func testPanic(app *wire.App) {
	switch os.Getenv(envTestPanic) {
	case "plain":
		panic("a panic the test asked for")
	case "locked":
		app.PanicHoldingLock()
	}
}

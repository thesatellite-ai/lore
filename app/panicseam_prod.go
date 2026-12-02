//go:build !loretest

package app

import "github.com/thesatellite-ai/lore/wire"

// testPanic does nothing in a release build (panicseam_loretest.go).
func testPanic(*wire.App) {}

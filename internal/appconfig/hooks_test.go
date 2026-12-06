package appconfig

import (
	"runtime/debug"
	"strings"
	"testing"
)

// TestNoJSVMorGojaLinked ensures Drop runs 100% in Go without linking the Goja
// JavaScript VM or PocketBase's jsvm plugin.
func TestNoJSVMorGojaLinked(t *testing.T) {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		t.Skip("build info unavailable")
	}
	for _, dep := range info.Deps {
		if strings.Contains(dep.Path, "dop251/goja") || strings.Contains(dep.Path, "plugins/jsvm") {
			t.Fatalf("forbidden JSVM dependency linked: %s@%s", dep.Path, dep.Version)
		}
	}
}

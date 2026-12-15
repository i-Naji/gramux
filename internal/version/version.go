// Package version names the build. A release sets Version with
//
//	go build -ldflags "-X github.com/i-Naji/gramux/internal/version.Version=0.1.0" ./cmd/gramux
//
// Without it the module's version is used when the binary was built from a
// module download (go install ...@v0.1.0) or a checkout, and "dev" when Go recorded none.
package version

import (
	"runtime/debug"
	"strings"
)

// Name is the product and executable.
const Name = "gramux"

// Version is the build's version.
var Version = ""

func init() {
	if Version == "" {
		Version = fromBuildInfo()
	}
}

func fromBuildInfo() string {
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" && info.Main.Version != "(devel)" {
		return strings.TrimPrefix(info.Main.Version, "v")
	}
	return "dev"
}

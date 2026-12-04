// Package version names the build. A release sets Version with
//
//	go build -ldflags "-X github.com/i-Naji/gramux/internal/version.Version=1.0.0" ./cmd/gramux
package version

// Name is the product and executable.
const Name = "gramux"

// Version is the build's version; development builds say so.
var Version = "dev"

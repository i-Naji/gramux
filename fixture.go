// Package gramux carries the pinned fixture for the demonstration and the
// fixture engine.
package gramux

import _ "embed"

// Fixture is testdata/fixture.json.
//
//go:embed testdata/fixture.json
var Fixture []byte

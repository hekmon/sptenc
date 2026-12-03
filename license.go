// Package sptenc holds what belongs to the module as a whole: its licence, embedded so that the
// binaries carry it (sptenc --license prints it), since a release is the binary alone.
//
// # WHY A PACKAGE AT THE ROOT OF THE MODULE
//
// go:embed only reaches files in the directory of the package and below it: the LICENSE file at
// the root of the module can only be embedded from there. One copy, the one the repository shows.
package sptenc

import (
	_ "embed"
)

// License is the LICENSE file of sptenc.
//
//go:embed LICENSE
var License string

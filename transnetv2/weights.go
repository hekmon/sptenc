package transnetv2

import (
	_ "embed"
)

// The weights of the network, embedded in the binary: transnetv2.safetensors, the float32 tensors
// of TransNetV2's official PyTorch port. Its header records where they come from: TransNetV2's
// TensorFlow weights (inference/transnetv2-weights of soCzech/TransNetV2 at commit 85cef72),
// converted by TransNetV2's own inference-pytorch/convert_weights.py, values unchanged, then saved
// as safetensors by seedvr2x's models/transnetv2_weights.py: an unofficial conversion, not
// TransNetV2's authors'.
//
// # WHY EMBEDDED, AND COMMITTED AS A PLAIN FILE
//
// sptenc is one binary, released alone (build.sh zips the binary and nothing else). go:embed needs
// the file inside the module, and go build, go test and go install never run go generate nor a
// download: with Git LFS, a clone without git-lfs and the module proxy would hold a pointer file,
// and with a generated or fetched file a clean clone would not build. The model is frozen: the
// file costs its 30 MB in the history once.
//
//go:embed transnetv2.safetensors
var weights []byte

// License is TransNetV2's licence, the MIT License, committed next to the weights as
// transnetv2.LICENSE: the text of the LICENSE file of soCzech/TransNetV2 at commit 85cef72, which
// the weights and the network's definition are distributed under, and whose notice must be
// included in every copy (sptenc --license prints it).
//
//go:embed transnetv2.LICENSE
var License string

const (
	// WeightsSHA256 is the SHA-256 of the embedded weights, in hexadecimal: recorded in the tags of
	// an encode whose scenes TransNetV2 detected, and printed by sptenc --version.
	WeightsSHA256 = "bb8c838811a5e52e23be70e2794646a758d2bf4dcbd110dec8211ae7b8cbefdf"
	// LicenseName and Copyright are the licence and the copyright notice of TransNetV2 (see
	// License).
	LicenseName = "MIT"
	Copyright   = "Copyright (c) 2020 Tomáš Souček"
)

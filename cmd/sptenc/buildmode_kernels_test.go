//go:build !transnetv2_nokernels

package main

// kernelsBuild tells whether the tests are built with TransNetV2's assembly kernels compiled in: here
// they are, no build tag.
const kernelsBuild = true

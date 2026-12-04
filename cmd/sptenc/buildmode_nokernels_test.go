//go:build transnetv2_nokernels

package main

// kernelsBuild tells whether the tests are built with TransNetV2's assembly kernels compiled in: here
// they are not, the build tagged transnetv2_nokernels.
const kernelsBuild = false

//go:build !transnetv2_nokernels

package transnetv2

// buildTags is the value of -tags giving a go command run by a test the build of the tests: here
// the kernels compiled in, no tag.
const buildTags = ""

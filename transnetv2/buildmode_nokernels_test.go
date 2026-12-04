//go:build transnetv2_nokernels

package transnetv2

// buildTags is the value of -tags giving a go command run by a test the build of the tests: here
// the fallback, no kernel compiled in.
const buildTags = "transnetv2_nokernels"

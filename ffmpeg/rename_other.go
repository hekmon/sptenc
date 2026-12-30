//go:build !windows

package ffmpeg

// heldOpen tells the errors of a file another program holds open: none here, where it is renamed all the same.
func heldOpen(error) bool { return false }

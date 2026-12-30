package ffmpeg

import (
	"errors"
	"syscall"
)

// heldOpen tells the errors Windows gives for a file another program holds open. A lack of rights is an access denied
// too: it is waited for all the same, the two not being told apart.
func heldOpen(err error) bool {
	const sharingViolation = syscall.Errno(32) // ERROR_SHARING_VIOLATION
	return errors.Is(err, syscall.ERROR_ACCESS_DENIED) || errors.Is(err, sharingViolation)
}

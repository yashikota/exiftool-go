package exiftool

import (
	"errors"
	"strings"
)

// ErrExifTool is matched by every *Error, so callers can tell failures
// reported by ExifTool apart from host I/O or runtime errors with
// errors.Is(err, ErrExifTool).
var ErrExifTool = errors.New("exiftool error")

// Error is a failure reported by ExifTool, such as an unsupported or
// corrupt file or a tag that cannot be written.
type Error struct {
	Op       string // "read" or "write"
	Path     string
	Messages []string
}

func (e *Error) Error() string {
	msg := strings.Join(e.Messages, "; ")
	if msg == "" {
		msg = "failed"
	}
	return "exiftool: " + e.Op + " " + e.Path + ": " + msg
}

func (e *Error) Is(target error) bool { return target == ErrExifTool }

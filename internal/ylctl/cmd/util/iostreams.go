// Package util provides shared CLI utilities (IOStreams and exit-code error handling) for ylctl.
package util

import (
	"io"
	"os"
)

// IOStreams holds standard input, output, and error streams for CLI commands
// so tests can inject buffers without touching process globals.
type IOStreams struct {
	In     io.Reader
	Out    io.Writer
	ErrOut io.Writer
}

// DefaultIOStreams returns IOStreams backed by os.Stdin, os.Stdout, and os.Stderr.
func DefaultIOStreams() IOStreams {
	return IOStreams{
		In:     os.Stdin,
		Out:    os.Stdout,
		ErrOut: os.Stderr,
	}
}

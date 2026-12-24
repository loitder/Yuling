package util

import (
	"errors"
	"fmt"
	"io"
)

// ExitError carries a specific process exit status code from a Cobra RunE
// handler without calling os.Exit inside command logic.
type ExitError struct {
	Code   int
	Err    error
	Silent bool
}

func (e *ExitError) Error() string {
	if e.Err != nil {
		return e.Err.Error()
	}
	return fmt.Sprintf("exit status %d", e.Code)
}

func (e *ExitError) Unwrap() error {
	return e.Err
}

// NewExitError returns an ExitError that prints err and exits with code.
func NewExitError(code int, err error) error {
	return &ExitError{Code: code, Err: err}
}

// NewSilentExitError returns an ExitError that exits with code without printing
// an extra "Error: ..." line (used when structured status output was already printed).
func NewSilentExitError(code int) error {
	return &ExitError{Code: code, Silent: true}
}

// ExitCode extracts the exit code associated with err (0 for nil, 1 by default).
func ExitCode(err error) int {
	if err == nil {
		return 0
	}
	var exitErr *ExitError
	if errors.As(err, &exitErr) && exitErr.Code > 0 {
		return exitErr.Code
	}
	return 1
}

// HandleError writes err to errOut (unless it is a silent ExitError) and
// returns the process exit code.
func HandleError(errOut io.Writer, err error) int {
	if err == nil {
		return 0
	}
	var exitErr *ExitError
	if errors.As(err, &exitErr) {
		if !exitErr.Silent && exitErr.Err != nil {
			fmt.Fprintf(errOut, "Error: %v\n", exitErr.Err)
		}
		if exitErr.Code > 0 {
			return exitErr.Code
		}
		return 1
	}
	fmt.Fprintf(errOut, "Error: %v\n", err)
	return 1
}

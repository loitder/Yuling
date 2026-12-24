// Package version provides build and runtime version metadata for Yuling Go binaries.
package version

import (
	"fmt"
	"runtime"
)

// These variables can be overridden at link time via -ldflags "-X ...".
var (
	gitVersion = "0.1.0"
	gitCommit  = "unknown"
	buildDate  = "unknown"
)

// Info describes build-time and runtime version metadata.
type Info struct {
	GitVersion string `json:"git_version"`
	GitCommit  string `json:"git_commit"`
	BuildDate  string `json:"build_date"`
	GoVersion  string `json:"go_version"`
	Platform   string `json:"platform"`
}

// Get returns the current binary's version metadata.
func Get() Info {
	return Info{
		GitVersion: gitVersion,
		GitCommit:  gitCommit,
		BuildDate:  buildDate,
		GoVersion:  runtime.Version(),
		Platform:   fmt.Sprintf("%s/%s", runtime.GOOS, runtime.GOARCH),
	}
}

// Short returns the semantic version string (e.g. "0.1.0").
func Short() string {
	return gitVersion
}

// String formats a single-line human-readable version banner for binaryName.
func (i Info) String(binaryName string) string {
	return fmt.Sprintf("%s %s (%s)", binaryName, i.GitVersion, i.Platform)
}

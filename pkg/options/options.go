// Package options provides generic, reusable configuration option structs
// copied from github.com/onexstack/onexstack/pkg/options.
package options

import "github.com/spf13/pflag"

// IOptions defines methods to implement a generic options.
type IOptions interface {
	// Validate validates all the required options.
	Validate() []error

	// AddFlags registers all option fields as command line flags on the given
	// FlagSet, using the provided fullPrefix directly (for example "http" or
	// "cluster-grpc"). Implementations append their own field names to build
	// the final flag names, such as --cluster-grpc.addr.
	AddFlags(fs *pflag.FlagSet, fullPrefix string)
}

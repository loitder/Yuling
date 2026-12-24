package app

import (
	"github.com/spf13/pflag"
)

// OptionsValidator validates parsed CLI options and returns an error (or
// aggregated error via errors.Join) if any setting is invalid.
type OptionsValidator interface {
	Validate() error
}

// OptionsCompleter performs post-processing on parsed options (such as
// trimming values or filling derived defaults) before Validate and RunFunc.
type OptionsCompleter interface {
	Complete() error
}

// FlagSetOptions binds flags onto a single flat pflag.FlagSet and validates them.
type FlagSetOptions interface {
	AddFlags(fs *pflag.FlagSet)
	OptionsValidator
}

// NamedFlagSet groups related CLI flags under a section heading in help output.
type NamedFlagSet struct {
	Name string
	*pflag.FlagSet
}

// NamedFlagSets is an ordered collection of named flag sets, inspired by
// onexstack/onex and k8s.io/component-base/cli/flag without heavy k8s deps.
type NamedFlagSets struct {
	FlagSets []NamedFlagSet
}

// NewNamedFlagSets creates an empty NamedFlagSets collection.
func NewNamedFlagSets() NamedFlagSets {
	return NamedFlagSets{}
}

// FlagSet returns the pflag.FlagSet with the given section name, creating it
// in insertion order if it does not yet exist.
func (n *NamedFlagSets) FlagSet(name string) *pflag.FlagSet {
	for _, f := range n.FlagSets {
		if f.Name == name {
			return f.FlagSet
		}
	}
	fs := pflag.NewFlagSet(name, pflag.ContinueOnError)
	fs.SetNormalizeFunc(pflag.CommandLine.GetNormalizeFunc())
	n.FlagSets = append(n.FlagSets, NamedFlagSet{
		Name:    name,
		FlagSet: fs,
	})
	return fs
}

// NamedFlagSetOptions exposes grouped flag sets for a daemon or multi-section
// CLI application and implements OptionsValidator.
type NamedFlagSetOptions interface {
	Flags() NamedFlagSets
	OptionsValidator
}

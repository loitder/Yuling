package app

import (
	"fmt"
	"reflect"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"github.com/spf13/viper"
)

type capturedFlag struct {
	name    string
	isSlice bool
	slice   []string
	value   string
}

func normalizeEnvPrefix(name string) string {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return ""
	}
	replacer := strings.NewReplacer("-", "_", ".", "_", " ", "_")
	return strings.ToUpper(replacer.Replace(trimmed))
}

// loadConfig merges configuration into a.options using a fresh viper.Viper instance
// (no global state) with strict precedence:
//
//	constructor defaults < YAML/JSON/TOML config file (-c/--config) < env vars < explicit CLI flags
func (a *App) loadConfig(cmd *cobra.Command) error {
	if a.noConfig || a.options == nil {
		return nil
	}

	// 1. Capture only CLI flags explicitly provided on the command line so they
	//    can be re-applied after YAML/Env unmarshaling.
	changedFlags := captureChangedFlags(cmd.Flags())

	// 2. Build an isolated Viper instance for this execution.
	v := viper.New()
	if a.envPrefix != "" {
		v.SetEnvPrefix(a.envPrefix)
	}
	v.SetEnvKeyReplacer(strings.NewReplacer(".", "_", "-", "_"))
	v.AutomaticEnv()

	if cfgPath := strings.TrimSpace(a.configFile); cfgPath != "" {
		v.SetConfigFile(cfgPath)
		if err := v.ReadInConfig(); err != nil {
			return fmt.Errorf("read config file %q: %w", cfgPath, err)
		}
	}

	// 3. Bind struct keys derived from mapstructure tags so environment variables
	//    work with UnmarshalExact even when no config file is supplied.
	if err := bindStructEnvKeys(v, "", reflect.ValueOf(a.options)); err != nil {
		return fmt.Errorf("bind environment keys: %w", err)
	}

	// 4. Strictly unmarshal YAML + Env into a.options, rejecting misspelled keys
	//    while preserving constructor defaults for omitted fields.
	if err := v.UnmarshalExact(a.options); err != nil {
		return fmt.Errorf("decode config: %w", err)
	}

	// 5. Re-apply explicitly passed CLI flags so CLI always wins over YAML and Env.
	if err := replayChangedFlags(cmd.Flags(), changedFlags); err != nil {
		return fmt.Errorf("apply CLI flag overrides: %w", err)
	}

	return nil
}

func captureChangedFlags(fs *pflag.FlagSet) []capturedFlag {
	var captured []capturedFlag
	fs.Visit(func(f *pflag.Flag) {
		switch f.Name {
		case "config", "help", "version":
			return
		}
		if sv, ok := f.Value.(pflag.SliceValue); ok {
			slice := append([]string(nil), sv.GetSlice()...)
			captured = append(captured, capturedFlag{
				name:    f.Name,
				isSlice: true,
				slice:   slice,
			})
			return
		}
		captured = append(captured, capturedFlag{
			name:  f.Name,
			value: f.Value.String(),
		})
	})
	return captured
}

func replayChangedFlags(fs *pflag.FlagSet, captured []capturedFlag) error {
	for _, item := range captured {
		f := fs.Lookup(item.name)
		if f == nil {
			continue
		}
		if item.isSlice {
			if sv, ok := f.Value.(pflag.SliceValue); ok {
				if err := sv.Replace(item.slice); err != nil {
					return fmt.Errorf("flag --%s: %w", item.name, err)
				}
				continue
			}
		}
		if err := f.Value.Set(item.value); err != nil {
			return fmt.Errorf("flag --%s: %w", item.name, err)
		}
	}
	return nil
}

func bindStructEnvKeys(v *viper.Viper, prefix string, rv reflect.Value) error {
	if !rv.IsValid() {
		return nil
	}
	for rv.Kind() == reflect.Pointer {
		if rv.IsNil() {
			return nil
		}
		rv = rv.Elem()
	}
	if rv.Kind() != reflect.Struct {
		return nil
	}

	rt := rv.Type()
	for i := 0; i < rt.NumField(); i++ {
		field := rt.Field(i)
		if !field.IsExported() {
			continue
		}

		tagName, squash, skip := parseMapstructureTag(field)
		if skip {
			continue
		}

		fieldVal := rv.Field(i)
		key := tagName
		if squash {
			key = prefix
		} else if prefix != "" {
			key = prefix + "." + tagName
		}

		if shouldRecurseStruct(fieldVal) {
			if err := bindStructEnvKeys(v, key, fieldVal); err != nil {
				return err
			}
			continue
		}

		if key != "" {
			if err := v.BindEnv(key); err != nil {
				return err
			}
		}
	}
	return nil
}

func parseMapstructureTag(field reflect.StructField) (name string, squash, skip bool) {
	raw := field.Tag.Get("mapstructure")
	if raw == "-" {
		return "", false, true
	}
	if raw == "" {
		if field.Anonymous {
			return "", true, false
		}
		return strings.ToLower(field.Name), false, false
	}

	parts := strings.Split(raw, ",")
	name = strings.TrimSpace(parts[0])
	for _, opt := range parts[1:] {
		if strings.TrimSpace(opt) == "squash" {
			squash = true
		}
	}
	if name == "" && !squash {
		name = strings.ToLower(field.Name)
	}
	return name, squash, false
}

func shouldRecurseStruct(rv reflect.Value) bool {
	if !rv.IsValid() {
		return false
	}
	for rv.Kind() == reflect.Pointer {
		if rv.IsNil() {
			return false
		}
		rv = rv.Elem()
	}
	if rv.Kind() != reflect.Struct {
		return false
	}
	// Do not descend into stdlib leaf structs such as time.Time.
	if rv.Type().PkgPath() == "time" {
		return false
	}
	return true
}

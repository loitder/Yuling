package app

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"github.com/spf13/viper"
)

func normalizeEnvPrefix(name string) string {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return ""
	}
	replacer := strings.NewReplacer("-", "_", ".", "_", " ", "_")
	return strings.ToUpper(replacer.Replace(trimmed))
}

// loadConfig merges configuration into a.options using an isolated viper.Viper
// instance (no global state). When options follow the onex dotted flag naming
// convention (e.g. --http.addr matching YAML http.addr and env PREFIX_HTTP_ADDR),
// BindPFlag handles CLI > Env > YAML > Default precedence natively.
func (a *App) loadConfig(cmd *cobra.Command) error {
	if a.noConfig || a.options == nil {
		return nil
	}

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

	var bindErr error
	cmd.Flags().VisitAll(func(f *pflag.Flag) {
		if bindErr != nil {
			return
		}
		switch f.Name {
		case "config", "help", "version":
			return
		}
		if err := v.BindPFlag(f.Name, f); err != nil {
			bindErr = fmt.Errorf("bind flag --%s: %w", f.Name, err)
		}
	})
	if bindErr != nil {
		return bindErr
	}

	if err := v.UnmarshalExact(a.options); err != nil {
		return fmt.Errorf("decode config: %w", err)
	}
	return nil
}

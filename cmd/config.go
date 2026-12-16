package cmd

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/aetherpak/aetherpak/pkg/config"
	"github.com/aetherpak/aetherpak/pkg/configdiff"
	"github.com/aetherpak/aetherpak/pkg/configedit"
	"github.com/aetherpak/aetherpak/pkg/logger"
	"github.com/charmbracelet/colorprofile"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"github.com/spf13/viper"
	"gopkg.in/yaml.v3"
)

var (
	configGetAppID string
)

var configCmd = &cobra.Command{
	Use:   "config",
	Short: "Manage aetherpak configuration",
}

// findAppInConfig looks up an application by ID or app_id in the loaded Config.
func findAppInConfig(cfg *config.Config, appID string) (*config.App, int) {
	if cfg == nil || len(cfg.Apps) == 0 || appID == "" {
		return nil, -1
	}
	cleanID, _ := parseAppIDRef(appID)
	for i := range cfg.Apps {
		if cfg.Apps[i].ID == cleanID || cfg.Apps[i].AppID == cleanID {
			return &cfg.Apps[i], i
		}
	}
	return nil, -1
}

// mergeMaps recursively merges src map into dst map for unmapped keys.
func mergeMaps(dst, src map[string]interface{}) {
	for k, srcVal := range src {
		dstVal, exists := dst[k]
		if !exists {
			dst[k] = srcVal
			continue
		}
		dstMap, dstOk := dstVal.(map[string]interface{})
		srcMap, srcOk := srcVal.(map[string]interface{})
		if dstOk && srcOk {
			mergeMaps(dstMap, srcMap)
		}
	}
}

// appToMap converts a config.App struct to a generic map for property traversal.
func appToMap(app *config.App, appIndex int) map[string]interface{} {
	if app == nil {
		return nil
	}
	data, err := yaml.Marshal(app)
	if err != nil {
		return nil
	}
	var m map[string]interface{}
	if err := yaml.Unmarshal(data, &m); err != nil {
		return nil
	}
	if m == nil {
		m = make(map[string]interface{})
	}

	// Merge with raw map in Viper if available (to retain any raw unmapped custom fields and nested values)
	if appsSlice, ok := viper.Get("apps").([]interface{}); ok && appIndex >= 0 && appIndex < len(appsSlice) {
		if rawMap, ok := appsSlice[appIndex].(map[string]interface{}); ok {
			mergeMaps(m, rawMap)
		}
	}

	if m["id"] == nil && app.ID != "" {
		m["id"] = app.ID
	}
	if m["app_id"] == nil && app.ID != "" {
		m["app_id"] = app.ID
	}

	return m
}

// resolveBranchAndSubPath resolves branch channel references and nested properties
// supporting branch names containing dots (e.g. 25.08 or beta.experimental).
func resolveBranchAndSubPath(app *config.App, appMap map[string]interface{}, remAfterBranch string) interface{} {
	if remAfterBranch == "" {
		return appMap
	}
	// If configured app branch matches prefix:
	if app != nil && app.Branch != "" {
		if remAfterBranch == app.Branch {
			return appMap
		}
		if strings.HasPrefix(remAfterBranch, app.Branch+".") {
			subPath := strings.TrimPrefix(remAfterBranch, app.Branch+".")
			return lookupInMap(appMap, strings.Split(subPath, "."))
		}
	}

	// Try splitting by dots from right to left to find property in appMap
	parts := strings.Split(remAfterBranch, ".")
	if len(parts) == 1 {
		return appMap
	}
	for i := 1; i < len(parts); i++ {
		candidateSubPath := parts[i:]
		if val := lookupInMap(appMap, candidateSubPath); val != nil {
			return val
		}
	}
	return appMap
}

// lookupInMap traverses a nested map / slice using dot-separated path segments with
// support for kebab-case, snake_case, and case-insensitive matching.
func lookupInMap(data interface{}, path []string) interface{} {
	if len(path) == 0 {
		return data
	}
	if data == nil {
		return nil
	}

	curr := data
	for i, segment := range path {
		if segment == "" {
			continue
		}
		switch node := curr.(type) {
		case map[string]interface{}:
			// 1. Exact match
			if val, ok := node[segment]; ok {
				curr = val
				continue
			}
			// 2. Kebab to snake
			kebabToSnake := strings.ReplaceAll(segment, "-", "_")
			if val, ok := node[kebabToSnake]; ok {
				curr = val
				continue
			}
			// 3. Snake to kebab
			snakeToKebab := strings.ReplaceAll(segment, "_", "-")
			if val, ok := node[snakeToKebab]; ok {
				curr = val
				continue
			}
			// 4. Case-insensitive match
			matched := false
			for k, val := range node {
				if strings.EqualFold(k, segment) || strings.EqualFold(k, kebabToSnake) || strings.EqualFold(k, snakeToKebab) {
					curr = val
					matched = true
					break
				}
			}
			if matched {
				continue
			}
			// 5. id / app_id alias
			if (segment == "app_id" || segment == "app-id") && node["id"] != nil {
				curr = node["id"]
				continue
			}
			if segment == "id" && (node["app_id"] != nil || node["app-id"] != nil) {
				if node["app_id"] != nil {
					curr = node["app_id"]
				} else {
					curr = node["app-id"]
				}
				continue
			}
			return nil
		case map[interface{}]interface{}:
			strMap := make(map[string]interface{}, len(node))
			for k, v := range node {
				strMap[fmt.Sprintf("%v", k)] = v
			}
			return lookupInMap(strMap, path[i:])
		case []interface{}:
			idx, err := strconv.Atoi(segment)
			if err != nil || idx < 0 || idx >= len(node) {
				return nil
			}
			curr = node[idx]
		default:
			return nil
		}
	}
	return curr
}

// resolveConfigGet resolves a configuration key taking into account --app-id and apps.<id> paths.
func resolveConfigGet(cfg *config.Config, appID string, key string) interface{} {
	// Case 1: Explicit app-id provided
	if appID != "" {
		app, appIdx := findAppInConfig(cfg, appID)
		if app == nil {
			return nil
		}
		appMap := appToMap(app, appIdx)

		cleanID, _ := parseAppIDRef(appID)

		subKey := key
		if strings.HasPrefix(subKey, "apps.") {
			subKey = strings.TrimPrefix(subKey, "apps.")
			if strings.HasPrefix(subKey, cleanID+".") {
				subKey = strings.TrimPrefix(subKey, cleanID+".")
			} else if strings.HasPrefix(subKey, cleanID+"//") {
				remAfterBranch := strings.TrimPrefix(subKey, cleanID+"//")
				return resolveBranchAndSubPath(app, appMap, remAfterBranch)
			} else if subKey == cleanID {
				subKey = ""
			}
		}

		if subKey == "" || subKey == "." {
			return appMap
		}

		parts := strings.Split(subKey, ".")
		return lookupInMap(appMap, parts)
	}

	// Case 2: key starts with "apps." (e.g. apps.org.example.App.manifest or apps.0.manifest)
	if strings.HasPrefix(key, "apps.") {
		afterApps := strings.TrimPrefix(key, "apps.")
		if afterApps == "" {
			if v := viper.Get("apps"); v != nil {
				return v
			}
			if cfg != nil && len(cfg.Apps) > 0 {
				return cfg.Apps
			}
			return nil
		}

		// 1. App ID candidate lookup: match configured app IDs from cfg.Apps before numeric indexing
		if cfg != nil && len(cfg.Apps) > 0 {
			type appMatch struct {
				app *config.App
				idx int
				id  string
			}
			var candidates []appMatch
			for i := range cfg.Apps {
				a := &cfg.Apps[i]
				cleanID, _ := parseAppIDRef(a.ID)
				if cleanID != "" {
					candidates = append(candidates, appMatch{app: a, idx: i, id: cleanID})
				}
				if a.AppID != "" && a.AppID != a.ID {
					cleanAppID, _ := parseAppIDRef(a.AppID)
					candidates = append(candidates, appMatch{app: a, idx: i, id: cleanAppID})
				}
			}
			sort.Slice(candidates, func(i, j int) bool {
				return len(candidates[i].id) > len(candidates[j].id)
			})

			for _, c := range candidates {
				if afterApps == c.id {
					return appToMap(c.app, c.idx)
				}
				if strings.HasPrefix(afterApps, c.id+".") {
					subPath := strings.TrimPrefix(afterApps, c.id+".")
					appMap := appToMap(c.app, c.idx)
					return lookupInMap(appMap, strings.Split(subPath, "."))
				}
				if strings.HasPrefix(afterApps, c.id+"//") {
					remAfterBranch := strings.TrimPrefix(afterApps, c.id+"//")
					appMap := appToMap(c.app, c.idx)
					return resolveBranchAndSubPath(c.app, appMap, remAfterBranch)
				}
			}
		}

		// 2. Numeric index fallback: apps.0.manifest or apps.0
		parts := strings.Split(afterApps, ".")
		if idx, err := strconv.Atoi(parts[0]); err == nil {
			if val := viper.Get(key); val != nil {
				return val
			}
			if cfg != nil && idx >= 0 && idx < len(cfg.Apps) {
				appMap := appToMap(&cfg.Apps[idx], idx)
				if len(parts) == 1 {
					return appMap
				}
				return lookupInMap(appMap, parts[1:])
			}
			return nil
		}

		return viper.Get(key)
	}

	// Case 3: Standard viper.Get
	val := viper.Get(key)
	if val != nil {
		return val
	}

	if key == "apps" && cfg != nil && len(cfg.Apps) > 0 {
		return cfg.Apps
	}

	return nil
}

// getActiveAppID resolves the application ID from CLI flags, environment variables, or viper.
func getActiveAppID(cmd *cobra.Command) string {
	appID := configGetAppID
	if appID == "" && cmd.Flags().Changed("app-id") {
		appID, _ = cmd.Flags().GetString("app-id")
	}
	if appID == "" && cmd.Flags().Changed("app") {
		appID, _ = cmd.Flags().GetString("app")
	}
	if appID == "" {
		if envVal := os.Getenv("AETHERPAK_APP_ID"); envVal != "" {
			appID = envVal
		} else if envVal := os.Getenv("AETHERPAK_APP"); envVal != "" {
			appID = envVal
		} else if viper.IsSet("app_id") {
			appID = viper.GetString("app_id")
		} else if viper.IsSet("app-id") {
			appID = viper.GetString("app-id")
		}
	}
	return appID
}

var configGetCmd = &cobra.Command{
	Use:   "get [key]",
	Short: "Get a configuration value",
	Args: func(cmd *cobra.Command, args []string) error {
		appID := getActiveAppID(cmd)
		if len(args) == 0 && appID == "" {
			return fmt.Errorf("accepts 1 arg(s), received 0")
		}
		if len(args) > 1 {
			return fmt.Errorf("accepts at most 1 arg(s), received %d", len(args))
		}
		return nil
	},
	RunE: func(cmd *cobra.Command, args []string) error {
		// Ensure config is loaded so viper is populated
		cfg, err := LoadConfig()
		if err != nil {
			return NewCmdErrorf(2, "Configuration error: %w", err)
		}

		appID := getActiveAppID(cmd)

		var key string
		if len(args) > 0 {
			key = args[0]
		}

		val := resolveConfigGet(cfg, appID, key)
		if val == nil {
			// Print nothing and exit with 0 if key is not found
			return nil
		}

		// Check if it is a complex structure (slice, array, map)
		isComplex := false
		if val != nil {
			rv := reflect.ValueOf(val)
			k := rv.Kind()
			if k == reflect.Slice || k == reflect.Array || k == reflect.Map {
				isComplex = true
			}
		}

		if isComplex {
			yamlData, err := yaml.Marshal(val)
			if err != nil {
				if logger.IsPlain() {
					fmt.Fprintf(cmd.OutOrStdout(), "%v\n", val)
				} else {
					valStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("214"))
					lipgloss.Fprintln(cmd.OutOrStdout(), valStyle.Render(fmt.Sprintf("%v", val)))
				}
			} else {
				yamlStr := string(yamlData)
				if logger.IsPlain() {
					fmt.Fprint(cmd.OutOrStdout(), yamlStr)
				} else {
					valStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("214"))
					lines := strings.Split(strings.TrimRight(yamlStr, "\n"), "\n")
					for _, line := range lines {
						lipgloss.Fprintln(cmd.OutOrStdout(), valStyle.Render(line))
					}
				}
			}
			return nil
		}

		if logger.IsPlain() {
			switch v := val.(type) {
			case string:
				fmt.Fprintln(cmd.OutOrStdout(), v)
			default:
				fmt.Fprintf(cmd.OutOrStdout(), "%v\n", v)
			}
			return nil
		}

		// Rich formatted output matching show command styling
		valStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("214"))
		boolTrueStyle := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("42"))
		boolFalseStyle := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("203"))

		switch v := val.(type) {
		case bool:
			if v {
				lipgloss.Fprintln(cmd.OutOrStdout(), boolTrueStyle.Render("true"))
			} else {
				lipgloss.Fprintln(cmd.OutOrStdout(), boolFalseStyle.Render("false"))
			}
		case string:
			lipgloss.Fprintln(cmd.OutOrStdout(), valStyle.Render(v))
		default:
			lipgloss.Fprintln(cmd.OutOrStdout(), valStyle.Render(fmt.Sprintf("%v", v)))
		}
		return nil
	},
}

var configSetCmd = &cobra.Command{
	Use:   "set <key> <value>",
	Short: "Set a configuration value",
	Args:  cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		key := args[0]
		value := args[1]

		var parsedValue interface{} = value
		if value == "true" {
			parsedValue = true
		} else if value == "false" {
			parsedValue = false
		} else if valInt, err := strconv.Atoi(value); err == nil {
			parsedValue = valInt
		}

		configPath := cfgFile
		if configPath == "" {
			configPath = "aetherpak.yaml"
			if _, err := os.Stat("aetherpak.yml"); err == nil {
				configPath = "aetherpak.yml"
			}
		}

		data, err := os.ReadFile(configPath)
		if err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("failed to read config file: %w", err)
		}

		out, err := configedit.SetValue(data, key, parsedValue)
		if err != nil {
			return fmt.Errorf("failed to set config key: %w", err)
		}

		if err := os.WriteFile(configPath, out, 0644); err != nil {
			return fmt.Errorf("failed to write config file: %w", err)
		}

		dec := yaml.NewDecoder(bytes.NewReader(out))
		dec.KnownFields(true)
		var tempCfg config.Config
		if err := dec.Decode(&tempCfg); err != nil {
			if len(data) > 0 {
				if writeErr := os.WriteFile(configPath, data, 0644); writeErr != nil {
					logger.Warn("Failed to rollback configuration write: %v", writeErr)
				}
			} else {
				_ = os.Remove(configPath)
			}
			return fmt.Errorf("invalid config value or typo'd key path %q: %w", key, err)
		}

		if diff := configdiff.Unified(data, out, filepath.Base(configPath), logger.IsPlain()); diff != "" {
			fmt.Println("Configuration updated successfully:")
			lipgloss.Fprint(os.Stdout, diff)
		} else {
			fmt.Println("No configuration changes detected.")
		}

		return nil
	},
}

func setNestedKey(m map[string]interface{}, keyPath string, value interface{}) error {
	parts := strings.Split(keyPath, ".")
	curr := m
	for i := 0; i < len(parts)-1; i++ {
		part := parts[i]
		next, exists := curr[part]
		if !exists {
			nextMap := make(map[string]interface{})
			curr[part] = nextMap
			curr = nextMap
		} else {
			// Convert generic map to map[string]interface{} if needed
			switch val := next.(type) {
			case map[string]interface{}:
				curr = val
			case map[interface{}]interface{}:
				// Sometimes yaml unmarshals as map[interface{}]interface{}
				strMap := make(map[string]interface{})
				for k, v := range val {
					strMap[fmt.Sprintf("%v", k)] = v
				}
				curr[part] = strMap
				curr = strMap
			default:
				nextMap := make(map[string]interface{})
				curr[part] = nextMap
				curr = nextMap
			}
		}
	}
	leaf := parts[len(parts)-1]
	curr[leaf] = value
	return nil
}

var configShowCmd = &cobra.Command{
	Use:   "show",
	Short: "Show the configuration in the resolved state",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		cfg, err := LoadConfig()
		if err != nil {
			return NewCmdErrorf(2, "Configuration error: %w", err)
		}

		// Gather active environment overrides
		var envOverrides []string
		for _, env := range os.Environ() {
			parts := strings.SplitN(env, "=", 2)
			if len(parts) != 2 {
				continue
			}
			key := parts[0]
			val := parts[1]
			if strings.HasPrefix(key, "AETHERPAK_") || key == "OCI_USERNAME" || key == "OCI_PASSWORD" {
				if key == "OCI_PASSWORD" || key == "AETHERPAK_OCI_PASSWORD" || key == "AETHERPAK_GPG_KEY" || key == "AETHERPAK_GPG_KEY_PASSPHRASE" {
					val = "********"
				}
				envOverrides = append(envOverrides, fmt.Sprintf("%s=%s", key, val))
			}
		}

		// Gather active CLI flag overrides
		var flagOverrides []string
		cmd.Flags().VisitAll(func(f *pflag.Flag) {
			if f.Changed {
				val := f.Value.String()
				if f.Name == "gpg-key-passphrase" || f.Name == "gpg-key" {
					val = "********"
				}
				flagOverrides = append(flagOverrides, fmt.Sprintf("--%s=%s", f.Name, val))
			}
		})

		// If in plain mode (CI, --plain, --no-color), output structured YAML
		if logger.IsPlain() {
			yamlData, err := yaml.Marshal(cfg)
			if err != nil {
				return fmt.Errorf("failed to marshal resolved configuration to YAML: %w", err)
			}
			w := cmd.OutOrStdout()
			fmt.Fprintln(w, "--- Resolved Configuration ---")
			fmt.Fprint(w, string(yamlData))
			fmt.Fprintln(w)
			fmt.Fprintln(w, "--- Active Overrides ---")
			if len(envOverrides) == 0 && len(flagOverrides) == 0 {
				fmt.Fprintln(w, "No overrides in effect.")
			} else {
				for _, env := range envOverrides {
					fmt.Fprintf(w, "- Environment: %s\n", env)
				}
				for _, flag := range flagOverrides {
					fmt.Fprintf(w, "- CLI Flag:    %s\n", flag)
				}
			}
			return nil
		}

		// Otherwise, render a premium rich Lipgloss interface
		w := colorprofile.NewWriter(cmd.OutOrStdout(), os.Environ())
		titleStyle := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("99"))
		sectionStyle := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("36"))
		keyStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("252"))
		valStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("214"))
		boolTrueStyle := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("42"))
		boolFalseStyle := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("203"))
		dimmedStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("242"))
		borderStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("242"))

		printKV := func(key string, val interface{}) {
			var valStr string
			switch v := val.(type) {
			case bool:
				if v {
					valStr = boolTrueStyle.Render("true")
				} else {
					valStr = boolFalseStyle.Render("false")
				}
			case string:
				if v == "" {
					valStr = dimmedStyle.Render("(empty)")
				} else {
					valStr = valStyle.Render(v)
				}
			case int:
				valStr = valStyle.Render(strconv.Itoa(v))
			case []string:
				if len(v) == 0 {
					valStr = dimmedStyle.Render("(none)")
				} else {
					valStr = valStyle.Render(fmt.Sprintf("[%s]", strings.Join(v, ", ")))
				}
			default:
				valStr = valStyle.Render(fmt.Sprintf("%v", v))
			}
			fmt.Fprintf(w, "  %s %s\n", dimmedStyle.Render(fmt.Sprintf("%-18s", key+":")), valStr)
		}

		fmt.Fprintln(w, titleStyle.Render("AETHERPAK RESOLVED CONFIGURATION"))
		fmt.Fprintln(w, borderStyle.Render(strings.Repeat("─", 45)))
		fmt.Fprintln(w)

		// 1. Global Settings
		fmt.Fprintln(w, sectionStyle.Render("GLOBAL SETTINGS"))
		printKV("registry", cfg.Registry)
		printKV("oci_repository", cfg.OCIRepository)
		printKV("pages_url", cfg.PagesURL)
		printKV("remote_name", cfg.RemoteName)
		printKV("output_dir", cfg.OutputDir)
		printKV("no_sign", cfg.NoSign)
		printKV("repo_title", cfg.RepoTitle)
		printKV("repo_homepage", cfg.RepoHomepage)
		printKV("runtime_repo", cfg.RuntimeRepo)
		fmt.Fprintln(w)

		// 2. Linter Config
		fmt.Fprintln(w, sectionStyle.Render("LINTER CONFIG"))
		if cfg.Linter != nil {
			var strictVal bool
			if cfg.Linter.Strict != nil {
				strictVal = *cfg.Linter.Strict
			}
			printKV("strict", strictVal)
			printKV("ignore_rules", cfg.Linter.IgnoreRules)
			printKV("exceptions", cfg.Linter.Exceptions)
			printKV("exceptions_file", cfg.Linter.ExceptionsFile)
		} else {
			fmt.Fprintln(w, "  "+dimmedStyle.Render("(no linter configuration)"))
		}
		fmt.Fprintln(w)

		// 3. Branding
		fmt.Fprintln(w, sectionStyle.Render("BRANDING"))
		if cfg.Branding != nil {
			printKV("logo_url", cfg.Branding.LogoURL)
			printKV("favicon_url", cfg.Branding.FaviconURL)
			printKV("accent_color", cfg.Branding.AccentColor)
			printKV("footer_text", cfg.Branding.FooterText)
			printKV("index_template", cfg.Branding.IndexTemplate)
		} else {
			fmt.Fprintln(w, "  "+dimmedStyle.Render("(no branding configuration)"))
		}
		fmt.Fprintln(w)

		// 4. Defaults
		fmt.Fprintln(w, sectionStyle.Render("DEFAULTS"))
		if cfg.Defaults != nil {
			var ccacheVal bool
			if cfg.Defaults.CCache != nil {
				ccacheVal = *cfg.Defaults.CCache
			}
			printKV("ccache", ccacheVal)
			printKV("ccache_dir", cfg.Defaults.CCacheDir)
			printKV("state_dir", cfg.Defaults.StateDir)
			printKV("run_linter", cfg.Defaults.RunLinter)
			printKV("builder_args", cfg.Defaults.BuilderArgs)

			var noInstallDepsVal bool
			if cfg.Defaults.NoInstallDeps != nil {
				noInstallDepsVal = *cfg.Defaults.NoInstallDeps
			}
			printKV("no_install_deps", noInstallDepsVal)

			var noFlathubVal bool
			if cfg.Defaults.NoFlathub != nil {
				noFlathubVal = *cfg.Defaults.NoFlathub
			}
			printKV("no_flathub", noFlathubVal)

			if len(cfg.Defaults.Remotes) > 0 {
				var remotes []string
				for k, v := range cfg.Defaults.Remotes {
					remotes = append(remotes, fmt.Sprintf("%s=%s", k, v.String()))
				}
				printKV("remotes", remotes)
			} else {
				printKV("remotes", []string{})
			}

			if len(cfg.Defaults.Flatpaks) > 0 {
				var deps []string
				for _, dep := range cfg.Defaults.Flatpaks {
					deps = append(deps, fmt.Sprintf("%s:%s", dep.Remote, dep.Ref))
				}
				printKV("flatpaks", deps)
			} else {
				printKV("flatpaks", []string{})
			}
		} else {
			fmt.Fprintln(w, "  "+dimmedStyle.Render("(no defaults configuration)"))
		}
		fmt.Fprintln(w)

		// 5. Channel Mappings
		fmt.Fprintln(w, sectionStyle.Render("CHANNEL MAPPINGS"))
		if len(cfg.ChannelMappings) > 0 {
			for k, v := range cfg.ChannelMappings {
				printKV(k, v)
			}
		} else {
			fmt.Fprintln(w, "  "+dimmedStyle.Render("(no channel mappings configured)"))
		}
		fmt.Fprintln(w)

		// 6. Applications
		appHeader := fmt.Sprintf("APPLICATIONS (%d app%s)", len(cfg.Apps), func() string {
			if len(cfg.Apps) != 1 {
				return "s"
			}
			return ""
		}())
		fmt.Fprintln(w, sectionStyle.Render(appHeader))
		if len(cfg.Apps) > 0 {
			for _, app := range cfg.Apps {
				appTitle := fmt.Sprintf("• %s [%s] (%s)", app.ID, app.Branch, strings.Join(app.Arches, ", "))
				fmt.Fprintln(w, "  "+keyStyle.Render(appTitle))
				if app.Manifest != "" {
					fmt.Fprintf(w, "    %s %s\n", dimmedStyle.Render(fmt.Sprintf("%-16s", "manifest:")), valStyle.Render(app.Manifest))
				} else if len(app.Bundles) > 0 {
					fmt.Fprintf(w, "    %s %s\n", dimmedStyle.Render(fmt.Sprintf("%-16s", "bundles:")), dimmedStyle.Render(fmt.Sprintf("(%d bundle architectures)", len(app.Bundles))))
				} else if app.Sources != nil {
					fmt.Fprintf(w, "    %s %s\n", dimmedStyle.Render(fmt.Sprintf("%-16s", "sources:")), dimmedStyle.Render(fmt.Sprintf("(%d binaries, %s)", len(app.Sources.Binaries), app.Runtime)))
				}

				var ccacheStr string
				if app.CCache != nil {
					if *app.CCache {
						ccacheStr = boolTrueStyle.Render("true")
					} else {
						ccacheStr = boolFalseStyle.Render("false")
					}
				} else {
					ccacheStr = dimmedStyle.Render("(inherited)")
				}

				fmt.Fprintf(w, "    %s %s\n", dimmedStyle.Render(fmt.Sprintf("%-16s", "run_linter:")), func() string {
					if app.RunLinter {
						return boolTrueStyle.Render("true")
					}
					return boolFalseStyle.Render("false")
				}())
				fmt.Fprintf(w, "    %s %s\n", dimmedStyle.Render(fmt.Sprintf("%-16s", "ccache:")), ccacheStr)
				fmt.Fprintf(w, "    %s %s\n", dimmedStyle.Render(fmt.Sprintf("%-16s", "ccache_dir:")), valStyle.Render(app.CCacheDir))
				fmt.Fprintf(w, "    %s %s\n", dimmedStyle.Render(fmt.Sprintf("%-16s", "state_dir:")), valStyle.Render(app.StateDir))

				var noInstallDepsStr string
				if app.NoInstallDeps != nil {
					if *app.NoInstallDeps {
						noInstallDepsStr = boolTrueStyle.Render("true")
					} else {
						noInstallDepsStr = boolFalseStyle.Render("false")
					}
				} else {
					noInstallDepsStr = dimmedStyle.Render("(inherited)")
				}
				fmt.Fprintf(w, "    %s %s\n", dimmedStyle.Render(fmt.Sprintf("%-16s", "no_install_deps:")), noInstallDepsStr)

				var noFlathubStr string
				if app.NoFlathub != nil {
					if *app.NoFlathub {
						noFlathubStr = boolTrueStyle.Render("true")
					} else {
						noFlathubStr = boolFalseStyle.Render("false")
					}
				} else {
					noFlathubStr = dimmedStyle.Render("(inherited)")
				}
				fmt.Fprintf(w, "    %s %s\n", dimmedStyle.Render(fmt.Sprintf("%-16s", "no_flathub:")), noFlathubStr)
			}
		} else {
			fmt.Fprintln(w, "  "+dimmedStyle.Render("(no applications configured)"))
		}
		fmt.Fprintln(w)

		// 7. Active Overrides
		fmt.Fprintln(w, sectionStyle.Render("ACTIVE OVERRIDES"))
		if len(envOverrides) == 0 && len(flagOverrides) == 0 {
			fmt.Fprintln(w, "  "+dimmedStyle.Render("No overrides in effect."))
		} else {
			warningStyle := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("214"))
			fmt.Fprintln(w, "  "+warningStyle.Render("⚠ The following environment variables or CLI flags are in effect:"))
			for _, env := range envOverrides {
				fmt.Fprintf(w, "  • %s %s\n", dimmedStyle.Render(fmt.Sprintf("%-12s", "Environment:")), valStyle.Render(env))
			}
			for _, flag := range flagOverrides {
				fmt.Fprintf(w, "  • %s %s\n", dimmedStyle.Render(fmt.Sprintf("%-12s", "CLI Flag:")), valStyle.Render(flag))
			}
		}

		return nil
	},
}

func init() {
	RootCmd.AddCommand(configCmd)
	configCmd.AddCommand(configGetCmd)
	configCmd.AddCommand(configSetCmd)
	configCmd.AddCommand(configShowCmd)

	configGetCmd.Flags().StringVar(&configGetAppID, "app-id", "", "target application ID for multi-app configuration lookups")
	configGetCmd.Flags().StringVar(&configGetAppID, "app", "", "deprecated alias for --app-id")
	_ = configGetCmd.Flags().MarkDeprecated("app", "please use --app-id instead")
}

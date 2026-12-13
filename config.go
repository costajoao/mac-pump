package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

type Config struct {
	// Below this much free space the aggressive cleaners also run.
	LowDiskGB int `json:"low_disk_gb"`
	// Caches that are only wiped once they pass a size, so builds stay warm.
	// Keys are cleaner names; a cleaner without an entry has no limit.
	LimitsGB map[string]int `json:"limits_gb"`
	// Deprecated since 0.2.0: read for one release, use limits_gb instead.
	GoBuildMaxGB     *int `json:"go_build_max_gb,omitempty"`
	NpmCacheMaxGB    *int `json:"npm_cache_max_gb,omitempty"`
	PoetryCacheMaxGB *int `json:"poetry_cache_max_gb,omitempty"`
	// Install new releases without asking. A new release is always announced.
	AutoUpdate bool `json:"auto_update"`
	// Cleaner names to skip entirely.
	Disable []string `json:"disable"`
	// Extra directories to measure in `scan`.
	Watch     []string        `json:"watch"`
	Worktrees WorktreesConfig `json:"worktrees"`
}

type WorktreesConfig struct {
	Enabled            bool     `json:"enabled"`
	Roots              []string `json:"roots"`
	IdleDays           int      `json:"idle_days"`
	DeleteRemoteBranch bool     `json:"delete_remote_branch"`
	// Git-ignored names that are safe to lose with a worktree. A worktree
	// holding any other ignored file is kept.
	Disposable []string `json:"disposable"`
}

func defaultConfig() Config {
	return Config{
		LowDiskGB: 40,
		LimitsGB: map[string]int{
			"go-build": 10, "npm": 5, "yarn": 5, "bun": 5, "cargo": 5, "pip": 2, "poetry": 2, "cocoapods": 2,
			"swiftpm": 2, "xcode-previews": 2, "simulator-caches": 2, "android-studio": 5, "konan": 2,
		},
		Disable: []string{},
		Watch:   []string{},
		Worktrees: WorktreesConfig{Roots: []string{}, IdleDays: 2, Disposable: []string{
			"node_modules", "dist", "build", "out", "target", "coverage", "tmp",
			".next", ".nuxt", ".svelte-kit", ".turbo", ".vite", ".parcel-cache", ".cache",
			"__pycache__", ".venv", "venv", ".pytest_cache", ".mypy_cache", ".ruff_cache",
			".gradle", ".terraform", ".eslintcache", "*.tsbuildinfo", ".DS_Store",
		}},
	}
}

func configPath(home string) string {
	if x := os.Getenv("XDG_CONFIG_HOME"); x != "" {
		return filepath.Join(x, "mac-pump", "config.json")
	}
	return filepath.Join(home, ".config", "mac-pump", "config.json")
}

// loadConfig overlays the file on the defaults. A missing file is fine; an
// unknown key is an error so a typo never silently disables a safety setting.
func loadConfig(path string) (Config, error) {
	cfg := defaultConfig()
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return cfg, nil
	}
	if err != nil {
		return cfg, err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return cfg, fmt.Errorf("%s: %w", path, err)
	}
	for name, old := range map[string]**int{"go-build": &cfg.GoBuildMaxGB, "npm": &cfg.NpmCacheMaxGB, "poetry": &cfg.PoetryCacheMaxGB} {
		if *old != nil {
			cfg.LimitsGB[name] = **old
			*old = nil // never written back
		}
	}
	return cfg, nil
}

// setConfig changes one setting and writes the whole effective config back.
// Keys: low_disk_gb <1-1000>, worktrees.enabled <true|false>,
// auto_update <true|false>, disable.<cleaner> <true|false>.
func setConfig(path, key, value string) error {
	cfg, err := loadConfig(path)
	if err != nil {
		return err
	}
	flag, flagErr := strconv.ParseBool(value)
	switch name, isCleaner := strings.CutPrefix(key, "disable."); {
	case key == "low_disk_gb":
		n, err := strconv.Atoi(value)
		if err != nil || n < 1 || n > 1000 {
			return fmt.Errorf("low_disk_gb must be a number from 1 to 1000, got %q", value)
		}
		cfg.LowDiskGB = n
	case flagErr != nil:
		return fmt.Errorf("%s must be true or false, got %q", key, value)
	case key == "worktrees.enabled":
		cfg.Worktrees.Enabled = flag
	case key == "auto_update":
		cfg.AutoUpdate = flag
	case isCleaner && knownCleaner(name):
		cfg.Disable = slices.DeleteFunc(cfg.Disable, func(d string) bool { return d == name })
		if flag {
			cfg.Disable = append(cfg.Disable, name)
		}
	default:
		return fmt.Errorf("unknown setting %q", key)
	}
	data, _ := json.MarshalIndent(cfg, "", "  ")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	// Written beside the file and renamed, so a crash never leaves half a config.
	if err := os.WriteFile(path+".new", append(data, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(path+".new", path)
}

func knownCleaner(name string) bool {
	return slices.ContainsFunc(cleaners(), func(c cleaner) bool { return c.name == name })
}

func expand(home, p string) string {
	if p == "~" {
		return home
	}
	if strings.HasPrefix(p, "~/") {
		return filepath.Join(home, p[2:])
	}
	return p
}

func (c Config) disabled(name string) bool {
	for _, d := range c.Disable {
		if d == name {
			return true
		}
	}
	return false
}

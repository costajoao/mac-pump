package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

type Config struct {
	// Below this much free space the aggressive cleaners also run.
	LowDiskGB int `json:"low_disk_gb"`
	// Caches that are only wiped once they pass a size, so builds stay warm.
	GoBuildMaxGB     int `json:"go_build_max_gb"`
	NpmCacheMaxGB    int `json:"npm_cache_max_gb"`
	PoetryCacheMaxGB int `json:"poetry_cache_max_gb"`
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
		LowDiskGB:        40,
		GoBuildMaxGB:     10,
		NpmCacheMaxGB:    5,
		PoetryCacheMaxGB: 2,
		Disable:          []string{},
		Watch:            []string{},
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
	return cfg, nil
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

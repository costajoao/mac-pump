package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// env is what every cleaner gets: the config, whether this is a dry run, and
// whether the disk is low enough to justify the aggressive tier.
type env struct {
	ctx  context.Context
	cfg  Config
	home string
	dry  bool
	low  bool
}

// cleaner removes one kind of regenerable data. Everything here can be rebuilt
// or downloaded again; nothing a user authored is ever a target.
type cleaner struct {
	name    string
	about   string                // what the data is
	action  string                // what cleaning does
	need    string                // binary that must be installed, if any
	lowOnly bool                  // runs only when the disk is low
	paths   func(e *env) []string // what `scan` measures
	limitGB func(c Config) int    // only clean at or above this size; 0 = always
	run     func(e *env)
}

func cleaners() []cleaner {
	return []cleaner{
		{
			name: "go-build", about: "Go build cache", action: "go clean -cache", need: "go",
			paths: func(e *env) []string {
				return []string{goEnv("GOCACHE", filepath.Join(e.home, "Library/Caches/go-build"))}
			},
			limitGB: func(c Config) int { return c.GoBuildMaxGB },
			run:     func(e *env) { e.exec("go", "clean", "-cache") },
		},
		{
			name: "pnpm", about: "pnpm store", action: "prune packages no project references", need: "pnpm",
			paths: func(e *env) []string { return []string{filepath.Join(e.home, "Library/pnpm/store")} },
			run:   func(e *env) { e.exec("pnpm", "store", "prune") },
		},
		{
			name: "uv", about: "uv cache", action: "prune unused entries", need: "uv",
			paths: func(e *env) []string { return []string{filepath.Join(e.home, ".cache/uv")} },
			run:   func(e *env) { e.exec("uv", "cache", "prune") },
		},
		{
			name: "npm", about: "npm cache", action: "delete the cache",
			paths:   func(e *env) []string { return []string{filepath.Join(e.home, ".npm/_cacache")} },
			limitGB: func(c Config) int { return c.NpmCacheMaxGB },
			run:     func(e *env) { e.remove(filepath.Join(e.home, ".npm/_cacache")) },
		},
		{
			name: "poetry", about: "Poetry cache", action: "delete downloads, keep virtualenvs",
			paths: func(e *env) []string {
				base := filepath.Join(e.home, "Library/Caches/pypoetry")
				return []string{filepath.Join(base, "cache"), filepath.Join(base, "artifacts")}
			},
			limitGB: func(c Config) int { return c.PoetryCacheMaxGB },
			run: func(e *env) {
				base := filepath.Join(e.home, "Library/Caches/pypoetry")
				e.remove(filepath.Join(base, "cache"))
				e.remove(filepath.Join(base, "artifacts"))
			},
		},
		{
			name: "homebrew", about: "Homebrew downloads", action: "brew cleanup, older than 7 days", need: "brew",
			paths: func(e *env) []string { return []string{filepath.Join(e.home, "Library/Caches/Homebrew")} },
			run:   func(e *env) { e.exec("brew", "cleanup", "-s", "--prune=7") },
		},
		{
			name: "docker", about: "Docker untagged images and build cache", action: "prune, never volumes", need: "docker",
			run: func(e *env) {
				if !dockerUp(e.ctx) {
					logf("  docker is not running, skipped")
					return
				}
				e.exec("docker", "image", "prune", "-f")
				e.exec("docker", "builder", "prune", "-f", "--filter", "until=168h")
			},
		},
		{
			name: "browser-clones", about: "Chromium app clones left by unclean exits", action: "delete stale clones",
			paths: func(e *env) []string { return cloneRoots() },
			run: func(e *env) {
				for _, c := range staleClones(time.Now(), browserUptime()+time.Hour) {
					e.remove(c)
				}
			},
		},
		{
			name: "gcloud-logs", about: "gcloud CLI logs (never rotated)", action: "delete logs older than 30 days",
			paths: func(e *env) []string { return []string{filepath.Join(e.home, ".config/gcloud/logs")} },
			run: func(e *env) {
				e.removeFiles(olderThan(filepath.Join(e.home, ".config/gcloud/logs"), 30*24*time.Hour), "log files older than 30 days")
			},
		},
		{
			name: "docker-unused", about: "Docker images unused for 14 days", action: "prune", need: "docker", lowOnly: true,
			run: func(e *env) {
				if dockerUp(e.ctx) {
					e.exec("docker", "image", "prune", "-a", "-f", "--filter", "until=336h")
				}
			},
		},
		{
			name: "go-modcache", about: "Go module cache", action: "go clean -modcache", need: "go", lowOnly: true,
			paths: func(e *env) []string { return []string{goEnv("GOMODCACHE", filepath.Join(e.home, "go/pkg/mod"))} },
			run:   func(e *env) { e.exec("go", "clean", "-modcache") },
		},
		{
			name: "snapshots", about: "Time Machine local snapshots", action: "ask macOS to thin them", lowOnly: true,
			// Snapshots pin every block deleted since they were taken, so nothing
			// above shows up as free space until they go.
			run: func(e *env) { e.exec("tmutil", "thinlocalsnapshots", "/", "50000000000", "4") },
		},
	}
}

// plan says whether a cleaner would run and why not when it would not.
func (c cleaner) plan(e *env, size int64) (run bool, reason string) {
	switch {
	case e.cfg.disabled(c.name):
		return false, "disabled in config"
	case c.need != "" && !have(c.need):
		return false, c.need + " not installed"
	case c.lowOnly && !e.low:
		return false, "only when free space is under " + strconv.Itoa(e.cfg.LowDiskGB) + " GB"
	}
	if c.limitGB != nil {
		if limit := c.limitGB(e.cfg); limit > 0 && size < int64(limit)*gb {
			return false, "under the " + strconv.Itoa(limit) + " GB limit"
		}
	}
	return true, c.action
}

func (c cleaner) measured(e *env) []string {
	if c.paths == nil {
		return nil
	}
	return c.paths(e)
}

func have(bin string) bool { _, err := exec.LookPath(bin); return err == nil }

func goEnv(key, fallback string) string {
	if have("go") {
		if v := output("go", "env", key); v != "" {
			return v
		}
	}
	return fallback
}

func dockerUp(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	return exec.CommandContext(ctx, "docker", "info").Run() == nil
}

// exec runs a cleanup command, or only names it on a dry run.
func (e *env) exec(name string, args ...string) {
	line := name + " " + strings.Join(args, " ")
	if e.dry {
		logf("  would run: %s", line)
		return
	}
	logf("  run: %s", line)
	if out, err := exec.CommandContext(e.ctx, name, args...).CombinedOutput(); err != nil && e.ctx.Err() == nil {
		logf("  failed: %v %s", err, lastLine(out))
	}
}

// remove deletes a path, refusing anything outside the home directory or the
// per-user temp area so a bad config or a bug cannot reach system files.
func (e *env) remove(path string) {
	if !e.removable(path) {
		logf("  refused to delete %s", path)
		return
	}
	if _, err := os.Lstat(path); err != nil {
		return
	}
	if e.dry {
		logf("  would delete: %s", tilde(e.home, path))
		return
	}
	logf("  delete: %s", tilde(e.home, path))
	if err := os.RemoveAll(path); err != nil {
		logf("  failed: %v", err)
	}
}

// removeFiles deletes many small files and reports them as one line.
func (e *env) removeFiles(files []string, what string) {
	if len(files) == 0 {
		return
	}
	if e.dry {
		logf("  would delete: %d %s", len(files), what)
		return
	}
	deleted := 0
	for _, f := range files {
		if e.removable(f) && os.Remove(f) == nil {
			deleted++
		}
	}
	logf("  deleted: %d %s", deleted, what)
}

func (e *env) removable(path string) bool {
	clean := filepath.Clean(path)
	if clean != path || !filepath.IsAbs(path) {
		return false
	}
	for _, root := range append(cloneRoots(), e.home) {
		rel, err := filepath.Rel(root, clean)
		if err == nil && rel != "." && !strings.HasPrefix(rel, "..") {
			// Directly under home is too broad: ~/Documents is never a cache.
			return root != e.home || strings.Contains(rel, "/")
		}
	}
	return false
}

func lastLine(out []byte) string {
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	return lines[len(lines)-1]
}

// cloneRoots lists the per-app folders where Chromium browsers keep a full
// clone of themselves for code-signature checks.
func cloneRoots() []string {
	tmp := output("getconf", "DARWIN_USER_TEMP_DIR")
	if tmp == "" {
		return nil
	}
	roots, _ := filepath.Glob(filepath.Join(filepath.Dir(filepath.Clean(tmp)), "X", "*.code_sign_clone"))
	return roots
}

// staleClones returns clones older than keep. A running browser still needs
// the clone made when it started, so keep is at least its uptime.
func staleClones(now time.Time, keep time.Duration) []string {
	var stale []string
	for _, root := range cloneRoots() {
		entries, _ := os.ReadDir(root)
		for _, d := range entries {
			if info, err := d.Info(); err == nil && d.IsDir() && now.Sub(info.ModTime()) > keep {
				stale = append(stale, filepath.Join(root, d.Name()))
			}
		}
	}
	return stale
}

var chromiumBrowsers = []string{"Google Chrome", "Brave Browser", "Microsoft Edge", "Chromium", "Arc", "Vivaldi", "Opera"}

// browserUptime is how long the oldest running Chromium browser has been up.
func browserUptime() time.Duration {
	var longest time.Duration
	for _, line := range strings.Split(output("ps", "-axo", "etime=,comm="), "\n") {
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		comm := strings.Join(f[1:], " ")
		for _, b := range chromiumBrowsers {
			if strings.HasSuffix(comm, "/"+b) {
				if d := parseEtime(f[0]); d > longest {
					longest = d
				}
			}
		}
	}
	return longest
}

// parseEtime reads the ps elapsed-time format [[dd-]hh:]mm:ss.
func parseEtime(s string) time.Duration {
	var days int
	if i := strings.Index(s, "-"); i >= 0 {
		days, _ = strconv.Atoi(s[:i])
		s = s[i+1:]
	}
	var secs int
	for _, part := range strings.Split(s, ":") {
		n, err := strconv.Atoi(part)
		if err != nil {
			return 0
		}
		secs = secs*60 + n
	}
	return time.Duration(days)*24*time.Hour + time.Duration(secs)*time.Second
}

// olderThan lists regular files under dir not modified for at least age.
func olderThan(dir string, age time.Duration) []string {
	var old []string
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return nil
		}
		if info, err := d.Info(); err == nil && time.Since(info.ModTime()) > age {
			old = append(old, p)
		}
		return nil
	})
	return old
}

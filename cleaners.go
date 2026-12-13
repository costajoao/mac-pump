package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// env is what every cleaner gets: the config, whether this is a dry run, and
// whether the disk is low enough to justify the aggressive tier.
type env struct {
	ctx     context.Context
	cfg     Config
	home    string
	dry     bool
	low     bool
	memo    map[string]string // answers from ask, one per command
	current cleaner           // the cleaner being run, for removePaths
}

// cleaner removes one kind of regenerable data. Everything here can be rebuilt
// or downloaded again; nothing a user authored is ever a target.
type cleaner struct {
	name    string
	about   string                // what the data is
	action  string                // what cleaning does
	need    string                // binary that must be installed, if any
	lowOnly bool                  // runs only when the disk is low
	ready   func(e *env) string   // extra precondition; returns why not, or ""
	hold    func(e *env) string   // data is there but should stay; returns why, or ""
	paths   func(e *env) []string // where the data is, asked from the tool when possible
	run     func(e *env)
}

func cleaners() []cleaner {
	return []cleaner{
		{
			name: "go-build", about: "Go build cache", action: "go clean -cache", need: "go",
			paths: func(e *env) []string {
				return []string{e.ask(filepath.Join(e.home, "Library/Caches/go-build"), "go", "env", "GOCACHE")}
			},
			run: func(e *env) { e.exec("go", "clean", "-cache") },
		},
		{
			name: "pnpm", about: "pnpm store", action: "prune packages no project references", need: "pnpm",
			paths: func(e *env) []string {
				return []string{e.ask(filepath.Join(e.home, "Library/pnpm/store"), "pnpm", "store", "path")}
			},
			run: func(e *env) { e.exec("pnpm", "store", "prune") },
		},
		{
			// pnpm keeps one store per store format and only ever prunes the
			// current one, so stores from older pnpm versions pile up untouched.
			name: "pnpm-old-stores", about: "pnpm stores from older pnpm versions", action: "delete stores unused for 90 days", need: "pnpm",
			paths: oldPnpmStores,
			hold: func(e *env) string {
				if len(stalePnpmStores(e)) == 0 {
					return "still used in the last 90 days"
				}
				return ""
			},
			run: func(e *env) {
				for _, store := range stalePnpmStores(e) {
					e.remove(store)
				}
			},
		},
		{
			name: "uv", about: "uv cache", action: "prune unused entries", need: "uv",
			paths: func(e *env) []string {
				return []string{e.ask(filepath.Join(e.home, ".cache/uv"), "uv", "cache", "dir")}
			},
			run: func(e *env) { e.exec("uv", "cache", "prune") },
		},
		{
			name: "npm", about: "npm cache", action: "delete the cache",
			paths: func(e *env) []string {
				return []string{filepath.Join(e.ask(filepath.Join(e.home, ".npm"), "npm", "config", "get", "cache"), "_cacache")}
			},
			run: func(e *env) {
				if have("npm") {
					e.exec("npm", "cache", "clean", "--force")
					return
				}
				removePaths(e)
			},
		},
		{
			name: "yarn", about: "Yarn cache", action: "yarn cache clean", need: "yarn",
			paths: func(e *env) []string {
				return []string{e.ask(filepath.Join(e.home, "Library/Caches/Yarn"), "yarn", "cache", "dir")}
			},
			run: func(e *env) { e.exec("yarn", "cache", "clean") },
		},
		{
			name: "bun", about: "Bun install cache", action: "bun pm cache rm", need: "bun",
			paths: func(e *env) []string {
				return []string{e.ask(filepath.Join(e.home, ".bun/install/cache"), "bun", "pm", "cache")}
			},
			run: func(e *env) { e.exec("bun", "pm", "cache", "rm") },
		},
		{
			name: "pip", about: "pip cache", action: "pip cache purge", need: "pip3",
			paths: func(e *env) []string {
				return []string{e.ask(filepath.Join(e.home, "Library/Caches/pip"), "pip3", "cache", "dir")}
			},
			run: func(e *env) { e.exec("pip3", "cache", "purge") },
		},
		{
			name: "poetry", about: "Poetry cache", action: "delete downloads, keep virtualenvs",
			paths: func(e *env) []string {
				base := e.ask(filepath.Join(e.home, "Library/Caches/pypoetry"), "poetry", "config", "cache-dir")
				return []string{filepath.Join(base, "cache"), filepath.Join(base, "artifacts")}
			},
			run: removePaths,
		},
		{
			name: "poetry-envs", about: "Poetry virtualenvs", action: "delete virtualenvs untouched for 30 days",
			paths: func(e *env) []string { return []string{poetryEnvs(e)} },
			hold: func(e *env) string {
				if len(stalePoetryEnvs(e)) == 0 {
					return "all changed in the last 30 days"
				}
				return ""
			},
			run: func(e *env) {
				for _, d := range stalePoetryEnvs(e) {
					e.remove(d)
				}
			},
		},
		{
			name: "cargo", about: "Cargo registry and git checkouts", action: "delete downloaded crates", need: "cargo",
			paths: func(e *env) []string {
				base := envOr("CARGO_HOME", filepath.Join(e.home, ".cargo"))
				return []string{filepath.Join(base, "registry/cache"), filepath.Join(base, "registry/src"), filepath.Join(base, "git/checkouts")}
			},
			run: removePaths,
		},
		{
			name: "cocoapods", about: "CocoaPods cache", action: "pod cache clean --all", need: "pod",
			paths: func(e *env) []string { return []string{filepath.Join(e.home, "Library/Caches/CocoaPods")} },
			run:   func(e *env) { e.exec("pod", "cache", "clean", "--all") },
		},
		{
			name: "swiftpm", about: "Swift Package Manager cache", action: "delete the cache",
			paths: func(e *env) []string { return []string{filepath.Join(e.home, "Library/Caches/org.swift.swiftpm")} },
			run:   removePaths,
		},
		{
			name: "xcode-previews", about: "SwiftUI preview simulators", action: "delete them",
			paths: func(e *env) []string {
				return []string{filepath.Join(e.home, "Library/Developer/Xcode/UserData/Previews")}
			},
			run: removePaths,
		},
		{
			name: "simulator-caches", about: "iOS simulator caches", action: "delete the caches",
			paths: func(e *env) []string {
				return []string{filepath.Join(e.home, "Library/Developer/CoreSimulator/Caches")}
			},
			run: removePaths,
		},
		{
			name: "android-studio", about: "Android Studio caches and indexes", action: "delete the caches",
			paths: func(e *env) []string {
				found, _ := filepath.Glob(filepath.Join(e.home, "Library/Caches/Google/AndroidStudio*"))
				return found
			},
			run: removePaths,
		},
		{
			name: "konan", about: "Kotlin/Native compiler cache", action: "delete the cache",
			paths: func(e *env) []string { return []string{filepath.Join(e.home, ".konan/cache")} },
			run:   removePaths,
		},
		{
			name: "homebrew", about: "Homebrew downloads", action: "brew cleanup, older than 7 days", need: "brew",
			paths: func(e *env) []string {
				return []string{e.ask(filepath.Join(e.home, "Library/Caches/Homebrew"), "brew", "--cache")}
			},
			run: func(e *env) { e.exec("brew", "cleanup", "-s", "--prune=7") },
		},
		{
			name: "xcode-derived", about: "Xcode DerivedData", action: "delete projects not built for 30 days",
			paths: func(e *env) []string { return []string{derivedData(e)} },
			run: func(e *env) {
				for _, d := range staleChildren(derivedData(e), 30*24*time.Hour, "info.plist") {
					e.remove(d)
				}
			},
		},
		{
			name: "xcode-devices", about: "Xcode device support files", action: "delete versions unused for 90 days",
			paths: func(e *env) []string {
				return []string{filepath.Join(e.home, "Library/Developer/Xcode/iOS DeviceSupport")}
			},
			run: func(e *env) {
				for _, d := range staleChildren(e.current.paths(e)[0], 90*24*time.Hour, "") {
					e.remove(d)
				}
			},
		},
		{
			name: "xcode-simulators", about: "Simulators for runtimes that are gone", action: "simctl delete unavailable", need: "xcrun",
			ready: func(e *env) string {
				if !strings.Contains(e.ask("", "xcode-select", "-p"), ".app/") {
					return "Xcode not installed"
				}
				return ""
			},
			run: func(e *env) { e.exec("xcrun", "simctl", "delete", "unavailable") },
		},
		{
			name: "docker", about: "Docker untagged images and build cache", action: "prune, never volumes", need: "docker",
			run: func(e *env) {
				if !dockerUp(e.context()) {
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
			name: "mail-downloads", about: "Attachments opened from Mail", action: "delete copies older than 30 days",
			paths: func(e *env) []string {
				return []string{filepath.Join(e.home, "Library/Containers/com.apple.mail/Data/Library/Mail Downloads")}
			},
			run: func(e *env) {
				// copies only: the message in Mail keeps the attachment
				e.removeFiles(olderThan(e.current.paths(e)[0], 30*24*time.Hour), "attachment copies older than 30 days")
			},
		},
		{
			name: "docker-unused", about: "Docker images unused for 14 days", action: "prune", need: "docker", lowOnly: true,
			run: func(e *env) {
				if dockerUp(e.context()) {
					e.exec("docker", "image", "prune", "-a", "-f", "--filter", "until=336h")
				}
			},
		},
		{
			name: "go-modcache", about: "Go module cache", action: "go clean -modcache", need: "go", lowOnly: true,
			paths: func(e *env) []string {
				return []string{e.ask(filepath.Join(e.home, "go/pkg/mod"), "go", "env", "GOMODCACHE")}
			},
			run: func(e *env) { e.exec("go", "clean", "-modcache") },
		},
		{
			name: "pub-cache", about: "Dart and Flutter package cache", action: "delete downloaded packages", lowOnly: true,
			paths: func(e *env) []string {
				base := envOr("PUB_CACHE", filepath.Join(e.home, ".pub-cache"))
				return []string{filepath.Join(base, "hosted"), filepath.Join(base, "git")}
			},
			// Tools installed with `dart pub global activate` run straight from these packages.
			hold: func(e *env) string {
				if tools, _ := os.ReadDir(filepath.Join(envOr("PUB_CACHE", filepath.Join(e.home, ".pub-cache")), "global_packages")); len(tools) > 0 {
					return "globally activated Dart tools depend on it"
				}
				return ""
			},
			run: removePaths,
		},
		{
			name: "gradle", about: "Gradle caches", action: "delete the caches", lowOnly: true,
			paths: func(e *env) []string {
				return []string{filepath.Join(envOr("GRADLE_USER_HOME", filepath.Join(e.home, ".gradle")), "caches")}
			},
			run: removePaths,
		},
		{
			name: "snapshots", about: "Time Machine local snapshots", action: "ask macOS to thin them", lowOnly: true,
			// Snapshots pin every block deleted since they were taken, so nothing
			// above shows up as free space until they go.
			run: func(e *env) { e.exec("tmutil", "thinlocalsnapshots", "/", "50000000000", "4") },
		},
	}
}

// plan says whether a cleaner would run, and why not when it would not.
// absent means the tool or its data is not on this machine at all.
func (c cleaner) plan(e *env, size int64, present bool) (run bool, reason string, absent bool) {
	switch {
	case e.cfg.disabled(c.name):
		return false, "disabled in config", false
	case c.need != "" && !have(c.need):
		return false, c.need + " not installed", true
	case c.paths != nil && !present:
		return false, "nothing there", true
	}
	if c.ready != nil {
		if why := c.ready(e); why != "" {
			return false, why, true
		}
	}
	if c.lowOnly && !e.low {
		return false, "only when free space is under " + strconv.Itoa(e.cfg.LowDiskGB) + " GB", false
	}
	if limit := e.cfg.LimitsGB[c.name]; limit > 0 && size < int64(limit)*gb {
		return false, "under the " + strconv.Itoa(limit) + " GB limit", false
	}
	if c.hold != nil {
		if why := c.hold(e); why != "" {
			return false, why, false
		}
	}
	return true, c.action, false
}

func (c cleaner) measured(e *env) []string {
	if c.paths == nil {
		return nil
	}
	return c.paths(e)
}

func anyExists(paths []string) bool {
	for _, p := range paths {
		if _, err := os.Lstat(p); err == nil {
			return true
		}
	}
	return false
}

func have(bin string) bool { _, err := exec.LookPath(bin); return err == nil }

func envOr(key, fallback string) string {
	if v := os.Getenv(key); filepath.IsAbs(v) {
		return v
	}
	return fallback
}

// ask runs a tool to learn where it keeps its data, so a relocated cache is
// still found. The answer must be one absolute path; anything else, a missing
// tool, or a slow one gives the fallback. Each command runs once per process.
func (e *env) ask(fallback, name string, args ...string) string {
	key := name + " " + strings.Join(args, " ")
	if v, ok := e.memo[key]; ok {
		return v
	}
	answer := fallback
	if have(name) {
		ctx, cancel := context.WithTimeout(e.context(), 15*time.Second)
		out, err := e.command(ctx, name, args...).Output()
		cancel()
		if v := strings.TrimSpace(string(out)); err == nil && filepath.IsAbs(v) && !strings.Contains(v, "\n") {
			answer = filepath.Clean(v)
		}
	}
	if e.memo == nil {
		e.memo = map[string]string{}
	}
	e.memo[key] = answer
	return answer
}

// command builds every tool invocation. Package managers load config from the
// working directory, and some of it is executable (a .yarnrc.yml yarnPath, a
// .pnpmfile.cjs), so running mac-pump inside a cloned repository must not let
// that repository decide what runs or which path gets cleaned. The home
// directory is used instead: its config is the user's own.
func (e *env) command(ctx context.Context, name string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = e.home
	if cmd.Dir == "" {
		cmd.Dir = "/"
	}
	return cmd
}

func (e *env) context() context.Context {
	if e.ctx == nil {
		return context.Background()
	}
	return e.ctx
}

func dockerUp(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	return exec.CommandContext(ctx, "docker", "info").Run() == nil
}

var storeVersion = regexp.MustCompile(`^v[0-9]+$`)

// oldPnpmStores lists the store folders next to the one pnpm uses now.
func oldPnpmStores(e *env) []string {
	current := e.ask("", "pnpm", "store", "path")
	if current == "" {
		return nil
	}
	var old []string
	entries, _ := os.ReadDir(filepath.Dir(current))
	for _, d := range entries {
		p := filepath.Join(filepath.Dir(current), d.Name())
		// Only a folder that is named and laid out like a pnpm store counts.
		if p != current && d.IsDir() && storeVersion.MatchString(d.Name()) &&
			(anyExists([]string{filepath.Join(p, "files"), filepath.Join(p, "index")})) {
			old = append(old, p)
		}
	}
	return old
}

func stalePnpmStores(e *env) []string {
	var stale []string
	for _, store := range oldPnpmStores(e) {
		if time.Since(newestChange(store, 2)) > 90*24*time.Hour {
			stale = append(stale, store)
		}
	}
	return stale
}

func poetryEnvs(e *env) string {
	return filepath.Join(e.ask(filepath.Join(e.home, "Library/Caches/pypoetry"), "poetry", "config", "cache-dir"), "virtualenvs")
}

// stalePoetryEnvs lists virtualenvs with no package installed or updated for
// 30 days. `poetry install` in the project rebuilds one.
// shortcut: nothing records when a virtualenv last ran, so one in daily use
// with frozen dependencies counts as stale; upgrade if Poetry starts recording use.
func stalePoetryEnvs(e *env) []string {
	var stale []string
	entries, _ := os.ReadDir(poetryEnvs(e))
	for _, d := range entries {
		// depth 3 reaches lib/pythonX.Y/site-packages, which changes on every install
		if p := filepath.Join(poetryEnvs(e), d.Name()); d.IsDir() && time.Since(newestChange(p, 3)) > 30*24*time.Hour {
			stale = append(stale, p)
		}
	}
	return stale
}

// newestChange is the latest modification among dir and its subfolders down
// to depth levels. A folder's own time only moves when its direct entries
// change, so looking a little deeper catches recent writes.
func newestChange(dir string, depth int) time.Time {
	var newest time.Time
	base := strings.Count(filepath.Clean(dir), "/")
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return nil
		}
		if info, err := d.Info(); err == nil && info.ModTime().After(newest) {
			newest = info.ModTime()
		}
		if strings.Count(p, "/")-base >= depth {
			return filepath.SkipDir
		}
		return nil
	})
	return newest
}

// derivedData honors a custom location set in Xcode's preferences.
func derivedData(e *env) string {
	return e.ask(filepath.Join(e.home, "Library/Developer/Xcode/DerivedData"),
		"defaults", "read", "com.apple.dt.Xcode", "IDECustomDerivedDataLocation")
}

// exec runs a cleanup command, or only names it on a dry run.
func (e *env) exec(name string, args ...string) {
	line := name + " " + strings.Join(args, " ")
	if e.dry {
		logf("  would run: %s", line)
		return
	}
	logf("  run: %s", line)
	if out, err := e.command(e.context(), name, args...).CombinedOutput(); err != nil && e.context().Err() == nil {
		logf("  failed: %v %s", err, lastLine(out))
	}
}

// removePaths deletes exactly what the running cleaner reports as its data.
func removePaths(e *env) {
	for _, p := range e.current.paths(e) {
		e.remove(p)
	}
}

// remove deletes a path, refusing anything outside the home directory or the
// per-user temp area so a bad config or a bug cannot reach system files.
func (e *env) remove(path string) {
	if !e.removable(path) {
		logf("  refused to delete %s", printable(path))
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

// staleChildren lists the folders directly under dir untouched for age. Some
// tools record use in a marker file instead of the folder itself, so the
// newer of the two counts.
func staleChildren(dir string, age time.Duration, marker string) []string {
	var stale []string
	entries, _ := os.ReadDir(dir)
	for _, d := range entries {
		info, err := d.Info()
		if err != nil || !d.IsDir() {
			continue
		}
		last := info.ModTime()
		if marker != "" {
			if m, err := os.Stat(filepath.Join(dir, d.Name(), marker)); err == nil && m.ModTime().After(last) {
				last = m.ModTime()
			}
		}
		if time.Since(last) > age {
			stale = append(stale, filepath.Join(dir, d.Name()))
		}
	}
	return stale
}

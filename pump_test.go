package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
)

func TestParseEtime(t *testing.T) {
	cases := map[string]time.Duration{
		"00:42":       42 * time.Second,
		"05:07":       5*time.Minute + 7*time.Second,
		"01:02:03":    time.Hour + 2*time.Minute + 3*time.Second,
		"11-04:04:00": 11*24*time.Hour + 4*time.Hour + 4*time.Minute,
		"garbage":     0,
	}
	for in, want := range cases {
		if got := parseEtime(in); got != want {
			t.Errorf("parseEtime(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestHuman(t *testing.T) {
	cases := map[int64]string{0: "0 B", 999: "999 B", 1500: "1.5 kB", 43 * gb: "43.0 GB", 2500 * gb: "2.5 TB"}
	for in, want := range cases {
		if got := human(in); got != want {
			t.Errorf("human(%d) = %q, want %q", in, got, want)
		}
	}
}

func TestParseSize(t *testing.T) {
	if got := parseSize("1024.00M"); got != 1<<30 {
		t.Errorf("parseSize(1024.00M) = %d", got)
	}
}

func TestPRContaining(t *testing.T) {
	prs := []mergedPR{{HeadRefName: "fix/a", HeadRefOid: "aaa", Number: 7}, {HeadRefName: "fix/b", HeadRefOid: "bbb", Number: 8}}
	behind := func(commit, of string) bool { return commit == "old" && of == "aaa" }
	never := func(string, string) bool { return false }

	if got := prContaining("fix/a", "aaa", prs, never); got != 7 {
		t.Errorf("head equal to the PR head: got %d, want 7", got)
	}
	if got := prContaining("fix/a", "old", prs, behind); got != 7 {
		t.Errorf("head behind the PR head: got %d, want 7", got)
	}
	if got := prContaining("fix/a", "newer", prs, never); got != 0 {
		t.Errorf("commits after the merge must not match: got %d", got)
	}
	if got := prContaining("fix/c", "aaa", prs, never); got != 0 {
		t.Errorf("another branch must not match: got %d", got)
	}
}

func TestPlan(t *testing.T) {
	e := &env{cfg: defaultConfig()}
	limited := cleaner{name: "go-build", action: "wipe"}
	if run, _, _ := limited.plan(e, 9*gb, true); run {
		t.Error("under the limit must not run")
	}
	if run, _, _ := limited.plan(e, 10*gb, true); !run {
		t.Error("at the limit must run")
	}
	low := cleaner{name: "y", lowOnly: true}
	if run, _, _ := low.plan(e, 0, true); run {
		t.Error("low-disk cleaner must not run with a healthy disk")
	}
	e.low = true
	if run, _, _ := low.plan(e, 0, true); !run {
		t.Error("low-disk cleaner must run when the disk is low")
	}
	e.cfg.Disable = []string{"y"}
	if run, _, _ := low.plan(e, 0, true); run {
		t.Error("disabled cleaner must not run")
	}
	if run, reason, absent := (cleaner{name: "z", need: "no-such-binary-xyz"}).plan(e, 0, true); run || reason == "" || !absent {
		t.Error("missing binary must not run, must say why, and must count as absent")
	}
	withPaths := cleaner{name: "p", paths: func(*env) []string { return nil }}
	if run, _, absent := withPaths.plan(e, 0, false); run || !absent {
		t.Error("a cleaner whose data is not on disk must be absent")
	}
	held := cleaner{name: "h", hold: func(*env) string { return "still in use" }}
	if run, reason, absent := held.plan(e, 0, true); run || absent || reason != "still in use" {
		t.Error("held data must stay and still be listed")
	}
	notReady := cleaner{name: "r", ready: func(*env) string { return "tool not set up" }}
	if run, reason, _ := notReady.plan(e, 0, true); run || reason != "tool not set up" {
		t.Error("an unmet precondition must stop the cleaner")
	}
}

func TestAsk(t *testing.T) {
	e := &env{}
	if got := e.ask("/fallback", "no-such-binary-xyz", "path"); got != "/fallback" {
		t.Errorf("missing tool: got %q", got)
	}
	if got := e.ask("/fallback", "echo", "/opt/cache/"); got != "/opt/cache" {
		t.Errorf("absolute answer should be used and cleaned: got %q", got)
	}
	if got := e.ask("/fallback", "echo", "not a path"); got != "/fallback" {
		t.Errorf("a relative answer must be ignored: got %q", got)
	}
	if got := e.ask("/fallback", "printf", "/a\\n/b"); got != "/fallback" {
		t.Errorf("a multi-line answer must be ignored: got %q", got)
	}
	if got := e.ask("/fallback", "false"); got != "/fallback" {
		t.Errorf("a failing tool must give the fallback: got %q", got)
	}
	if len(e.memo) != 5 {
		t.Errorf("each command should be remembered once, got %d", len(e.memo))
	}
}

func TestStaleChildren(t *testing.T) {
	dir := t.TempDir()
	old, fresh, touched := filepath.Join(dir, "old"), filepath.Join(dir, "fresh"), filepath.Join(dir, "touched")
	for _, d := range []string{old, fresh, touched} {
		os.Mkdir(d, 0o755)
	}
	past := time.Now().Add(-40 * 24 * time.Hour)
	os.Chtimes(old, past, past)
	os.Chtimes(touched, past, past)
	os.WriteFile(filepath.Join(touched, "info.plist"), nil, 0o644)
	os.Chtimes(touched, past, past) // writing the marker bumped the folder again
	got := staleChildren(dir, 30*24*time.Hour, "info.plist")
	if len(got) != 1 || got[0] != old {
		t.Errorf("staleChildren = %v, want only %s", got, old)
	}
}

func TestDirSizeOnceCountsHardLinksOnce(t *testing.T) {
	a, b := t.TempDir(), t.TempDir()
	file := filepath.Join(a, "blob")
	os.WriteFile(file, make([]byte, 1<<20), 0o644)
	if err := os.Link(file, filepath.Join(b, "blob")); err != nil {
		t.Skip("hard links not supported here")
	}
	sizes := dirSizesOnce([]string{a, b}, &sync.Map{}, nil)
	if total, one := sizes[a]+sizes[b], dirSize(a); total > one+one/2 {
		t.Errorf("hard-linked file counted twice: total %d, single %d", total, one)
	}
}

func TestDeepFolders(t *testing.T) {
	home := t.TempDir()
	for _, d := range []string{"Projects", "Library/Caches/tool", "Library/CloudStorage/Drive", "Library/Application Support/App"} {
		os.MkdirAll(filepath.Join(home, d), 0o755)
	}
	got := map[string]bool{}
	for _, p := range deepFolders(home) {
		got[tilde(home, p)] = true
	}
	for _, want := range []string{"~/Projects", "~/Library/Caches/tool", "~/Library/Application Support/App"} {
		if !got[want] {
			t.Errorf("missing %s in %v", want, got)
		}
	}
	// /dev is always another device: a mount inside home must be left out.
	os.Symlink("/dev", filepath.Join(home, "link-to-dev"))
	if home2, ok := device(home); ok {
		if dev, _ := device("/dev"); dev == home2 {
			t.Skip("/dev is on the same device here")
		}
	}
	for _, never := range []string{"~/Library", "~/Library/Caches", "~/Library/CloudStorage", "~/Library/CloudStorage/Drive", "~/link-to-dev"} {
		if got[never] {
			t.Errorf("%s must not be measured as one folder", never)
		}
	}
}

func TestRemovable(t *testing.T) {
	e := &env{home: "/Users/someone"}
	allowed := []string{"/Users/someone/.npm/_cacache", "/Users/someone/Library/Caches/pypoetry/cache"}
	refused := []string{"", "relative/path", "/", "/Users/someone", "/Users/someone/Documents", "/Users/other/.npm/_cacache",
		"/Users/someone/../other/x/y", "/etc/hosts", "/Users/someone/.npm/"}
	for _, p := range allowed {
		if !e.removable(p) {
			t.Errorf("should allow %q", p)
		}
	}
	for _, p := range refused {
		if e.removable(p) {
			t.Errorf("should refuse %q", p)
		}
	}
}

func TestRemoveDryRunKeepsFiles(t *testing.T) {
	home := t.TempDir()
	target := filepath.Join(home, ".npm", "_cacache")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	e := &env{ctx: context.Background(), home: home, dry: true}
	e.remove(target)
	if missing(target) {
		t.Fatal("dry run deleted the directory")
	}
	e.dry = false
	e.remove(target)
	if !missing(target) {
		t.Fatal("real run left the directory")
	}
}

func TestLoadConfig(t *testing.T) {
	dir := t.TempDir()
	if cfg, err := loadConfig(filepath.Join(dir, "none.json")); err != nil || cfg.LowDiskGB != 40 {
		t.Fatalf("missing file should give defaults, got %+v, %v", cfg, err)
	}
	path := filepath.Join(dir, "config.json")
	os.WriteFile(path, []byte(`{"low_disk_gb": 80, "worktrees": {"enabled": true, "roots": ["~/src"]}}`), 0o644)
	cfg, err := loadConfig(path)
	if err != nil || cfg.LowDiskGB != 80 || !cfg.Worktrees.Enabled || cfg.LimitsGB["go-build"] != 10 {
		t.Fatalf("overlay failed: %+v, %v", cfg, err)
	}
	os.WriteFile(path, []byte(`{"limits_gb": {"npm": 9}, "go_build_max_gb": 20}`), 0o644)
	cfg, err = loadConfig(path)
	if err != nil || cfg.LimitsGB["npm"] != 9 || cfg.LimitsGB["go-build"] != 20 || cfg.LimitsGB["cargo"] != 5 {
		t.Fatalf("limits: new key, deprecated key and defaults must all apply: %+v, %v", cfg.LimitsGB, err)
	}
	if cfg.Worktrees.DeleteRemoteBranch {
		t.Error("deleting remote branches must stay opt-in")
	}
	os.WriteFile(path, []byte(`{"low_disk_gbb": 80}`), 0o644)
	if _, err := loadConfig(path); err == nil {
		t.Error("an unknown key must be an error")
	}
}

func TestFindWorktrees(t *testing.T) {
	root := t.TempDir()
	linked := filepath.Join(root, "repo", "fix", "thing")
	plain := filepath.Join(root, "main-checkout")
	os.MkdirAll(linked, 0o755)
	os.MkdirAll(filepath.Join(plain, ".git"), 0o755)
	os.WriteFile(filepath.Join(linked, ".git"), []byte("gitdir: /somewhere"), 0o644)
	got := findWorktrees(root)
	if len(got) != 1 || got[0] != linked {
		t.Errorf("findWorktrees = %v, want only %s", got, linked)
	}
}

func TestAllOlderThan(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "fresh"), nil, 0o644)
	entries, _ := os.ReadDir(dir)
	if allOlderThan(entries, time.Hour) {
		t.Error("a fresh entry means an update may be staging: must not be old")
	}
	if allOlderThan(nil, time.Hour) {
		t.Error("an empty folder is nothing to remove")
	}
}

func TestRootOnly(t *testing.T) {
	// A folder owned by the test user is never root-only, and neither is a symlink to one.
	dir := t.TempDir()
	if rootOnly(dir, dir) && os.Geteuid() != 0 {
		t.Error("a user-owned folder must not be trusted")
	}
	link := filepath.Join(dir, "link")
	os.Symlink("/private/var/log", link)
	if rootOnly(link, link) {
		t.Error("a symlink must not be trusted")
	}
	if !rootOnly("/private/var", "/private/var/log") {
		t.Error("/private/var/log is root-owned and not group-writable")
	}
	if rootOnly("/private/var/log", "/private/tmp") {
		t.Error("a folder outside base must not be trusted")
	}
}

func TestRemoveInsideRefusesEscape(t *testing.T) {
	base, outside := t.TempDir(), t.TempDir()
	victim := filepath.Join(outside, "victim.1")
	os.WriteFile(victim, nil, 0o644)
	// A folder inside base swapped for a symlink that points outside it.
	os.Symlink(outside, filepath.Join(base, "sub"))
	if err := removeInside(base, "sub/victim.1", false); err == nil {
		t.Error("a delete through an escaping symlink must fail")
	}
	if missing(victim) {
		t.Fatal("the file outside base was deleted")
	}
	inside := filepath.Join(base, "old.1")
	os.WriteFile(inside, nil, 0o644)
	if err := removeInside(base, "old.1", false); err != nil || !missing(inside) {
		t.Errorf("a file inside base should be deleted: %v", err)
	}
}

func TestWorktreeState(t *testing.T) {
	disposable := defaultConfig().Worktrees.Disposable
	dirty, precious := worktreeState("!! node_modules/\n!! apps/web/.next/\n!! tsconfig.tsbuildinfo", disposable)
	if dirty || len(precious) != 0 {
		t.Errorf("only build output: dirty=%v precious=%v", dirty, precious)
	}
	dirty, precious = worktreeState("!! node_modules/\n!! .env\n!! data/export.csv", disposable)
	if dirty || len(precious) != 2 || precious[0] != ".env" {
		t.Errorf("local data must be precious: dirty=%v precious=%v", dirty, precious)
	}
	if dirty, _ = worktreeState(" M main.go\n!! node_modules/", disposable); !dirty {
		t.Error("a modified file must be dirty")
	}
	if dirty, _ = worktreeState("?? notes.txt", disposable); !dirty {
		t.Error("an untracked file must be dirty")
	}
}

func TestNewestChange(t *testing.T) {
	dir := t.TempDir()
	deep := filepath.Join(dir, "index", "ab")
	os.MkdirAll(deep, 0o755)
	past := time.Now().Add(-200 * 24 * time.Hour)
	for _, d := range []string{deep, filepath.Join(dir, "index"), dir} {
		os.Chtimes(d, past, past)
	}
	if got := newestChange(dir, 2); time.Since(got) < 199*24*time.Hour {
		t.Errorf("an untouched store should look old, got %v", got)
	}
	os.WriteFile(filepath.Join(deep, "pkg.json"), nil, 0o644) // a recent install touches a leaf folder
	if got := newestChange(dir, 2); time.Since(got) > time.Hour {
		t.Errorf("a recent write two levels down should count, got %v", got)
	}
}

func TestCommandsNeverRunInTheWorkingDirectory(t *testing.T) {
	home := t.TempDir()
	e := &env{home: home}
	if got := e.command(context.Background(), "true").Dir; got != home {
		t.Errorf("tools must run from home, not the current repository: got %q", got)
	}
	// pwd reports where the tool really ran.
	if got := e.ask("/fallback", "pwd"); got == "/fallback" || filepath.Base(got) != filepath.Base(home) {
		t.Errorf("ask ran in %q, want the home directory", got)
	}
}

func TestOldPnpmStoresOnlyMatchesStores(t *testing.T) {
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skip("needs a shell")
	}
	root := t.TempDir()
	for _, d := range []string{"v11/files", "v10/index", "v3/files", "v2-notes", "vault", "v9"} {
		os.MkdirAll(filepath.Join(root, d), 0o755)
	}
	e := &env{home: root, memo: map[string]string{"pnpm store path": filepath.Join(root, "v11")}}
	got := map[string]bool{}
	for _, p := range oldPnpmStores(e) {
		got[filepath.Base(p)] = true
	}
	if !got["v10"] || !got["v3"] || len(got) != 2 {
		t.Errorf("want only v10 and v3 (store layout, not the current one), got %v", got)
	}
}

func TestSystemScanAndReportRefusal(t *testing.T) {
	r := systemScan()
	for i := 1; i < len(r.Areas); i++ {
		if r.Areas[i].Bytes > r.Areas[i-1].Bytes {
			t.Fatal("areas must be sorted largest first")
		}
	}
	for _, a := range r.Areas {
		if a.Bytes <= 0 || a.Note == "" {
			t.Errorf("area %s must have a size and a note", a.Path)
		}
	}
	if os.Geteuid() != 0 {
		if r.Root {
			t.Error("an unprivileged scan must be marked partial")
		}
		if err := writeReport(r); err == nil {
			t.Error("an unprivileged user must not be able to write the report")
		}
	}
}

func TestAgo(t *testing.T) {
	if got := ago(time.Now().Add(-5 * time.Hour)); got != "5 hours ago" {
		t.Errorf("ago = %q", got)
	}
	if got := ago(time.Now().Add(-72 * time.Hour)); got != "3 days ago" {
		t.Errorf("ago = %q", got)
	}
}

func TestPrintableStripsEscapes(t *testing.T) {
	if got := printable("/Library/Caches/evil\x1b[2J\x07name\n"); got != "/Library/Caches/evil?[2J?name?" {
		t.Errorf("printable = %q", got)
	}
	if got := tilde("/Users/a", "/Users/a/x\x1b]0;t\x9c"); got != "~/x?]0;t?" {
		t.Errorf("tilde must sanitize too: %q", got)
	}
	if got := printable("~/Library/Application Support/Café"); got != "~/Library/Application Support/Café" {
		t.Errorf("ordinary names must pass through: %q", got)
	}
}

func TestCoarseReport(t *testing.T) {
	r := coarse(systemReport{Areas: []systemArea{
		{Path: "/big", Bytes: 7_654_321_000}, {Path: "/small", Bytes: 499_999_999}, {Path: "/edge", Bytes: 549_000_000},
	}})
	if len(r.Areas) != 2 || r.Areas[0].Bytes != 7_700_000_000 || r.Areas[1].Bytes != 500_000_000 {
		t.Errorf("want rounded sizes and no small areas, got %+v", r.Areas)
	}
}

func TestDue(t *testing.T) {
	now := time.Now()
	cases := []struct {
		ago  time.Duration
		low  bool
		want bool
	}{
		{time.Hour, false, false}, {24 * time.Hour, false, true},
		{time.Hour, true, false}, {7 * time.Hour, true, true}, {7 * time.Hour, false, false},
	}
	for _, c := range cases {
		if got := due(now.Add(-c.ago), now, c.low); got != c.want {
			t.Errorf("due(%v ago, low=%v) = %v", c.ago, c.low, got)
		}
	}
	if !due(time.Time{}, now, false) {
		t.Error("a first run is always due")
	}
}

func TestTopMemory(t *testing.T) {
	ps := ` 600000 /Applications/Google Chrome.app/Contents/MacOS/Google Chrome
 700000 /Applications/Google Chrome.app/Contents/Frameworks/X.framework/Helpers/Google Chrome Helper (Renderer).app/Contents/MacOS/Google Chrome Helper (Renderer)
 900000 /opt/homebrew/bin/node
 100 /usr/sbin/small
garbage`
	got := topMemory(ps)
	if len(got) != 2 || got[0].name != "Google Chrome" || got[0].bytes != 1300000*1024 || got[1].name != "node" {
		t.Errorf("topMemory = %+v", got)
	}
}

func TestBarAndSpark(t *testing.T) {
	if got := bar(0.5, 4); got != "██░░" {
		t.Errorf("bar = %q", got)
	}
	if got := bar(0.001, 4); got != "█░░░" {
		t.Errorf("a non-zero share must show: %q", got)
	}
	if got := bar(7, 3); got != "███" {
		t.Errorf("bar must clamp: %q", got)
	}
	if got := spark([]int64{0, 50, 100}); got != "▁▄█" {
		t.Errorf("spark = %q", got)
	}
	if got := spark([]int64{5, 5}); got != "▁▁" {
		t.Errorf("flat spark = %q", got)
	}
}

func TestHistoryKeepsOneSamplePerDay(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "history")
	day := time.Date(2026, 1, 1, 9, 0, 0, 0, time.UTC)
	recordFree(path, day, 10)
	recordFree(path, day.Add(2*time.Hour), 20) // same day replaces
	got := recordFree(path, day.Add(24*time.Hour), 30)
	if len(got) != 2 || got[0] != 20 || got[1] != 30 {
		t.Errorf("history = %v", got)
	}
	var lines []string
	for i := 0; i < 120; i++ {
		lines = addSample(lines, fmt.Sprintf("day%03d", i), int64(i))
	}
	if len(lines) != 90 || lines[89] != "day119 119" {
		t.Errorf("history must keep the newest 90, got %d ending %q", len(lines), lines[len(lines)-1])
	}
}

func TestProgressIsSilentWithoutTerminal(t *testing.T) {
	p := startProgress("x", 3) // stderr is not a terminal under go test
	p.step()
	p.finish()
	if p.n.Load() != 1 {
		t.Error("step must count")
	}
}

// sandbox builds a throwaway home with caches in known states and an empty
// PATH, so no real tool runs and nothing outside the sandbox can be touched.
func sandbox(t *testing.T, dry bool) (*env, map[string]string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("PATH", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", "") // keep state files inside the sandbox
	old := time.Now().Add(-60 * 24 * time.Hour)
	files := map[string]string{
		"npm":        ".npm/_cacache/content/blob",
		"npmOther":   ".npm/_logs/keep.log",
		"oldLog":     ".config/gcloud/logs/2020/old.log",
		"newLog":     ".config/gcloud/logs/2026/new.log",
		"oldBuild":   "Library/Developer/Xcode/DerivedData/Old-abc/info.plist",
		"freshBuild": "Library/Developer/Xcode/DerivedData/Fresh-def/info.plist",
		"oldEnv":     "Library/Caches/pypoetry/virtualenvs/old-abc-py3.12/pyvenv.cfg",
		"freshEnv":   "Library/Caches/pypoetry/virtualenvs/fresh-def-py3.12/pyvenv.cfg",
		"liveEnv":    "Library/Caches/pypoetry/virtualenvs/live-ghi-py3.12/lib/python3.12/site-packages/pkg.py",
		"oldCopy":    "Library/Containers/com.apple.mail/Data/Library/Mail Downloads/A1/old.pdf",
		"newCopy":    "Library/Containers/com.apple.mail/Data/Library/Mail Downloads/B2/new.pdf",
		"oldDmg":     "Downloads/Installer.DMG",
		"newPkg":     "Downloads/fresh.pkg",
		"document":   "Documents/thesis.txt",
	}
	for k, rel := range files {
		p := filepath.Join(home, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		files[k] = p
	}
	for _, k := range []string{"oldLog", "oldBuild", "oldEnv", "oldCopy", "oldDmg"} {
		os.Chtimes(files[k], old, old)
		os.Chtimes(filepath.Dir(files[k]), old, old)
	}
	// created long ago, but a package was installed today
	os.Chtimes(filepath.Join(home, "Library/Caches/pypoetry/virtualenvs/live-ghi-py3.12"), old, old)
	cfg := defaultConfig()
	cfg.LimitsGB["npm"] = 0 // no limit: always clean
	return &env{ctx: context.Background(), cfg: cfg, home: home, dry: dry}, files
}

func TestOldInstallersAreCountedNotDeleted(t *testing.T) {
	e, _ := sandbox(t, false)
	if n, size := oldInstallers(filepath.Join(e.home, "Downloads")); n != 1 || size != 1 {
		t.Errorf("oldInstallers = %d files, %d bytes; want 1 file of 1 byte", n, size)
	}
}

func TestLeftoversNeedAGoneVendorAndOldData(t *testing.T) {
	home := t.TempDir()
	old := time.Now().Add(-365 * 24 * time.Hour)
	for _, name := range []string{"com.gone.App", "com.kept.Helper", "com.fresh.App", "com.apple.thing", "Plain Name", "com.tiny.App"} {
		p := filepath.Join(home, "Library/Application Support", name)
		os.MkdirAll(p, 0o755)
		size := 6_000_000
		if name == "com.tiny.App" {
			size = 1
		}
		os.WriteFile(filepath.Join(p, "data"), make([]byte, size), 0o644)
		if name != "com.fresh.App" {
			os.Chtimes(p, old, old)
		}
	}
	installed := make([]string, 30)
	for i := range installed {
		installed[i] = fmt.Sprintf("com.kept.App%d", i)
	}
	got := leftovers(home, installed)
	if len(got) != 1 || filepath.Base(got[0]) != "com.gone.App" {
		t.Errorf("leftovers = %v, want only com.gone.App", got)
	}
	if got := leftovers(home, installed[:5]); got != nil {
		t.Errorf("with too few apps known, leftovers = %v, want none", got)
	}
}

func TestAppPlistEscapesPaths(t *testing.T) {
	got := appPlist("/a&b/MacPump", "/a&b/mac-pump")
	if !strings.Contains(got, "<string>/a&amp;b/MacPump</string><string>/a&amp;b/mac-pump</string>") {
		t.Errorf("paths not escaped or out of order:\n%s", got)
	}
}

func TestScanJSONIsValidAndDeletesNothing(t *testing.T) {
	e, files := sandbox(t, false)
	recordCleanup(filepath.Join(e.home, ".config/mac-pump/cleanups"), time.Now(), 5*gb, 7*gb)
	stdout := os.Stdout
	r, w, _ := os.Pipe()
	os.Stdout = w
	scanJSON(e, false)
	w.Close()
	os.Stdout = stdout
	var got struct {
		Total    int64
		Plan     []planRow
		Cleanups []cleanup
	}
	if err := json.NewDecoder(r).Decode(&got); err != nil {
		t.Fatalf("not valid JSON: %v", err)
	}
	if got.Total <= 0 || len(got.Plan) == 0 || len(got.Cleanups) != 1 || got.Cleanups[0].After != 7*gb {
		t.Errorf("report is missing data: %+v", got)
	}
	for k, p := range files {
		if !exists(p) {
			t.Errorf("scan --json deleted %s", k)
		}
	}
}

func TestSetConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mac-pump", "config.json")
	os.MkdirAll(filepath.Dir(path), 0o755)
	os.WriteFile(path, []byte(`{"watch": ["~/keep-me"], "disable": ["uv"]}`), 0o644)
	for _, kv := range [][2]string{
		{"low_disk_gb", "25"}, {"worktrees.enabled", "true"}, {"auto_update", "true"},
		{"disable.npm", "true"}, {"disable.npm", "true"}, {"disable.uv", "false"},
	} {
		if err := setConfig(path, kv[0], kv[1]); err != nil {
			t.Fatalf("set %s=%s: %v", kv[0], kv[1], err)
		}
	}
	cfg, err := loadConfig(path)
	if err != nil {
		t.Fatalf("the written file must load: %v", err)
	}
	if cfg.LowDiskGB != 25 || !cfg.Worktrees.Enabled || !cfg.AutoUpdate || strings.Join(cfg.Disable, ",") != "npm" {
		t.Errorf("settings not applied: %+v", cfg)
	}
	if len(cfg.Watch) != 1 || cfg.Watch[0] != "~/keep-me" {
		t.Errorf("other settings must survive, watch = %v", cfg.Watch)
	}
	before := mustRead(t, path)
	for _, kv := range [][2]string{
		{"low_disk_gb", "0"}, {"low_disk_gb", "lots"}, {"worktrees.enabled", "maybe"},
		{"disable.no-such-cleaner", "true"}, {"worktrees.roots", "true"}, {"", "true"}, {"auto_update", "yes please"},
	} {
		if err := setConfig(path, kv[0], kv[1]); err == nil {
			t.Errorf("set %q=%q should be refused", kv[0], kv[1])
		}
	}
	if string(mustRead(t, path)) != string(before) {
		t.Error("a refused change must not touch the file")
	}
}

func TestSetConfigRefusesABrokenFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	os.WriteFile(path, []byte(`{"low_disk_gbb": 1}`), 0o644)
	if err := setConfig(path, "low_disk_gb", "30"); err == nil {
		t.Error("a config with an unknown key must not be overwritten")
	}
}

func TestQuickReportHasSettingsAndMeasuresNothing(t *testing.T) {
	e, _ := sandbox(t, false)
	e.cfg.Disable = []string{"npm"}
	stdout := os.Stdout
	r, w, _ := os.Pipe()
	os.Stdout = w
	scanJSON(e, true)
	w.Close()
	os.Stdout = stdout
	var got struct {
		Partial  bool
		Plan     []planRow
		Settings settings
	}
	if err := json.NewDecoder(r).Decode(&got); err != nil {
		t.Fatalf("not valid JSON: %v", err)
	}
	if !got.Partial || got.Plan != nil {
		t.Errorf("a quick report must be partial with no plan: %+v", got)
	}
	if got.Settings.LowDiskGB != 40 || len(got.Settings.Cleaners) != len(cleaners()) {
		t.Errorf("settings missing: %+v", got.Settings)
	}
	for _, c := range got.Settings.Cleaners {
		if c.Enabled == (c.Name == "npm") {
			t.Errorf("cleaner %s enabled = %v", c.Name, c.Enabled)
		}
	}
}

func TestAppPlistIsValidXML(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.plist")
	os.WriteFile(path, []byte(appPlist("/a <b>/MacPump", "/x&y/mac-pump")), 0o644)
	if out, err := exec.Command("plutil", "-lint", path).CombinedOutput(); err != nil {
		t.Errorf("plutil rejects the plist: %s", out)
	}
}

func TestMobileCleaners(t *testing.T) {
	e, _ := sandbox(t, false)
	e.low = true
	files := map[string]string{}
	for k, rel := range map[string]string{
		"swiftpm": "Library/Caches/org.swift.swiftpm/repositories/x",
		"studio":  "Library/Caches/Google/AndroidStudio2026.1/index/x",
		"chrome":  "Library/Caches/Google/Chrome/x",
		"pub":     ".pub-cache/hosted/pub.dev/pkg/x",
		"pubBin":  ".pub-cache/bin/tool",
		"archive": "Library/Developer/Xcode/Archives/2026/App.xcarchive/x",
		"avd":     ".android/avd/Pixel.avd/x",
	} {
		files[k] = filepath.Join(e.home, rel)
		os.MkdirAll(filepath.Dir(files[k]), 0o755)
		os.WriteFile(files[k], []byte("x"), 0o644)
	}
	for _, name := range []string{"swiftpm", "android-studio"} {
		e.cfg.LimitsGB[name] = 0 // no limit: always clean
	}
	cmdClean(e)
	for _, k := range []string{"swiftpm", "studio", "pub"} {
		if exists(files[k]) {
			t.Errorf("%s should have been cleaned", k)
		}
	}
	for _, k := range []string{"chrome", "pubBin", "archive", "avd"} {
		if !exists(files[k]) {
			t.Errorf("%s must survive a clean", k)
		}
	}
}

func TestPubCacheIsKeptForGlobalTools(t *testing.T) {
	e, _ := sandbox(t, false)
	e.low = true
	pkg := filepath.Join(e.home, ".pub-cache/hosted/pub.dev/pkg/x")
	tool := filepath.Join(e.home, ".pub-cache/global_packages/melos/pubspec.lock")
	for _, p := range []string{pkg, tool} {
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte("x"), 0o644)
	}
	cmdClean(e)
	if !exists(pkg) {
		t.Error("packages that a globally activated tool runs from must stay")
	}
}

func TestNewer(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"0.8.0", "0.7.9", true}, {"v1.0.0", "0.99.99", true}, {"0.10.0", "0.9.0", true},
		{"0.7.0", "0.7.0", false}, {"0.6.9", "0.7.0", false},
		{"", "0.7.0", false}, {"1.0", "0.7.0", false}, {"9.9.9; rm -rf /", "0.7.0", false},
	} {
		if got := newer(c.a, c.b); got != c.want {
			t.Errorf("newer(%q, %q) = %v, want %v", c.a, c.b, got, c.want)
		}
	}
}

func TestUpdateCheck(t *testing.T) {
	answer := `{"tag_name": "v99.1.0"}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, answer)
	}))
	defer server.Close()
	state := filepath.Join(t.TempDir(), "state")

	if got := updateAvailable(state); got != "" {
		t.Errorf("before any check, updateAvailable = %q", got)
	}
	if latest, err := checkLatest(state, server.URL); err != nil || latest != "99.1.0" {
		t.Fatalf("checkLatest = %q, %v", latest, err)
	}
	if got := updateAvailable(state); got != "99.1.0" {
		t.Errorf("updateAvailable = %q, want 99.1.0", got)
	}

	// An answer that is not a plain version is refused and changes nothing.
	for _, bad := range []string{`{"tag_name": "v1.0.0\u001b[31m"}`, `{"tag_name": "latest"}`, `not json`, `{}`} {
		answer = bad
		if _, err := checkLatest(state, server.URL); err == nil {
			t.Errorf("answer %q should be refused", bad)
		}
	}
	if got := updateAvailable(state); got != "99.1.0" {
		t.Errorf("a refused answer changed the state: %q", got)
	}

	// The same version as this build is not an update.
	answer = `{"tag_name": "v` + version + `"}`
	if _, err := checkLatest(state, server.URL); err != nil {
		t.Fatal(err)
	}
	if got := updateAvailable(state); got != "" {
		t.Errorf("the running version must not be offered: %q", got)
	}
}

func TestUpdateCheckSurvivesNoNetwork(t *testing.T) {
	if _, err := checkLatest(t.TempDir(), "http://127.0.0.1:1/none"); err == nil {
		t.Error("an unreachable server must be an error, not a version")
	}
}

func TestCleanupHistory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state", "cleanups")
	at := time.Date(2026, 12, 13, 10, 0, 0, 0, time.Local)
	recordCleanup(path, at, 50*gb, 52*gb)
	recordCleanup(path, at.Add(time.Hour), 52*gb, 51*gb) // free space fell meanwhile
	os.WriteFile(path, append(mustRead(t, path), []byte("garbage line\n")...), 0o644)
	got := pastCleanups(path, 8)
	want := []string{
		"2026-12-13 11:00  freed       0 B  51.0 GB free after",
		"2026-12-13 10:00  freed    2.0 GB  52.0 GB free after",
	}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("pastCleanups =\n%q\nwant\n%q", got, want)
	}
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func exists(p string) bool { _, err := os.Lstat(p); return err == nil }

func TestCleanDryRunDeletesNothing(t *testing.T) {
	e, files := sandbox(t, true)
	cmdClean(e)
	for k, p := range files {
		if !exists(p) {
			t.Errorf("dry run deleted %s (%s)", k, p)
		}
	}
}

func TestCleanDeletesOnlyWhatIsStale(t *testing.T) {
	e, files := sandbox(t, false)
	cmdClean(e)
	for _, k := range []string{"npm", "oldLog", "oldBuild", "oldEnv", "oldCopy"} {
		if exists(files[k]) {
			t.Errorf("%s should have been cleaned: %s", k, files[k])
		}
	}
	for _, k := range []string{"npmOther", "newLog", "freshBuild", "freshEnv", "liveEnv", "newCopy", "oldDmg", "newPkg", "document"} {
		if !exists(files[k]) {
			t.Errorf("%s must survive a clean: %s", k, files[k])
		}
	}
}

func TestCleanHonorsDisable(t *testing.T) {
	e, files := sandbox(t, false)
	e.cfg.Disable = []string{"npm", "gcloud-logs"}
	cmdClean(e)
	if !exists(files["npm"]) || !exists(files["oldLog"]) {
		t.Error("a disabled cleaner must not delete anything")
	}
	if exists(files["oldBuild"]) {
		t.Error("cleaners that are not disabled must still run")
	}
}

func TestScanChangesNothingButHistory(t *testing.T) {
	e, files := sandbox(t, false)
	cmdScan(e, true)
	for k, p := range files {
		if !exists(p) {
			t.Errorf("scan deleted %s (%s)", k, p)
		}
	}
	if !exists(filepath.Join(e.home, ".config/mac-pump/history")) {
		t.Error("scan should record a free-space sample")
	}
}

func TestSystemRunNeedsRootUnlessDry(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("running as root")
	}
	if err := systemRun(false); err == nil {
		t.Error("a real system run must refuse to start without root")
	}
	if err := systemRun(true); err != nil {
		t.Errorf("a dry system run needs no privileges: %v", err)
	}
}

func TestReportRoundTrip(t *testing.T) {
	in := systemReport{Version: "1", Root: true, Areas: []systemArea{{Path: "/a", Bytes: 5 * gb, Note: "n"}}}
	data, err := json.Marshal(coarse(in))
	if err != nil {
		t.Fatal(err)
	}
	var out systemReport
	if err := json.Unmarshal(data, &out); err != nil || len(out.Areas) != 1 || out.Areas[0].Bytes != 5*gb || !out.Root {
		t.Errorf("report did not survive a round trip: %+v %v", out, err)
	}
}

func TestSnapshotCount(t *testing.T) {
	if snapshotCount(1) != "1 local Time Machine snapshot" || snapshotCount(3) != "3 local Time Machine snapshots" {
		t.Error("wrong plural")
	}
}

// launchd starts the root helper with an empty environment: no HOME, no PATH.
func TestSystemCommandRunsWithoutEnvironment(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "mac-pump")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v %s", err, out)
	}
	cmd := exec.Command(bin, "system", "run", "--dry-run")
	cmd.Env = []string{}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Errorf("helper failed with an empty environment: %v %s", err, out)
	}
}

func TestProgressLine(t *testing.T) {
	got := progressLine('*', "measuring", 5, 10, 12*time.Second, "/Users/someone/Library/Caches/a-very-long-folder-name", 80, false)
	if !strings.HasPrefix(got, "* measuring  ████████████░░░░░░░░░░░░   50%  5/10  12s  …") {
		t.Errorf("progressLine = %q", got)
	}
	if n := utf8.RuneCountInString(got); n > 80 {
		t.Errorf("line is %d columns, wider than the terminal", n)
	}
	if !strings.HasSuffix(got, "very-long-folder-name") {
		t.Errorf("a long path keeps its end: %q", got)
	}
	if narrow := progressLine('*', "measuring", 5, 10, 0, "/x/y", 50, false); strings.Contains(narrow, "/x/y") {
		t.Errorf("no room: the path must be dropped, got %q", narrow)
	}
	var nilProgress *progress
	nilProgress.begin("x") // must not panic
	nilProgress.step()
}

func TestNilProgressFinish(t *testing.T) {
	var p *progress
	p.finish() // a scheduled clean has no progress; this must not panic
}

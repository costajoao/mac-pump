package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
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
	limited := cleaner{name: "x", action: "wipe", limitGB: func(c Config) int { return c.GoBuildMaxGB }}
	if run, _ := limited.plan(e, 9*gb); run {
		t.Error("under the limit must not run")
	}
	if run, _ := limited.plan(e, 10*gb); !run {
		t.Error("at the limit must run")
	}
	low := cleaner{name: "y", lowOnly: true}
	if run, _ := low.plan(e, 0); run {
		t.Error("low-disk cleaner must not run with a healthy disk")
	}
	e.low = true
	if run, _ := low.plan(e, 0); !run {
		t.Error("low-disk cleaner must run when the disk is low")
	}
	e.cfg.Disable = []string{"y"}
	if run, _ := low.plan(e, 0); run {
		t.Error("disabled cleaner must not run")
	}
	if run, reason := (cleaner{name: "z", need: "no-such-binary-xyz"}).plan(e, 0); run || reason == "" {
		t.Error("missing binary must not run and must say why")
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
	if err != nil || cfg.LowDiskGB != 80 || !cfg.Worktrees.Enabled || cfg.GoBuildMaxGB != 10 {
		t.Fatalf("overlay failed: %+v, %v", cfg, err)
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

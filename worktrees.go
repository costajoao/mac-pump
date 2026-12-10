package main

import (
	"encoding/json"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

type mergedPR struct {
	HeadRefName string `json:"headRefName"`
	HeadRefOid  string `json:"headRefOid"`
	Number      int    `json:"number"`
}

// prContaining returns the merged PR that holds every local commit of the
// branch, or 0. A PR on the same branch name is not enough: commits made after
// the merge would be lost, so head must be the PR head or one of its ancestors.
func prContaining(branch, head string, prs []mergedPR, isAncestor func(commit, of string) bool) int {
	for _, pr := range prs {
		if pr.HeadRefName == branch && (pr.HeadRefOid == head || isAncestor(head, pr.HeadRefOid)) {
			return pr.Number
		}
	}
	return 0
}

// worktreeState reads `git status --porcelain --ignored`. dirty means modified
// or untracked files. precious lists git-ignored paths that are not known
// build output: a .env, a local database, an export.
func worktreeState(status string, disposable []string) (dirty bool, precious []string) {
	for _, line := range strings.Split(status, "\n") {
		if len(line) < 4 {
			continue
		}
		if !strings.HasPrefix(line, "!! ") {
			dirty = true
			continue
		}
		path := strings.Trim(line[3:], `"`)
		if !isDisposable(path, disposable) {
			precious = append(precious, path)
		}
	}
	return dirty, precious
}

// isDisposable reports whether any component of path matches a disposable
// pattern, so apps/web/node_modules/ counts as node_modules.
func isDisposable(path string, disposable []string) bool {
	for _, part := range strings.Split(strings.Trim(path, "/"), "/") {
		for _, pattern := range disposable {
			if ok, _ := filepath.Match(pattern, part); ok {
				return true
			}
		}
	}
	return false
}

func git(dir string, args ...string) (string, error) {
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).Output()
	return strings.TrimSpace(string(out)), err
}

// findWorktrees returns linked worktrees under root: directories whose .git is
// a file rather than a directory.
func findWorktrees(root string) []string {
	var found []string
	depth := strings.Count(filepath.Clean(root), "/")
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return nil
		}
		if d.Name() == "node_modules" || strings.Count(p, "/")-depth > 4 {
			return filepath.SkipDir
		}
		if fi, err := os.Lstat(filepath.Join(p, ".git")); err == nil {
			if fi.Mode().IsRegular() {
				found = append(found, p)
			}
			return filepath.SkipDir
		}
		return nil
	})
	return found
}

// cleanWorktrees removes a worktree only when all of this holds: clean tree,
// idle for the configured days, no process working inside it, and every local
// commit inside a merged pull request.
func cleanWorktrees(e *env) {
	wt := e.cfg.Worktrees
	if !have("git") || !have("gh") {
		logf("  git and gh are required, skipped")
		return
	}
	inUse := output("lsof", "-d", "cwd", "-Fn")
	type repo struct {
		ok  bool
		prs []mergedPR
	}
	repos := map[string]*repo{}

	for _, root := range wt.Roots {
		for _, dir := range findWorktrees(expand(e.home, root)) {
			if e.ctx.Err() != nil {
				return
			}
			common, err := git(dir, "rev-parse", "--path-format=absolute", "--git-common-dir")
			if err != nil {
				continue
			}
			main := filepath.Dir(common)
			r := repos[main]
			if r == nil {
				r = &repo{}
				repos[main] = r
				if _, err := git(main, "fetch", "origin", "--prune", "--quiet"); err == nil {
					cmd := exec.Command("gh", "pr", "list", "--state", "merged", "--limit", "1000",
						"--json", "headRefName,headRefOid,number")
					cmd.Dir = main
					if out, err := cmd.Output(); err == nil && json.Unmarshal(out, &r.prs) == nil {
						r.ok = true
					}
				}
			}
			if !r.ok {
				continue // without the PR list nothing can be proven merged
			}
			branch, err := git(dir, "symbolic-ref", "--short", "HEAD")
			if err != nil {
				continue // detached HEAD
			}
			status, err := git(dir, "status", "--porcelain", "--ignored")
			if err != nil {
				continue
			}
			dirty, precious := worktreeState(status, wt.Disposable)
			if dirty {
				continue
			}
			if strings.Contains(inUse, "n"+dir+"\n") || strings.Contains(inUse, "n"+dir+"/") {
				continue
			}
			gitDir, _ := git(dir, "rev-parse", "--absolute-git-dir")
			if fi, err := os.Stat(filepath.Join(gitDir, "logs", "HEAD")); err != nil ||
				time.Since(fi.ModTime()) < time.Duration(wt.IdleDays)*24*time.Hour {
				continue
			}
			head, _ := git(dir, "rev-parse", "HEAD")
			number := prContaining(branch, head, r.prs, func(commit, of string) bool {
				_, err := git(main, "merge-base", "--is-ancestor", commit, of)
				return err == nil
			})
			if number == 0 {
				continue
			}
			if len(precious) > 0 {
				// Removing a worktree deletes git-ignored files too, and those
				// can be the only copy of local data. Never decide that alone.
				logf("  kept %s (PR #%d merged): ignored files that are not build output, such as %s",
					tilde(e.home, dir), number, precious[0])
				continue
			}
			if e.dry {
				logf("  would remove worktree: %s (%s, PR #%d)", tilde(e.home, dir), branch, number)
				continue
			}
			logf("  remove worktree: %s (%s, PR #%d)", tilde(e.home, dir), branch, number)
			if _, err := git(main, "worktree", "remove", dir); err != nil {
				logf("  failed, left in place")
				continue
			}
			_, _ = git(main, "branch", "-D", branch)
			if wt.DeleteRemoteBranch {
				if remote, err := git(main, "rev-parse", "--verify", "--quiet", "refs/remotes/origin/"+branch); err == nil && remote == head {
					_, _ = git(main, "push", "origin", "--delete", branch)
				}
			}
			_ = os.Remove(filepath.Dir(dir)) // drops the parent only if it is now empty
		}
	}
}

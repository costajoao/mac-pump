package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const installerData = "/System/Volumes/Data/macOS Install Data"

// findings are things worth a human decision. mac-pump reports them and never
// acts on them by itself.
func findings(home string) []string {
	var out []string

	if size := dirSize(installerData); size > gb {
		out = append(out, fmt.Sprintf("%s of macOS installer data left by an update (%s). `sudo mac-pump system run` removes it once it is 14 days old.",
			human(size), tilde(home, installerData)))
	}
	if swap := swapUsed(); swap > 8*gb {
		out = append(out, fmt.Sprintf("%s of swap in use. A restart returns it; it grows back when memory is short.", human(swap)))
	}
	if n := localSnapshots(); n > 0 {
		out = append(out, fmt.Sprintf("%s. Space freed today can stay held for up to 24 hours.", snapshotCount(n)))
	}

	backups, _ := os.ReadDir(filepath.Join(home, "Library/Application Support/MobileSync/Backup"))
	for _, b := range backups {
		p := filepath.Join(home, "Library/Application Support/MobileSync/Backup", b.Name())
		if size := dirSize(p); size > gb {
			age := "unknown age"
			if info, err := b.Info(); err == nil {
				age = fmt.Sprintf("%d days old", int(time.Since(info.ModTime()).Hours()/24))
			}
			out = append(out, fmt.Sprintf("iOS device backup of %s, %s: %s", human(size), age, tilde(home, p)))
		}
	}
	if size := dirSize(filepath.Join(home, ".Trash")); size > gb {
		out = append(out, fmt.Sprintf("%s in the Trash. Empty it, or let Finder remove items after 30 days (Finder settings, Advanced).", human(size)))
	}
	if n, size := oldInstallers(filepath.Join(home, "Downloads")); n > 0 {
		out = append(out, fmt.Sprintf("%d installers (.dmg, .pkg) older than 30 days in ~/Downloads, %s", n, human(size)))
	}
	if size := dirSize("/Users/Deleted Users"); size > 0 {
		out = append(out, fmt.Sprintf("%s kept from deleted user accounts in /Users/Deleted Users", human(size)))
	}

	for _, dir := range []string{filepath.Join(home, "Library/LaunchAgents"), "/Library/LaunchAgents", "/Library/LaunchDaemons"} {
		plists, _ := filepath.Glob(filepath.Join(dir, "*.plist"))
		for _, p := range plists {
			if prog := launchProgram(p); prog != "" && missing(prog) {
				out = append(out, fmt.Sprintf("login item points at a missing program: %s -> %s", tilde(home, p), prog))
			}
		}
	}

	prefs, _ := filepath.Glob(filepath.Join(home, "Library/Preferences/*.plist"))
	for _, bad := range corruptPlists(prefs) {
		out = append(out, "preference file does not parse: "+tilde(home, bad))
	}
	return out
}

// oldInstallers counts disk images and packages sitting in dir for 30 days.
// Reported, never deleted: a .dmg can also be an archive someone made.
func oldInstallers(dir string) (n int, size int64) {
	entries, _ := os.ReadDir(dir)
	for _, d := range entries {
		ext := strings.ToLower(filepath.Ext(d.Name()))
		if info, err := d.Info(); err == nil && info.Mode().IsRegular() && (ext == ".dmg" || ext == ".pkg") &&
			time.Since(info.ModTime()) > 30*24*time.Hour {
			n++
			size += info.Size()
		}
	}
	return n, size
}

// launchProgram returns the absolute program a launchd job starts, if it names one.
func launchProgram(plist string) string {
	for _, key := range []string{"Program", "ProgramArguments.0"} {
		if v := output("plutil", "-extract", key, "raw", "-o", "-", plist); strings.HasPrefix(v, "/") {
			return v
		}
	}
	return ""
}

func missing(path string) bool { _, err := os.Stat(path); return os.IsNotExist(err) }

// corruptPlists runs one plutil over all files; -s prints only the bad ones as
// "path: reason".
func corruptPlists(paths []string) []string {
	if len(paths) == 0 {
		return nil
	}
	var bad []string
	for _, line := range strings.Split(output("plutil", append([]string{"-lint", "-s"}, paths...)...), "\n") {
		if path, _, ok := strings.Cut(line, ": "); ok && strings.HasSuffix(path, ".plist") {
			bad = append(bad, path)
		}
	}
	return bad
}

func snapshotCount(n int) string {
	if n == 1 {
		return "1 local Time Machine snapshot"
	}
	return fmt.Sprintf("%d local Time Machine snapshots", n)
}

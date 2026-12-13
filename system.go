package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"syscall"
	"time"
)

// The system helper is the only part of mac-pump that runs as root. It is a
// LaunchDaemon that runs a fixed list of tasks once a day: no socket, no
// arguments, no config file, so nothing a regular user controls reaches it.
// The binary is copied to a root-owned path because Homebrew's prefix is
// writable by the user, and a root job must never execute a file the user can
// replace.
const (
	// The file name is what macOS lists under Login Items.
	helperPath    = "/Library/PrivilegedHelperTools/MacPump Agent"
	oldHelperPath = "/Library/PrivilegedHelperTools/mac-pump" // the name before 0.8
	daemonLabel   = "com.github.costajoao.mac-pump.system"
	daemonPlist   = "/Library/LaunchDaemons/" + daemonLabel + ".plist"
	daemonLog     = "/var/log/mac-pump-system.log"
)

const systemLogs = "/private/var/log"

var rotatedLog = regexp.MustCompile(`\.(gz|bz2|[0-9]+)$`)

// systemRun performs the root-only cleanup. A dry run needs no privileges.
func systemRun(dry bool) error {
	if !dry && os.Geteuid() != 0 {
		return fmt.Errorf("needs root: sudo mac-pump system run (or preview with --dry-run)")
	}
	report := func(path string, err error) {
		switch {
		case dry:
			logf("  would delete: %s", printable(path))
		case err != nil:
			// SIP-protected leftovers fail here even for root; that is expected.
			logf("  kept (protected): %s", printable(path))
		default:
			logf("  delete: %s", printable(path))
		}
	}

	logf("macOS installer data older than 14 days")
	if entries, err := os.ReadDir(installerData); err == nil && rootOnly(installerData, installerData) &&
		allOlderThan(entries, 14*24*time.Hour) {
		for _, d := range entries {
			path := filepath.Join(installerData, d.Name())
			var err error
			if !dry {
				err = removeInside(installerData, d.Name(), true)
			}
			report(path, err)
		}
	}

	logf("rotated system logs older than 30 days")
	for _, f := range olderThan(systemLogs, 30*24*time.Hour) {
		// Some log folders belong to service accounts. Whoever can write a
		// folder can swap it for a symlink between the walk and the delete,
		// so only folders that root alone can change are cleaned.
		if !rotatedLog.MatchString(f) || !rootOnly(systemLogs, filepath.Dir(f)) {
			continue
		}
		var err error
		if !dry {
			rel, _ := filepath.Rel(systemLogs, f)
			err = removeInside(systemLogs, rel, false)
		}
		report(f, err)
	}

	logf("core dumps older than 7 days")
	if rootOnly("/cores", "/cores") {
		for _, f := range olderThan("/cores", 7*24*time.Hour) {
			var err error
			if !dry {
				rel, _ := filepath.Rel("/cores", f)
				err = removeInside("/cores", rel, false)
			}
			report(f, err)
		}
	}

	if !dry {
		logf("measuring system areas")
		if err := writeReport(systemScan()); err != nil {
			logf("  report not written: %v", err)
		}
	}
	return nil
}

// The report is how the root helper shows an unprivileged `mac-pump scan` what
// only root can measure. It is a file the helper writes and the user reads:
// information flows one way, and nothing the user controls flows back.
const (
	reportDir  = "/Library/Application Support/mac-pump"
	reportPath = reportDir + "/system-report.json"
)

type systemReport struct {
	Generated time.Time    `json:"generated"`
	Version   string       `json:"version"`
	Root      bool         `json:"root"` // false means sizes are partial
	Areas     []systemArea `json:"areas"`
}

type systemArea struct {
	Path  string `json:"path"`
	Bytes int64  `json:"bytes"`
	Note  string `json:"note"`
}

// systemAreas are the places outside any home folder where disk space hides.
// Most are unreadable without root. The note says what the space is and what,
// if anything, can be done about it; mac-pump only reports these.
var systemAreas = []systemArea{
	{Path: installerData, Note: "installer left by a macOS update; the helper removes it after 14 days"},
	{Path: "/private/var/vm", Note: "swap and sleep image; a restart shrinks swap"},
	{Path: "/private/var/folders", Note: "temp and cache folders of every user; cleared on restart when stale"},
	{Path: "/private/var/db/diagnostics", Note: "unified log; macOS rotates it"},
	{Path: "/private/var/db/uuidtext", Note: "unified log symbols; macOS rotates it"},
	{Path: "/private/var/log", Note: "system logs; the helper removes rotated ones after 30 days"},
	{Path: "/private/var/root", Note: "home folder of the root user"},
	{Path: "/private/var/tmp", Note: "temporary files that survive a restart"},
	{Path: "/private/tmp", Note: "temporary files; cleared on restart"},
	{Path: "/cores", Note: "core dumps; the helper removes them after 7 days"},
	{Path: "/Library/Logs", Note: "system-wide app logs and crash reports"},
	{Path: "/Library/Updates", Note: "downloaded software updates"},
	{Path: "/Library/Developer", Note: "command line tools and simulator runtimes; remove runtimes in Xcode settings"},
	{Path: "/System/Volumes/Data/.Spotlight-V100", Note: "Spotlight index; rebuild with `sudo mdutil -E /` if it is far larger than usual"},
	{Path: "/System/Volumes/Data/.DocumentRevisions-V100", Note: "saved versions of documents"},
	{Path: "/System/Volumes/Data/System/Library/AssetsV2", Note: "assets macOS downloads on demand: on-device models, voices, fonts"},
	{Path: "/Users/Shared", Note: "files shared between users"},
	{Path: "/Users/Deleted Users", Note: "homes kept from deleted accounts; delete in Finder once checked"},
}

// Folders whose children are reported one by one, because a single total says nothing.
var systemContainers = map[string]string{
	"/Library/Application Support": "system-wide app data",
	"/Library/Caches":              "system-wide app cache; the app rebuilds it",
}

func systemScan() systemReport {
	areas := append([]systemArea{}, systemAreas...)
	for dir, note := range systemContainers {
		entries, _ := os.ReadDir(dir)
		for _, d := range entries {
			if d.IsDir() {
				areas = append(areas, systemArea{Path: filepath.Join(dir, d.Name()), Note: note})
			}
		}
	}
	paths := make([]string, len(areas))
	for i, a := range areas {
		paths[i] = a.Path
	}
	sizes := dirSizes(paths)
	kept := areas[:0]
	for _, a := range areas {
		if a.Bytes = sizes[a.Path]; a.Bytes > 0 {
			kept = append(kept, a)
		}
	}
	sort.Slice(kept, func(i, j int) bool { return kept[i].Bytes > kept[j].Bytes })
	return systemReport{Generated: time.Now().UTC(), Version: version, Root: os.Geteuid() == 0, Areas: kept}
}

// writeReport stores the report where every user can read it. It refuses to
// write unless the parent is root-only, so the helper never follows a path an
// unprivileged user prepared.
func writeReport(r systemReport) error {
	if !rootOnly("/Library", filepath.Dir(reportDir)) {
		return fmt.Errorf("%s is writable by non-root users", filepath.Dir(reportDir))
	}
	if err := os.Mkdir(reportDir, 0o755); err != nil && !os.IsExist(err) {
		return err
	}
	if !rootOnly("/Library", reportDir) {
		return fmt.Errorf("%s is not a root-only folder", reportDir)
	}
	data, err := json.MarshalIndent(coarse(r), "", "  ")
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(reportDir)
	if err != nil {
		return err
	}
	defer root.Close()
	if err := root.WriteFile("system-report.json.new", append(data, '\n'), 0o644); err != nil {
		return err
	}
	return root.Rename("system-report.json.new", "system-report.json")
}

// coarse is what goes in the world-readable file: only areas large enough to
// be shown, with sizes rounded to 100 MB. Exact byte counts of folders only
// root can read would let any local user watch them change.
func coarse(r systemReport) systemReport {
	const step = gb / 10
	out := r
	out.Areas = nil
	for _, a := range r.Areas {
		if a.Bytes >= gb/2 {
			a.Bytes = (a.Bytes + step/2) / step * step
			out.Areas = append(out.Areas, a)
		}
	}
	return out
}

func readReport() (systemReport, bool) {
	var r systemReport
	data, err := os.ReadFile(reportPath)
	if err != nil || json.Unmarshal(data, &r) != nil {
		return r, false
	}
	return r, true
}

// printAreas lists the areas worth a line: the largest, down to 500 MB.
func printAreas(r systemReport) {
	for i, a := range r.Areas {
		if i == 15 || a.Bytes < gb/2 {
			break
		}
		row(a.Bytes, r.Areas[0].Bytes, printable(a.Path))
		fmt.Printf("                           %s\n", dim(printable(a.Note)))
	}
}

// removeInside deletes name relative to an open handle on base. The kernel
// resolves the path from that handle and os.Root refuses any component that
// leads outside base, so swapping a folder for a symlink cannot redirect the
// delete, whatever the permissions or ACLs on the way are.
func removeInside(base, name string, recursive bool) error {
	root, err := os.OpenRoot(base)
	if err != nil {
		return err
	}
	defer root.Close()
	if recursive {
		return root.RemoveAll(name)
	}
	return root.Remove(name)
}

// rootOnly reports whether dir, and every folder from it up to base, is a real
// directory owned by root that nobody else can write. Inside such a chain no
// unprivileged process can replace a path component. Mode bits do not show
// ACLs, so this is a first filter and removeInside is what makes deletes safe.
func rootOnly(base, dir string) bool {
	for {
		fi, err := os.Lstat(dir)
		if err != nil || !fi.IsDir() || fi.Mode().Perm()&0o022 != 0 {
			return false
		}
		if st, ok := fi.Sys().(*syscall.Stat_t); !ok || st.Uid != 0 {
			return false
		}
		if dir == base {
			return true
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return false // walked past base: dir was not under it
		}
		dir = parent
	}
}

// allOlderThan guards against deleting an update that is being staged right now.
func allOlderThan(entries []os.DirEntry, age time.Duration) bool {
	for _, d := range entries {
		if info, err := d.Info(); err != nil || time.Since(info.ModTime()) < age {
			return false
		}
	}
	return len(entries) > 0
}

func systemInstall() error {
	if os.Geteuid() != 0 {
		return fmt.Errorf("needs root: sudo mac-pump system install")
	}
	self, err := os.Executable()
	if err == nil {
		self, err = filepath.EvalSymlinks(self)
	}
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(helperPath), 0o755); err != nil {
		return err
	}
	if err := copyFile(self, helperPath); err != nil {
		return err
	}
	_ = os.Remove(oldHelperPath)
	plist := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>%s</string>
  <key>AssociatedBundleIdentifiers</key><array><string>%s</string></array>
  <key>ProgramArguments</key>
  <array><string>%s</string><string>system</string><string>run</string></array>
  <key>StartCalendarInterval</key>
  <dict><key>Hour</key><integer>13</integer><key>Minute</key><integer>0</integer></dict>
  <key>StandardOutPath</key><string>%s</string>
  <key>StandardErrorPath</key><string>%s</string>
  <key>ProcessType</key><string>Background</string>
</dict>
</plist>
`, daemonLabel, appLabel, helperPath, daemonLog, daemonLog)
	if err := os.WriteFile(daemonPlist, []byte(plist), 0o644); err != nil {
		return err
	}
	_ = exec.Command("launchctl", "bootout", "system/"+daemonLabel).Run() // replace a previous install
	if out, err := exec.Command("launchctl", "bootstrap", "system", daemonPlist).CombinedOutput(); err != nil {
		return fmt.Errorf("launchctl bootstrap: %v %s", err, out)
	}
	fmt.Printf("Installed. The system helper runs daily at 13:00 and logs to %s\n", daemonLog)
	return nil
}

func systemUninstall() error {
	if os.Geteuid() != 0 {
		return fmt.Errorf("needs root: sudo mac-pump system uninstall")
	}
	_ = exec.Command("launchctl", "bootout", "system/"+daemonLabel).Run()
	for _, p := range []string{daemonPlist, helperPath, oldHelperPath} {
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	fmt.Println("Removed the system helper.")
	return nil
}

func systemStatus() {
	if missing(helperPath) && !missing(oldHelperPath) && !missing(daemonPlist) {
		fmt.Println("System helper: installed by an older version. Run sudo mac-pump system install to update it.")
		return
	}
	if missing(helperPath) || missing(daemonPlist) {
		fmt.Println("System helper: not installed (sudo mac-pump system install)")
		return
	}
	fmt.Printf("System helper: installed, version %s\n", output(helperPath, "version"))
	if v := output(helperPath, "version"); v != version {
		fmt.Printf("This mac-pump is %s. Run sudo mac-pump system install to update the helper.\n", version)
	}
}

// copyFile writes dst as a root-owned 0755 file, replacing it atomically.
func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := dst + ".new"
	out, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	if err := os.Chown(tmp, 0, 0); err != nil {
		return err
	}
	return os.Rename(tmp, dst)
}

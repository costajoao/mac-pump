package main

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"time"
)

// The system helper is the only part of mac-pump that runs as root. It is a
// LaunchDaemon that runs a fixed list of tasks once a day: no socket, no
// arguments, no config file, so nothing a regular user controls reaches it.
// The binary is copied to a root-owned path because Homebrew's prefix is
// writable by the user, and a root job must never execute a file the user can
// replace.
const (
	helperPath  = "/Library/PrivilegedHelperTools/mac-pump"
	daemonLabel = "com.github.costajoao.mac-pump.system"
	daemonPlist = "/Library/LaunchDaemons/" + daemonLabel + ".plist"
	daemonLog   = "/var/log/mac-pump-system.log"
)

var rotatedLog = regexp.MustCompile(`\.(gz|bz2|[0-9]+)$`)

// systemRun performs the root-only cleanup. A dry run needs no privileges.
func systemRun(dry bool) error {
	if !dry && os.Geteuid() != 0 {
		return fmt.Errorf("needs root: sudo mac-pump system run (or preview with --dry-run)")
	}
	remove := func(path string) {
		if dry {
			logf("  would delete: %s", path)
			return
		}
		// SIP-protected leftovers fail here even for root; that is expected.
		if err := os.RemoveAll(path); err != nil {
			logf("  kept (protected): %s", path)
			return
		}
		logf("  delete: %s", path)
	}

	logf("macOS installer data older than 14 days")
	if entries, err := os.ReadDir(installerData); err == nil && allOlderThan(entries, 14*24*time.Hour) {
		for _, d := range entries {
			remove(filepath.Join(installerData, d.Name()))
		}
	}

	logf("rotated system logs older than 30 days")
	for _, f := range olderThan("/private/var/log", 30*24*time.Hour) {
		if rotatedLog.MatchString(f) {
			remove(f)
		}
	}

	logf("diagnostic reports older than 30 days")
	for _, f := range olderThan("/Library/Logs/DiagnosticReports", 30*24*time.Hour) {
		remove(f)
	}
	return nil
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
	plist := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>%s</string>
  <key>ProgramArguments</key>
  <array><string>%s</string><string>system</string><string>run</string></array>
  <key>StartCalendarInterval</key>
  <dict><key>Hour</key><integer>13</integer><key>Minute</key><integer>0</integer></dict>
  <key>StandardOutPath</key><string>%s</string>
  <key>StandardErrorPath</key><string>%s</string>
  <key>ProcessType</key><string>Background</string>
</dict>
</plist>
`, daemonLabel, helperPath, daemonLog, daemonLog)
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
	for _, p := range []string{daemonPlist, helperPath} {
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	fmt.Println("Removed the system helper.")
	return nil
}

func systemStatus() {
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

package main

import (
	"fmt"
	"html"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
)

const (
	barLabel = "com.github.costajoao.mac-pump.bar"
	barApp   = "MacPump.app/Contents/MacOS/MacPump"
)

func barPlistPath(home string) string {
	return filepath.Join(home, "Library/LaunchAgents", barLabel+".plist")
}

// barPlist starts the menu bar item at login. A crash restarts it; Quit does not.
func barPlist(bar, cli string) string {
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>%s</string>
  <key>ProgramArguments</key>
  <array><string>%s</string><string>%s</string></array>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><dict><key>SuccessfulExit</key><false/></dict>
  <key>LimitLoadToSessionType</key><string>Aqua</string>
  <key>ProcessType</key><string>Interactive</string>
</dict>
</plist>
`, barLabel, html.EscapeString(bar), html.EscapeString(cli))
}

func cmdBar(home string, args []string) error {
	sub := ""
	if len(args) > 0 {
		sub = args[0]
	}
	domain := "gui/" + strconv.Itoa(os.Getuid())
	switch sub {
	case "install":
		// Not resolved: Homebrew's bin symlink survives an upgrade, the Cellar path does not.
		cli, err := os.Executable()
		if err != nil {
			return err
		}
		// Homebrew keeps the app under opt/, a path that survives upgrades; a local build sits beside the binary.
		bar := filepath.Join(filepath.Dir(cli), "../opt/mac-pump", barApp)
		if missing(bar) {
			bar = filepath.Join(filepath.Dir(cli), barApp)
		}
		if missing(bar) {
			return fmt.Errorf("MacPump.app not found; build it with: bar/build.sh %s", filepath.Dir(cli))
		}
		if err := os.MkdirAll(filepath.Dir(barPlistPath(home)), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(barPlistPath(home), []byte(barPlist(bar, cli)), 0o644); err != nil {
			return err
		}
		_ = exec.Command("launchctl", "bootout", domain+"/"+barLabel).Run() // replace a previous install
		if out, err := exec.Command("launchctl", "bootstrap", domain, barPlistPath(home)).CombinedOutput(); err != nil {
			return fmt.Errorf("launchctl bootstrap: %v %s", err, out)
		}
		fmt.Println("Installed. The menu bar item starts now and at every login.")
	case "uninstall":
		_ = exec.Command("launchctl", "bootout", domain+"/"+barLabel).Run()
		if err := os.Remove(barPlistPath(home)); err != nil && !os.IsNotExist(err) {
			return err
		}
		fmt.Println("Removed the menu bar item.")
	default:
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	return nil
}

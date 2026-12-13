package main

import (
	"fmt"
	"html"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"time"
)

const (
	appLabel   = "com.github.costajoao.mac-pump.app"
	oldLabel   = "com.github.costajoao.mac-pump.bar" // the name before 0.7, removed on install and uninstall
	lsregister = "/System/Library/Frameworks/CoreServices.framework/Frameworks/LaunchServices.framework/Support/lsregister"
	appExec    = "MacPump.app/Contents/MacOS/MacPump"
)

func appPlistPath(home, label string) string {
	return filepath.Join(home, "Library/LaunchAgents", label+".plist")
}

// appPlist starts the menu bar item at login. A crash restarts it; Quit does not.
func appPlist(exe, cli string) string {
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>%s</string>
  <key>AssociatedBundleIdentifiers</key><array><string>%s</string></array>
  <key>ProgramArguments</key>
  <array><string>%s</string><string>%s</string></array>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><dict><key>SuccessfulExit</key><false/></dict>
  <key>LimitLoadToSessionType</key><string>Aqua</string>
  <key>ProcessType</key><string>Interactive</string>
</dict>
</plist>
`, appLabel, appLabel, html.EscapeString(exe), html.EscapeString(cli))
}

func cmdApp(home string, args []string) error {
	sub := ""
	if len(args) > 0 {
		sub = args[0]
	}
	domain := "gui/" + strconv.Itoa(os.Getuid())
	if sub == "install" || sub == "uninstall" {
		_ = exec.Command("launchctl", "bootout", domain+"/"+oldLabel).Run()
		_ = os.Remove(appPlistPath(home, oldLabel))
	}
	switch sub {
	case "install":
		// Not resolved: Homebrew's bin symlink survives an upgrade, the Cellar path does not.
		cli, err := os.Executable()
		if err != nil {
			return err
		}
		// Homebrew keeps the app under opt/, a path that survives upgrades; a local build sits beside the binary.
		exe := filepath.Join(filepath.Dir(cli), "../opt/mac-pump", appExec)
		if missing(exe) {
			exe = filepath.Join(filepath.Dir(cli), appExec)
		}
		if missing(exe) {
			return fmt.Errorf("MacPump.app not found; build it with: app/build.sh %s", filepath.Dir(cli))
		}
		// Tell macOS about the bundle, so the login item is listed with its name and icon.
		_ = exec.Command(lsregister, "-f", filepath.Clean(filepath.Join(filepath.Dir(exe), "../.."))).Run()
		if err := os.MkdirAll(filepath.Dir(appPlistPath(home, appLabel)), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(appPlistPath(home, appLabel), []byte(appPlist(exe, cli)), 0o644); err != nil {
			return err
		}
		_ = exec.Command("launchctl", "bootout", domain+"/"+appLabel).Run() // replace a previous install
		// bootout returns before the old job is gone, and bootstrap fails until it is.
		var out []byte
		for try := 0; try < 10; try++ {
			if out, err = exec.Command("launchctl", "bootstrap", domain, appPlistPath(home, appLabel)).CombinedOutput(); err == nil {
				break
			}
			time.Sleep(500 * time.Millisecond)
		}
		if err != nil {
			return fmt.Errorf("launchctl bootstrap: %v %s", err, out)
		}
		fmt.Println("Installed. MacPump starts now and at every login.")
		// The app runs the scheduled cleanup itself, so the Homebrew service is one background item too many.
		if exec.Command("launchctl", "print", domain+"/sh.brew.mac-pump").Run() == nil {
			fmt.Println("The app now runs the scheduled cleanup. To drop the extra background item: brew services stop mac-pump")
		}
	case "uninstall":
		_ = exec.Command("launchctl", "bootout", domain+"/"+appLabel).Run()
		if err := os.Remove(appPlistPath(home, appLabel)); err != nil && !os.IsNotExist(err) {
			return err
		}
		fmt.Println("Removed MacPump from the menu bar. Scheduled cleanups stopped with it; to keep them: brew services start mac-pump")
	default:
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	return nil
}

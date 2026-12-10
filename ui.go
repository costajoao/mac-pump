package main

import (
	"fmt"
	"os"
	"strings"
	"time"
)

var (
	isTTY    = func() bool { fi, err := os.Stdout.Stat(); return err == nil && fi.Mode()&os.ModeCharDevice != 0 }()
	useColor = isTTY && os.Getenv("NO_COLOR") == ""
)

func paint(code, s string) string {
	if !useColor {
		return s
	}
	return "\x1b[" + code + "m" + s + "\x1b[0m"
}

func bold(s string) string   { return paint("1", s) }
func dim(s string) string    { return paint("2", s) }
func green(s string) string  { return paint("32", s) }
func yellow(s string) string { return paint("33", s) }

// human renders a byte count the way Finder does (decimal units).
func human(b int64) string {
	const unit = 1000
	if b < unit {
		return fmt.Sprintf("%d B", b)
	}
	div, exp := int64(unit), 0
	for n := b / unit; n >= unit && exp < 3; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %s", float64(b)/float64(div), []string{"kB", "MB", "GB", "TB"}[exp])
}

// tilde shortens the home directory so output is safe to paste in an issue.
func tilde(home, p string) string {
	if p == home || strings.HasPrefix(p, home+"/") {
		return "~" + p[len(home):]
	}
	return p
}

// logf prints one line; scheduled runs (no terminal) get a timestamp.
func logf(format string, args ...any) {
	line := fmt.Sprintf(format, args...)
	if !isTTY {
		line = time.Now().Format("2006-01-02 15:04:05 ") + line
	}
	fmt.Println(line)
}

// ago renders how long ago t was, coarsely.
func ago(t time.Time) string {
	d := time.Since(t)
	switch {
	case d < time.Hour:
		return "just now"
	case d < 48*time.Hour:
		return fmt.Sprintf("%d hours ago", int(d.Hours()))
	default:
		return fmt.Sprintf("%d days ago", int(d.Hours()/24))
	}
}

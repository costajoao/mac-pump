package main

import (
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"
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
func red(s string) string    { return paint("31", s) }

// bar draws a fixed-width meter; any non-zero share shows at least one block.
func bar(frac float64, width int) string {
	n := int(frac*float64(width) + 0.5)
	if frac > 0 && n == 0 {
		n = 1
	}
	n = max(0, min(n, width))
	return strings.Repeat("█", n) + strings.Repeat("░", width-n)
}

// row prints one line of a size ranking with a bar relative to the largest.
func row(size, largest int64, label string) {
	fmt.Printf("  %9s  %s  %s\n", human(size), dim(bar(float64(size)/float64(max(largest, 1)), 12)), label)
}

// spark draws values as a one-line chart, scaled between their min and max.
func spark(values []int64) string {
	if len(values) == 0 {
		return ""
	}
	lo, hi := values[0], values[0]
	for _, v := range values {
		lo, hi = min(lo, v), max(hi, v)
	}
	ticks := []rune("▁▂▃▄▅▆▇█")
	var b strings.Builder
	for _, v := range values {
		i := 0
		if hi > lo {
			i = int((v - lo) * int64(len(ticks)-1) / (hi - lo))
		}
		b.WriteRune(ticks[i])
	}
	return b.String()
}

// progress animates a spinner and a bar on stderr while work runs. It draws
// nothing unless stderr is a terminal, so logs and pipes stay clean.
type progress struct {
	label string
	total int
	n     atomic.Int64
	quit  chan struct{}
	done  chan struct{}
}

func startProgress(label string, total int) *progress {
	p := &progress{label: label, total: max(total, 1), quit: make(chan struct{}), done: make(chan struct{})}
	if fi, err := os.Stderr.Stat(); err != nil || fi.Mode()&os.ModeCharDevice == 0 {
		close(p.done)
		return p
	}
	go func() {
		defer close(p.done)
		frames := []rune("⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏")
		tick := time.NewTicker(80 * time.Millisecond)
		defer tick.Stop()
		for i := 0; ; i++ {
			n := int(p.n.Load())
			fmt.Fprintf(os.Stderr, "\r\x1b[K%c %s  %s  %d/%d", frames[i%len(frames)], p.label,
				bar(float64(n)/float64(p.total), 24), n, p.total)
			select {
			case <-p.quit:
				fmt.Fprint(os.Stderr, "\r\x1b[K")
				return
			case <-tick.C:
			}
		}
	}()
	return p
}

func (p *progress) step() { p.n.Add(1) }

func (p *progress) finish() {
	close(p.quit)
	<-p.done
}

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
		p = "~" + p[len(home):]
	}
	return printable(p)
}

// printable replaces control characters. File names come from disk, and in
// shared folders from other users, so a name carrying terminal escape
// sequences must not reach the terminal as-is.
func printable(s string) string {
	return strings.Map(func(r rune) rune {
		// RuneError covers bytes that are not valid UTF-8, such as a raw C1 control.
		if r < 0x20 || (r >= 0x7f && r <= 0x9f) || r == utf8.RuneError {
			return '?'
		}
		return r
	}, s)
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

package main

import (
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf8"
	"unsafe"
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

// screen keeps log lines and progress frames from interleaving.
var (
	screen   sync.Mutex
	spinning atomic.Bool
)

func stderrIsTerminal() bool {
	fi, err := os.Stderr.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

// progress animates a spinner, a bar, the elapsed time and the folder being
// measured on stderr. Without a terminal it prints one plain line instead, so
// logs and pipes stay clean but a long wait is never silent.
type progress struct {
	label   string
	total   int
	n       atomic.Int64
	current atomic.Value // string: the path most recently started
	quit    chan struct{}
	done    chan struct{}
}

func startProgress(label string, total int) *progress {
	p := &progress{label: label, total: max(total, 1), quit: make(chan struct{}), done: make(chan struct{})}
	if !stderrIsTerminal() {
		fmt.Fprintln(os.Stderr, label+"…")
		close(p.done)
		return p
	}
	go func() {
		defer close(p.done)
		frames := []rune("⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏")
		tick := time.NewTicker(80 * time.Millisecond)
		defer tick.Stop()
		start, color := time.Now(), os.Getenv("NO_COLOR") == ""
		spinning.Store(true)
		for i := 0; ; i++ {
			current, _ := p.current.Load().(string)
			screen.Lock()
			fmt.Fprint(os.Stderr, "\r\x1b[K"+progressLine(frames[i%len(frames)], p.label, int(p.n.Load()), p.total,
				time.Since(start), current, terminalWidth(), color))
			screen.Unlock()
			select {
			case <-p.quit:
				screen.Lock()
				spinning.Store(false)
				fmt.Fprint(os.Stderr, "\r\x1b[K")
				screen.Unlock()
				return
			case <-tick.C:
			}
		}
	}()
	return p
}

// progressLine renders one frame, cut to the terminal width so it never wraps.
func progressLine(frame rune, label string, n, total int, elapsed time.Duration, current string, width int, color bool) string {
	meter := bar(float64(n)/float64(total), 24)
	head := fmt.Sprintf("%c %s  ", frame, label)
	tail := fmt.Sprintf("  %3d%%  %d/%d  %ds", n*100/total, n, total, int(elapsed.Seconds()))
	if room := width - utf8.RuneCountInString(head+meter+tail) - 3; current != "" && room >= 12 {
		r := []rune(printable(current))
		if len(r) > room {
			r = append([]rune("…"), r[len(r)-room+1:]...)
		}
		tail += "  " + string(r)
	}
	if color {
		meter = "\x1b[32m" + meter + "\x1b[0m"
		tail = "\x1b[2m" + tail + "\x1b[0m"
	}
	return head + meter + tail
}

func terminalWidth() int {
	var ws struct{ Row, Col, X, Y uint16 }
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, os.Stderr.Fd(), syscall.TIOCGWINSZ, uintptr(unsafe.Pointer(&ws))); e != 0 || ws.Col == 0 {
		return 80
	}
	return int(ws.Col)
}

// begin names the path now being measured; step counts one as settled.
// Both are safe on a nil progress, for callers that want no feedback.
func (p *progress) begin(path string) {
	if p != nil {
		p.current.Store(path)
	}
}

func (p *progress) step() {
	if p != nil {
		p.n.Add(1)
	}
}

func (p *progress) finish() {
	if p == nil {
		return
	}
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
	screen.Lock()
	defer screen.Unlock()
	if spinning.Load() {
		fmt.Fprint(os.Stderr, "\r\x1b[K") // lift the progress line; the next frame redraws it below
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

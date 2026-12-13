package main

import (
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const gb = int64(1000 * 1000 * 1000)

// dataVolume is where user data lives on APFS; "/" is the sealed system snapshot.
func dataVolume() string {
	if _, err := os.Stat("/System/Volumes/Data"); err == nil {
		return "/System/Volumes/Data"
	}
	return "/"
}

func diskSpace() (free, total int64) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dataVolume(), &st); err != nil {
		return 0, 0
	}
	return int64(st.Bavail) * int64(st.Bsize), int64(st.Blocks) * int64(st.Bsize)
}

// dirSize returns the on-disk size of a path. Symlinks are not followed,
// unreadable entries count as zero, and the walk stays on the starting volume
// so a network mount or cloud folder is never traversed. APFS clones are
// counted once per file, so cloned trees look bigger than the space they hold.
func dirSize(path string) int64 { return dirSizeOnce(path, nil) }

// dirSizeOnce is dirSize with hard links counted a single time across every
// call that shares seen. Package stores hard-link the same file into many
// projects; without this a whole-home scan adds up to more than the disk.
func dirSizeOnce(path string, seen *sync.Map) int64 {
	var total int64
	var dev int32
	first := true
	_ = filepath.WalkDir(path, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		st, ok := info.Sys().(*syscall.Stat_t)
		if !ok {
			return nil
		}
		if first {
			dev, first = st.Dev, false
		} else if st.Dev != dev {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if seen != nil && st.Nlink > 1 && !d.IsDir() {
			if _, dup := seen.LoadOrStore(st.Ino, struct{}{}); dup {
				return nil
			}
		}
		total += st.Blocks * 512
		return nil
	})
	return total
}

// dirSizes measures many paths at once; missing paths report -1.
func dirSizes(paths []string) map[string]int64 { return dirSizesOnce(paths, nil, nil) }

// prog, when set, is told which path is being measured and when each is settled.
func dirSizesOnce(paths []string, seen *sync.Map, prog *progress) map[string]int64 {
	tick := prog.step
	out := make(map[string]int64, len(paths))
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, 4)
	for _, p := range paths {
		mu.Lock()
		_, dup := out[p]
		if !dup {
			out[p] = -1
		}
		mu.Unlock()
		if dup {
			tick()
			continue
		}
		if _, err := os.Lstat(p); err != nil {
			tick()
			continue
		}
		wg.Add(1)
		go func(p string) {
			defer wg.Done()
			sem <- struct{}{}
			prog.begin(p)
			n := dirSizeOnce(p, seen)
			<-sem
			mu.Lock()
			out[p] = n
			mu.Unlock()
			tick()
		}(p)
	}
	wg.Wait()
	return out
}

func output(name string, args ...string) string {
	b, _ := exec.Command(name, args...).Output()
	return strings.TrimSpace(string(b))
}

// swapUsed parses `vm.swapusage: total = 1024.00M  used = 512.00M ...`.
func swapUsed() int64 {
	f := strings.Fields(output("sysctl", "-n", "vm.swapusage"))
	for i, w := range f {
		if w == "used" && i+2 < len(f) {
			return parseSize(f[i+2])
		}
	}
	return 0
}

func parseSize(s string) int64 {
	if s == "" {
		return 0
	}
	mult := map[byte]float64{'K': 1 << 10, 'M': 1 << 20, 'G': 1 << 30}[s[len(s)-1]]
	if mult == 0 {
		mult = 1
	} else {
		s = s[:len(s)-1]
	}
	v, _ := strconv.ParseFloat(s, 64)
	return int64(v * mult)
}

func localSnapshots() int {
	return strings.Count(output("tmutil", "listlocalsnapshots", "/"), "com.apple.TimeMachine")
}

// Folders that hold many unrelated things: the deep scan reports their
// children instead of one opaque total.
var containers = []string{"Library", "Library/Application Support", "Library/Containers", "Library/Group Containers", "Library/Caches", "Library/Developer"}

// Never walked: listing these can trigger downloads or permission prompts.
var skipDeep = []string{"Library/CloudStorage", "Library/Mobile Documents", ".Trash"}

// deepFolders lists every folder to measure for `scan --deep`: the children
// of home, with container folders replaced by their own children.
func deepFolders(home string) []string {
	skip := map[string]bool{}
	for _, c := range append(append([]string{}, containers...), skipDeep...) {
		skip[filepath.Join(home, c)] = true
	}
	homeDev, ok := device(home)
	if !ok {
		return nil
	}
	var out []string
	for _, dir := range append([]string{""}, containers...) {
		entries, _ := os.ReadDir(filepath.Join(home, dir))
		for _, d := range entries {
			p := filepath.Join(home, dir, d.Name())
			// A folder on another volume is a mount: a network share or a VM's
			// file bridge. Walking one can hang, and it is not this disk anyway.
			if dev, ok := device(p); d.IsDir() && !skip[p] && ok && dev == homeDev {
				out = append(out, p)
			}
		}
	}
	return out
}

func device(path string) (int32, bool) {
	var st syscall.Stat_t
	if err := syscall.Lstat(path, &st); err != nil {
		return 0, false
	}
	return st.Dev, true
}

type appMemory struct {
	name  string
	bytes int64
}

// topMemory sums resident memory per app from `ps -axo rss=,comm=` and returns
// the five largest above 500 MB. Helper processes count toward their app.
func topMemory(ps string) []appMemory {
	sum := map[string]int64{}
	for _, line := range strings.Split(ps, "\n") {
		kb, path, ok := strings.Cut(strings.TrimSpace(line), " ")
		n, err := strconv.ParseInt(kb, 10, 64)
		if !ok || err != nil {
			continue
		}
		name := filepath.Base(path)
		if app, _, found := strings.Cut(path, ".app/"); found {
			name = filepath.Base(app)
		}
		sum[name] += n * 1024
	}
	var out []appMemory
	for name, b := range sum {
		if b >= gb/2 {
			out = append(out, appMemory{name, b})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].bytes > out[j].bytes })
	if len(out) > 5 {
		out = out[:5]
	}
	return out
}

// addSample keeps one free-space sample per day, newest last, 90 days at most.
// Lines are "YYYY-MM-DD <free bytes>".
func addSample(lines []string, day string, free int64) []string {
	if n := len(lines); n > 0 && strings.HasPrefix(lines[n-1], day+" ") {
		lines = lines[:n-1]
	}
	lines = append(lines, fmt.Sprintf("%s %d", day, free))
	return lines[max(0, len(lines)-90):]
}

// recordFree appends today's free space to the history file and returns every
// sample, oldest first. Failing to write only costs the timeline.
func recordFree(path string, now time.Time, free int64) []int64 {
	data, _ := os.ReadFile(path)
	lines := addSample(nonEmptyLines(string(data)), now.Format("2006-01-02"), free)
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	_ = os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644)
	var out []int64
	for _, l := range lines {
		if _, v, ok := strings.Cut(l, " "); ok {
			if n, err := strconv.ParseInt(v, 10, 64); err == nil {
				out = append(out, n)
			}
		}
	}
	return out
}

// recordCleanup appends one "time before after" line per real cleanup and
// keeps the last 200. Failing to write only costs the history.
func recordCleanup(path string, now time.Time, before, after int64) {
	data, _ := os.ReadFile(path)
	lines := append(nonEmptyLines(string(data)), fmt.Sprintf("%s %d %d", now.Format(time.RFC3339), before, after))
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	_ = os.WriteFile(path, []byte(strings.Join(lines[max(0, len(lines)-200):], "\n")+"\n"), 0o644)
}

// pastCleanups renders the last n cleanups, newest first. Space held by a
// snapshot is not free yet, so a cleanup can show less than it deleted.
func pastCleanups(path string, n int) []string {
	var out []string
	for _, c := range readCleanups(path, n) {
		out = append(out, fmt.Sprintf("%s  freed %9s  %s free after", c.Time.Local().Format("2006-01-02 15:04"), human(max(c.After-c.Before, 0)), human(c.After)))
	}
	return out
}

type cleanup struct {
	Time   time.Time `json:"time"`
	Before int64     `json:"before"`
	After  int64     `json:"after"`
}

// readCleanups returns the last n recorded cleanups, newest first.
func readCleanups(path string, n int) []cleanup {
	data, _ := os.ReadFile(path)
	lines := nonEmptyLines(string(data))
	var out []cleanup
	for i := len(lines) - 1; i >= 0 && len(out) < n; i-- {
		var stamp string
		var c cleanup
		if _, err := fmt.Sscanf(lines[i], "%s %d %d", &stamp, &c.Before, &c.After); err != nil {
			continue
		}
		var err error
		if c.Time, err = time.Parse(time.RFC3339, stamp); err == nil {
			out = append(out, c)
		}
	}
	return out
}

func nonEmptyLines(s string) []string {
	var out []string
	for _, l := range strings.Split(s, "\n") {
		if strings.TrimSpace(l) != "" {
			out = append(out, l)
		}
	}
	return out
}

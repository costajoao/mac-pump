package main

import (
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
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

// dirSize returns the on-disk size of a path. Symlinks are not followed, and
// unreadable entries count as zero. APFS clones are counted once per file, so
// cloned trees look bigger than the space they really hold.
func dirSize(path string) int64 {
	var total int64
	_ = filepath.WalkDir(path, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if info, err := d.Info(); err == nil {
			if st, ok := info.Sys().(*syscall.Stat_t); ok {
				total += st.Blocks * 512
			}
		}
		return nil
	})
	return total
}

// dirSizes measures many paths at once; missing paths report -1.
func dirSizes(paths []string) map[string]int64 {
	out := make(map[string]int64, len(paths))
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, 4)
	for _, p := range paths {
		if _, seen := out[p]; seen {
			continue
		}
		out[p] = -1
		if _, err := os.Lstat(p); err != nil {
			continue
		}
		wg.Add(1)
		go func(p string) {
			defer wg.Done()
			sem <- struct{}{}
			n := dirSize(p)
			<-sem
			mu.Lock()
			out[p] = n
			mu.Unlock()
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

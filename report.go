package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// planRow is one line of the cleanup plan. Size is -1 when there is nothing to measure.
type planRow struct {
	Name  string `json:"name"`
	About string `json:"about"`
	Size  int64  `json:"size"`
	Run   bool   `json:"run"`
	Note  string `json:"note"`
}

// planRows says what a clean would do with every cleaner that applies to this
// Mac, and names the ones that do not.
func planRows(e *env, all []cleaner, sizes map[string]int64) (rows []planRow, absent []string) {
	for _, c := range all {
		size, present := int64(0), false
		for _, p := range c.measured(e) {
			if sizes[p] >= 0 {
				size, present = size+sizes[p], true
			}
		}
		run, reason, gone := c.plan(e, size, present)
		if gone {
			absent = append(absent, c.name)
			continue
		}
		if !present {
			size = -1
		}
		rows = append(rows, planRow{c.name, c.about, size, run, reason})
	}
	wt := planRow{"worktrees", "Merged git worktrees", -1, false, "off (set worktrees.enabled and worktrees.roots)"}
	if e.cfg.Worktrees.Enabled {
		wt.Run, wt.Note = true, "remove merged, clean, idle git worktrees"
	}
	return append(rows, wt), absent
}

type sized struct {
	Path string `json:"path"`
	Size int64  `json:"size"`
}

// settings is what `mac-pump config set` can change.
type settings struct {
	LowDiskGB  int              `json:"low_disk_gb"`
	Worktrees  bool             `json:"worktrees"`
	AutoUpdate bool             `json:"auto_update"`
	Cleaners   []cleanerSetting `json:"cleaners"`
}

type cleanerSetting struct {
	Name    string `json:"name"`
	About   string `json:"about"`
	Enabled bool   `json:"enabled"`
}

type daySample struct {
	Day  string `json:"day"`
	Free int64  `json:"free"`
}

// scanJSON prints what `scan` knows as one JSON object, for the menu bar item.
// Sizes are bytes. Fields are only ever added, never renamed.
// quick leaves out everything that needs measuring, so it answers at once.
func scanJSON(e *env, quick bool) {
	state := filepath.Dir(configPath(e.home))
	free, total := diskSpace()
	recordFree(filepath.Join(state, "history"), time.Now(), free)

	out := struct {
		Version   string      `json:"version"`
		Free      int64       `json:"free"`
		Total     int64       `json:"total"`
		Low       int64       `json:"low"`
		History   []daySample `json:"history"`
		Plan      []planRow   `json:"plan"`
		Consumers []sized     `json:"consumers"`
		Cleanups  []cleanup   `json:"cleanups"`
		Findings  []string    `json:"findings"`
		Partial   bool        `json:"partial"`
		Settings  settings    `json:"settings"`
		Update    string      `json:"update_available"` // a newer version, or ""
	}{Update: updateAvailable(state), Version: version, Free: free, Total: total, Low: int64(e.cfg.LowDiskGB) * gb, Partial: quick}
	out.Settings = settings{LowDiskGB: e.cfg.LowDiskGB, Worktrees: e.cfg.Worktrees.Enabled, AutoUpdate: e.cfg.AutoUpdate}
	for _, c := range cleaners() {
		out.Settings.Cleaners = append(out.Settings.Cleaners, cleanerSetting{c.name, c.about, !e.cfg.disabled(c.name)})
	}

	data, _ := os.ReadFile(filepath.Join(state, "history"))
	for _, l := range nonEmptyLines(string(data)) {
		var s daySample
		if _, err := fmt.Sscanf(l, "%s %d", &s.Day, &s.Free); err == nil {
			out.History = append(out.History, s)
		}
	}
	out.Cleanups = readCleanups(filepath.Join(state, "cleanups"), 30)
	if !quick {
		all, watch, sizes := measure(e)
		out.Plan, _ = planRows(e, all, sizes)
		sort.Slice(watch, func(i, j int) bool { return sizes[watch[i]] > sizes[watch[j]] })
		for i, p := range watch {
			if i == 10 || sizes[p] < gb {
				break
			}
			out.Consumers = append(out.Consumers, sized{tilde(e.home, p), sizes[p]})
		}
		out.Findings = findings(e.home)
	}

	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	_ = enc.Encode(out)
}

// mac-pump keeps a developer Mac from filling up: it reports where the disk
// went and removes data that can be regenerated.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
)

const usage = `MacPump keeps a developer Mac from filling up.

Usage:
  mac-pump [scan]              report disk usage and what a cleanup would do (read-only)
      --deep                   also rank every folder in your home (a couple of minutes)
      --json [--quick]         the same report as JSON, for other programs;
                               --quick leaves out what needs measuring
  mac-pump clean [flags]       remove regenerable data
      --dry-run                print what would happen, change nothing
      --aggressive             also run the low-disk cleaners now
      --scheduled              for the hourly service: run only when a run is due
  mac-pump config [init]       show the effective config, or write a default file
  mac-pump config set <key> <value>
                               change low_disk_gb, worktrees.enabled, auto_update
                               or disable.<cleaner>
  mac-pump update [--check]    install the newest version (Homebrew), or only look for one
  mac-pump app install | uninstall
                               optional MacPump app in the menu bar: free space, report, preview, clean now
  mac-pump system <command>    optional root helper for system-level leftovers
      scan                     measure system areas (complete only with sudo)
      run [--dry-run]          run the root-only cleanup once
      install | uninstall      add or remove the daily LaunchDaemon (needs sudo)
      status                   show whether the helper is installed
  mac-pump version
`

func main() {
	args := os.Args[1:]
	cmd := "scan"
	if len(args) > 0 {
		cmd, args = args[0], args[1:]
	}
	if cmd == "system" {
		// The root helper is started by launchd with no HOME, and as root it
		// must never look up a program in a folder a user can write to.
		os.Setenv("PATH", "/usr/bin:/bin:/usr/sbin:/sbin")
		cmdSystem(args)
		return
	}
	home, err := os.UserHomeDir()
	if err != nil {
		fail(err)
	}
	// launchd starts jobs with a bare PATH; the tools we call live here.
	os.Setenv("PATH", "/opt/homebrew/bin:/usr/local/bin:"+filepath.Join(home, ".local/bin")+":"+os.Getenv("PATH")+":/usr/bin:/bin:/usr/sbin:/sbin")
	switch cmd {
	case "version", "--version", "-v":
		fmt.Println(version)
	case "help", "--help", "-h":
		fmt.Print(usage)
	case "scan":
		fs := flag.NewFlagSet("scan", flag.ExitOnError)
		deep := fs.Bool("deep", false, "also rank every folder in your home")
		asJSON := fs.Bool("json", false, "print the report as JSON, for other programs")
		quick := fs.Bool("quick", false, "with --json: only what needs no measuring")
		_ = fs.Parse(args)
		if *asJSON {
			scanJSON(newEnv(home, false, false), *quick)
			return
		}
		cmdScan(newEnv(home, false, false), *deep)
	case "clean":
		fs := flag.NewFlagSet("clean", flag.ExitOnError)
		dry := fs.Bool("dry-run", false, "print what would happen, change nothing")
		aggressive := fs.Bool("aggressive", false, "also run the low-disk cleaners now")
		scheduled := fs.Bool("scheduled", false, "for the hourly service: run only when a run is due")
		_ = fs.Parse(args)
		e := newEnv(home, *dry, *aggressive)
		stamp := filepath.Join(filepath.Dir(configPath(home)), "last-run")
		if *scheduled {
			var last time.Time
			if info, err := os.Stat(stamp); err == nil {
				last = info.ModTime()
			}
			if !due(last, time.Now(), e.low) {
				return
			}
		}
		cmdClean(e)
		if *scheduled && !e.dry {
			// Once per scheduled run: look for a new release, and install it when asked to.
			state := filepath.Dir(configPath(home))
			if latest, err := checkLatest(state, latestURL); err != nil {
				logf("update check failed: %v", err)
			} else if newer(latest, version) {
				logf("MacPump %s is available (this is %s)", latest, version)
				if e.cfg.AutoUpdate {
					if err := upgrade(home); err != nil {
						logf("update failed: %v", err)
					}
				}
			}
		}
		if !e.dry { // a manual clean counts too: the next scheduled run waits its turn
			_ = os.MkdirAll(filepath.Dir(stamp), 0o755)
			_ = os.WriteFile(stamp, nil, 0o644)
		}
	case "update":
		if err := cmdUpdate(home, len(args) > 0 && args[0] == "--check"); err != nil {
			fail(err)
		}
	case "app", "bar": // bar is the name before 0.7
		if err := cmdApp(home, args); err != nil {
			fail(err)
		}
	case "config":
		if len(args) > 0 && args[0] == "set" {
			if len(args) != 3 {
				fail(fmt.Errorf("usage: mac-pump config set <key> <value>"))
			}
			if err := setConfig(configPath(home), args[1], args[2]); err != nil {
				fail(err)
			}
			return
		}
		cmdConfig(home, len(args) > 0 && args[0] == "init")
	default:
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "mac-pump:", err)
	os.Exit(1)
}

// due decides whether the hourly service should clean now: once a day, or
// every 6 hours while the disk is low, so a disk that fills in the afternoon
// does not wait for tomorrow and a disk that stays low is not scrubbed hourly.
func due(last, now time.Time, low bool) bool {
	if low {
		return now.Sub(last) >= 6*time.Hour
	}
	return now.Sub(last) >= 23*time.Hour
}

func newEnv(home string, dry, aggressive bool) *env {
	cfg, err := loadConfig(configPath(home))
	if err != nil {
		fail(err)
	}
	free, _ := diskSpace()
	return &env{
		ctx: context.Background(), cfg: cfg, home: home, dry: dry,
		low: aggressive || free < int64(cfg.LowDiskGB)*gb,
	}
}

// measure sizes everything the cleaners and the watch list point at.
func measure(e *env) (all []cleaner, watch []string, sizes map[string]int64) {
	all = cleaners()
	watch = watchList(e)
	var paths []string
	for _, c := range all {
		paths = append(paths, c.measured(e)...)
	}
	paths = append(paths, watch...)
	p := startProgress("measuring caches", len(paths))
	sizes = dirSizesOnce(paths, nil, p)
	p.finish()
	return all, watch, sizes
}

func cmdScan(e *env, deep bool) {
	all, watch, sizes := measure(e)

	free, total := diskSpace()
	fmt.Printf("%s %s\n", bold("MacPump"), version)
	if latest := updateAvailable(filepath.Dir(configPath(e.home))); latest != "" {
		fmt.Println(yellow("Version " + latest + " is available. Run `mac-pump update`."))
	}
	fmt.Println()
	tint, lowBytes := green, int64(e.cfg.LowDiskGB)*gb
	if free < lowBytes {
		tint = red
	} else if free < 2*lowBytes {
		tint = yellow
	}
	used := float64(total-free) / float64(max(total, 1))
	fmt.Printf("%s  %s  %d%% used\n      %s total · %s used · %s free\n", bold("Disk"), tint(bar(used, 30)),
		int(used*100+0.5), human(total), human(total-free), human(free))
	if hist := recordFree(filepath.Join(filepath.Dir(configPath(e.home)), "history"), time.Now(), free); len(hist) > 1 {
		lowest := hist[0]
		for _, v := range hist {
			lowest = min(lowest, v)
		}
		fmt.Printf("%s  %s  %s\n", bold("Free"), spark(hist),
			dim(fmt.Sprintf("last %d days · lowest %s · now %s", len(hist), human(lowest), human(free))))
	}
	fmt.Println()

	fmt.Println(bold("Cleanup plan"))
	rows, absent := planRows(e, all, sizes)
	for _, r := range rows {
		col := "-"
		if r.Size >= 0 {
			col = human(r.Size)
		}
		mark, note := green("clean"), r.Note
		if !r.Run {
			mark, note = dim("keep "), dim(r.Note)
		}
		fmt.Printf("  %-17s %9s  %s  %s\n", r.Name, col, mark, note)
	}
	if len(absent) > 0 {
		fmt.Println(dim("  not on this Mac: " + strings.Join(absent, ", ")))
	}

	fmt.Println("\n" + bold("Largest known consumers"))
	sort.Slice(watch, func(i, j int) bool { return sizes[watch[i]] > sizes[watch[j]] })
	for i, p := range watch {
		if i == 10 || sizes[p] < gb {
			break
		}
		row(sizes[p], sizes[watch[0]], tilde(e.home, p))
	}

	if deep {
		folders := deepFolders(e.home)
		p := startProgress("walking your home folder", len(folders))
		all := dirSizesOnce(folders, &sync.Map{}, p)
		p.finish()
		sort.Slice(folders, func(i, j int) bool { return all[folders[i]] > all[folders[j]] })
		fmt.Println("\n" + bold("Largest folders in your home"))
		for i, p := range folders {
			if i == 20 || all[p] < gb {
				break
			}
			row(all[p], all[folders[0]], tilde(e.home, p))
		}
	}

	if r, ok := readReport(); ok {
		fmt.Printf("\n%s %s\n", bold("System areas"), dim("(measured by the root helper "+ago(r.Generated)+")"))
		printAreas(r)
	} else {
		fmt.Println("\n" + dim("System areas need root to measure. Run `sudo mac-pump system scan` once,\nor `sudo mac-pump system install` for a daily report."))
	}

	if apps := topMemory(output("ps", "-axo", "rss=,comm=")); len(apps) > 0 {
		fmt.Printf("\n%s %s\n", bold("Memory"), dim("(report only; quit or restart an app to get it back)"))
		for _, a := range apps {
			row(a.bytes, apps[0].bytes, printable(a.name))
		}
	}

	if past := pastCleanups(filepath.Join(filepath.Dir(configPath(e.home)), "cleanups"), 8); len(past) > 0 {
		fmt.Println("\n" + bold("Last cleanups"))
		for _, l := range past {
			fmt.Println("  " + l)
		}
	}
	if found := findings(e.home); len(found) > 0 {
		fmt.Println("\n" + bold("Worth a look"))
		for _, f := range found {
			fmt.Printf("  %s %s\n", yellow("!"), f)
		}
	}
	hint := "Nothing was changed. Run `mac-pump clean --dry-run` to preview, `mac-pump clean` to apply."
	if !deep {
		hint += "\nSomething missing from the list? `mac-pump scan --deep` ranks every folder in your home."
	}
	fmt.Println("\n" + dim(hint))
}

// watchList is the set of directories that most often explain a full disk on
// a developer Mac, plus whatever the config adds.
func watchList(e *env) []string {
	rel := []string{
		"Library/Caches", ".cache", ".npm", "Library/pnpm", "go/pkg", ".cargo", ".rustup", ".gradle", ".m2",
		"Library/Developer/Xcode/DerivedData", "Library/Developer/CoreSimulator",
		"Library/Containers/com.docker.docker", ".orbstack", ".colima", ".lima",
		".ollama", ".cache/huggingface", "Library/Application Support/Claude/vm_bundles",
	}
	var out []string
	for _, r := range rel {
		out = append(out, filepath.Join(e.home, r))
	}
	for _, w := range e.cfg.Watch {
		out = append(out, expand(e.home, w))
	}
	return out
}

func cmdClean(e *env) {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	e.ctx = ctx

	before, _ := diskSpace()
	mode := ""
	if e.dry {
		mode = " (dry run)"
	}
	logf("MacPump %s: %s free%s", version, human(before), mode)
	if e.low {
		logf("low disk: aggressive cleaners enabled")
	}

	// In a terminal a progress line sits under the log; a scheduled run only logs.
	all := cleaners()
	var p *progress
	if stderrIsTerminal() {
		p = startProgress("cleaning", len(all)+1)
	}
	for _, c := range all {
		if ctx.Err() != nil {
			break
		}
		p.begin(c.name)
		paths := c.measured(e)
		var size int64
		if e.cfg.LimitsGB[c.name] > 0 { // measuring is only needed to compare against a limit
			for _, n := range dirSizes(paths) {
				size += max(n, 0)
			}
		}
		if run, _, _ := c.plan(e, size, anyExists(paths)); run {
			logf("%s: %s", c.name, c.about)
			e.current = c
			c.run(e)
		}
		p.step()
	}
	if e.cfg.Worktrees.Enabled && ctx.Err() == nil {
		p.begin("worktrees")
		logf("worktrees: merged git worktrees")
		cleanWorktrees(e)
	}
	p.finish()

	after, _ := diskSpace()
	if ctx.Err() != nil {
		logf("interrupted: %s free", human(after))
		os.Exit(130)
	}
	logf("done: %s free (was %s)", human(after), human(before))
	if !e.dry {
		recordCleanup(filepath.Join(filepath.Dir(configPath(e.home)), "cleanups"), time.Now(), before, after)
	}
	if n := localSnapshots(); n > 0 && !e.dry {
		logf("note: %s can hold freed space for up to 24 hours", snapshotCount(n))
	}
}

func cmdConfig(home string, init bool) {
	path := configPath(home)
	if init {
		if !missing(path) {
			fail(fmt.Errorf("%s already exists", path))
		}
		data, _ := json.MarshalIndent(defaultConfig(), "", "  ")
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			fail(err)
		}
		if err := os.WriteFile(path, append(data, '\n'), 0o644); err != nil {
			fail(err)
		}
		fmt.Println("wrote", path)
		return
	}
	cfg, err := loadConfig(path)
	if err != nil {
		fail(err)
	}
	data, _ := json.MarshalIndent(cfg, "", "  ")
	state := "in use"
	if missing(path) {
		state = "not present, showing defaults"
	}
	fmt.Printf("# %s (%s)\n%s\n", path, state, data)
}

func cmdSystem(args []string) {
	sub := ""
	if len(args) > 0 {
		sub = args[0]
	}
	var err error
	switch sub {
	case "scan":
		p := startProgress("measuring system areas", 1)
		r := systemScan()
		p.finish()
		fmt.Println(bold("System areas"))
		printAreas(r)
		if !r.Root {
			fmt.Println(dim("\nPartial: most of these are unreadable without root. Run `sudo mac-pump system scan`."))
		} else if err := writeReport(r); err == nil {
			fmt.Println(dim("\nSaved, so a plain `mac-pump scan` shows these too."))
		}
	case "run":
		err = systemRun(len(args) > 1 && args[1] == "--dry-run")
	case "install":
		err = systemInstall()
	case "uninstall":
		err = systemUninstall()
	case "status":
		systemStatus()
	default:
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	if err != nil {
		fail(err)
	}
}

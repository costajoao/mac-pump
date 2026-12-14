<h1 align="center">MacPump</h1>

<p align="center">
  <strong>Keeps a developer Mac from filling up.</strong><br>
  One small Go binary that shows where the disk went and pumps out what can be regenerated.
</p>

<p align="center">
  <a href="https://github.com/costajoao/mac-pump/actions/workflows/ci.yml"><img src="https://github.com/costajoao/mac-pump/actions/workflows/ci.yml/badge.svg" alt="CI"></a>
  <img src="https://img.shields.io/badge/platform-macOS-black" alt="macOS">
  <img src="https://img.shields.io/badge/dependencies-none-brightgreen" alt="No dependencies">
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-MIT-blue" alt="MIT license"></a>
</p>

<p align="center">
  <img src="docs/assets/app.png" alt="The MacPump window: disk meter, free space over five days, past cleanups and what the next cleanup would remove" width="600">
</p>

## Why

A Mac used for development does not fill up with documents. It fills up with
build caches, package stores, container layers, and worktrees from branches that
merged weeks ago. General-purpose cleaners either miss those or delete all of
them and leave every build cold.

mac-pump is built for that machine:

- **Caps caches instead of wiping them.** The Go build cache is only cleared once
  it passes 10 GB; pnpm and uv are pruned of what no project references.
- **Removes merged git worktrees**, and only when it can prove the work is in a
  merged pull request.
- **Knows why free space does not come back.** Time Machine local snapshots hold
  deleted data for up to 24 hours; mac-pump tells you, and thins them when the
  disk is actually low.
- **Adapts to the machine.** Only the tools you have installed are considered,
  each one is asked where its data lives, and `scan --deep` ranks every folder
  in your home so nothing large stays invisible.
- **Runs unattended.** One run a day, sooner when the disk runs low, a dry-run mode, and a log.
- **Small on purpose.** One static binary, standard library only, no telemetry,
  no network access of its own.

## Install

```sh
brew install costajoao/tap/mac-pump
```

Or with Go:

```sh
go install github.com/costajoao/mac-pump@latest
```

## Use

```sh
mac-pump                    # read-only report: where the disk went, what a cleanup would do
mac-pump scan --deep        # also rank every folder in your home (a couple of minutes)
mac-pump clean --dry-run    # preview a cleanup, change nothing
mac-pump clean              # do it
```

<p align="center">
  <img src="docs/assets/scan.svg" alt="mac-pump scan output" width="760">
</p>

<p align="center">
  <img src="docs/assets/clean.svg" alt="mac-pump clean --dry-run output" width="520">
</p>

`scan` and `clean` show a progress line in a terminal. `scan` also draws a meter for the disk, and bars
for every ranking. It also keeps one free-space sample a day in
`~/.config/mac-pump/history` (90 days at most) and draws them as a timeline, so
you can see whether the disk is filling up or holding steady.

Run it unattended with Homebrew services. The service wakes once an hour, checks
free space, and exits unless a run is due: once a day, or every 6 hours while
the disk is below `low_disk_gb`. Nothing stays in memory between checks.

```sh
brew services start mac-pump
```

The log is at `$(brew --prefix)/var/log/mac-pump.log`. Ctrl+C or a stop signal
ends a run cleanly between steps.

## What it cleans

Everything here can be rebuilt or downloaded again.

| Cleaner | What | When |
| --- | --- | --- |
| `go-build` | Go build cache | At 10 GB or more |
| `pnpm` | pnpm store | Always: only unreferenced packages |
| `pnpm-old-stores` | Stores left by older pnpm versions, which pnpm never prunes | Unused for 90 days |
| `uv` | uv cache | Always: only unused entries |
| `npm` | npm cache | At 5 GB or more |
| `yarn` | Yarn cache | At 5 GB or more |
| `bun` | Bun install cache | At 5 GB or more |
| `pip` | pip cache | At 2 GB or more |
| `poetry` | Poetry downloads (virtualenvs are kept) | At 2 GB or more |
| `poetry-envs` | Poetry virtualenvs with no package installed or updated for 30 days | Always |
| `cargo` | Cargo registry and git checkouts | At 5 GB or more |
| `cocoapods` | CocoaPods cache | At 2 GB or more |
| `swiftpm` | Swift Package Manager cache | At 2 GB or more |
| `xcode-previews` | SwiftUI preview simulators | At 2 GB or more |
| `simulator-caches` | iOS simulator caches | At 2 GB or more |
| `android-studio` | Android Studio caches and indexes | At 5 GB or more |
| `konan` | Kotlin/Native compiler cache | At 2 GB or more |
| `homebrew` | Old Homebrew versions and downloads | Always: older than 7 days |
| `xcode-derived` | Xcode DerivedData | Projects not built for 30 days |
| `xcode-devices` | Xcode device support files | Versions unused for 90 days |
| `xcode-simulators` | Simulators whose runtime is gone | Always |
| `docker` | Untagged images, build cache older than 7 days | Always, if Docker is running |
| `browser-clones` | App clones Chromium browsers leave after an unclean exit | Always: never one a running browser needs |
| `gcloud-logs` | gcloud CLI logs, which are never rotated | Always: older than 30 days |
| `mail-downloads` | Copies of attachments opened from Mail; the messages keep theirs | Always: older than 30 days |
| `docker-unused` | Images unused for 14 days | Low disk only |
| `go-modcache` | Go module cache | Low disk only |
| `gradle` | Gradle caches | Low disk only |
| `pub-cache` | Dart and Flutter packages; kept while globally activated tools use them | Low disk only |
| `snapshots` | Time Machine local snapshots | Low disk only |
| `worktrees` | Merged git worktrees | Opt-in, see below |

A cleaner only shows up when its tool is installed and its data exists. mac-pump
asks each tool where it keeps its data (`pnpm store path`, `uv cache dir`,
`npm config get cache`, `brew --cache`, `go env GOCACHE` and so on) instead of
assuming the default location, so a relocated cache is still found.

"Low disk" means less than 40 GB free, or `mac-pump clean --aggressive`.

## What it never touches

- Docker volumes, and images that have a tag and were used recently.
- Worktrees with uncommitted or untracked files, or commits that are not in a
  merged pull request.
- Anything outside your home directory and your per-user temp folder. The delete
  path refuses everything else, including top-level folders such as `~/Documents`.
- Conversation history and settings of AI tools. Some cleaners call `~/.claude`
  junk; it holds your sessions and project memory.

`mac-pump scan` also reports things that deserve a human decision and leaves
them alone: a full Trash, installers older than 30 days in Downloads, data left
in Application Support by apps that are no longer installed, large Xcode
archives, Android emulators, SDK images and simulator runtimes, old iOS
device backups, data from deleted user accounts, login items
that point at a missing program, preference files that no longer parse, and
swap usage.

## Configuration

mac-pump works without a config file. To change the defaults:

```sh
mac-pump config init    # writes ~/.config/mac-pump/config.json
mac-pump config         # shows the effective configuration
mac-pump config set low_disk_gb 30        # or worktrees.enabled, disable.<cleaner>
```

```json
{
  "low_disk_gb": 40,
  "limits_gb": { "go-build": 10, "npm": 5, "cargo": 5 },
  "disable": ["homebrew"],
  "watch": ["~/Library/Application Support/SomeVM"],
  "worktrees": {
    "enabled": false,
    "roots": ["~/src/worktrees"],
    "idle_days": 2,
    "delete_remote_branch": false
  }
}
```

`limits_gb` sets the size at which a cache is cleared, per cleaner; entries you
leave out keep their default. `disable` takes cleaner names from the table above. `watch` adds directories to
the size report. An unknown key is an error, so a typo cannot silently turn a
safety setting off.

## Merged worktrees

Off by default. With `worktrees.enabled` and at least one root, mac-pump removes
a linked worktree only when all of these hold:

1. `git status` is clean: nothing modified, nothing untracked.
2. Every local commit is inside a pull request that GitHub reports as merged.
   Commits made after the merge keep the worktree.
3. Its HEAD has not moved for `idle_days`.
4. No running process has its working directory inside it.
5. Its git-ignored files are all build output (`node_modules`, `dist`, `.next`,
   `__pycache__` and the like, see `worktrees.disposable`). Removing a worktree
   deletes ignored files too, so one that holds a `.env`, a local database or an
   export is kept and reported.

The local branch is deleted with the worktree. The remote branch is deleted only
with `delete_remote_branch`, and only if it still points at the merged commit.
This cleaner needs `git` and an authenticated [`gh`](https://cli.github.com).

## System helper (optional, root)

Part of a full disk is outside your home folder, where only root can look: the
installer macOS leaves behind after an update (tens of gigabytes), swap, other
users' temp folders, the Spotlight index, system-wide app data.

```sh
sudo mac-pump system scan         # measure system areas once and save the result
mac-pump system run --dry-run     # preview the root cleanup, no privileges needed
sudo mac-pump system install      # daily helper: cleanup plus a fresh report
sudo mac-pump system uninstall    # remove it
```

The helper is a LaunchDaemon that does two things once a day:

- **Cleans three things:** macOS installer data older than 14 days, rotated
  system logs older than 30 days, and core dumps older than 7 days.
- **Measures the system areas** and saves a report, so a plain `mac-pump scan`
  shows them with a note on what each one is. Everything else in that list is
  reported, never deleted.

It is designed to hold as little privilege as a root job can:

- It runs a fixed task list. It takes no arguments, reads no config file, and
  opens no socket. The report is a file it writes and you read: nothing an
  unprivileged process controls flows back to it.
- The binary is copied to `/Library/PrivilegedHelperTools`, owned by root.
  Homebrew's prefix is writable by your user, and a root job must not run a file
  you (or malware running as you) can replace. After an upgrade, run
  `sudo mac-pump system install` again; `mac-pump system status` tells you when.
- It only deletes inside folders that root alone can write, and every delete is
  resolved from an open handle on the base folder, so a folder swapped for a
  symlink cannot redirect it somewhere else.
- Installer data is only removed when every file in it is older than 14 days, so
  an update that is being staged is never touched.

macOS protects some folders even from root. If an area you expect is missing,
that is the likely reason.

## The MacPump app

Optional. A small item in the menu bar shows free space and the last cleanup.
"Open MacPump" shows a window with the disk meter, free space over time, what
the next cleanup would do, past cleanups and the largest folders, plus a Settings
tab for the low-disk threshold and for turning cleaners on or off, and an About
tab with the version. "Clean Now" runs a cleanup in the background.

The app measures by itself shortly after it starts and a few times a day, so the
window opens with numbers and refreshes them behind the scenes. "Next cleanup"
lists what will be removed first, largest first: five rows, and the rest on request.

<p align="center">
  <img src="docs/assets/app-settings.png" alt="The Settings tab: low-disk threshold, automatic updates, git worktrees and a switch per cleaner" width="400">
  <img src="docs/assets/app-about.png" alt="The About tab: version, links and where the command line and settings file are" width="400">
</p>

```sh
mac-pump app install      # start it now and at every login
mac-pump app uninstall    # remove it
```

The app also runs the scheduled cleanup, once an hour like the Homebrew service,
so with the app installed you can drop the service (`brew services stop mac-pump`)
and have one background item less. Its log is `~/Library/Logs/mac-pump.log`.

It is a separate program, `MacPump.app`, with no cleanup logic of its own: it
draws what `mac-pump scan --json` reports and runs `mac-pump clean`. Only one
copy runs at a time, and it restarts itself after an upgrade.

## Updates

MacPump looks for a new release once a day, during the scheduled cleanup, and the
app looks a few times a day. A new version is always announced: in `mac-pump scan`,
in the app, and as a notification. Nothing is installed unless you ask:

```sh
mac-pump update                        # install the newest version now (Homebrew)
mac-pump update --check                # only look
mac-pump config set auto_update true   # install new versions by themselves
```

The check asks GitHub for the latest release tag and sends nothing about you.

After an update the app restarts on the new version by itself, the next time its menu is
opened at the latest. It does so by registering its login item again, because macOS refuses
to restart a login item whose program file changed since login.
The root helper is never updated automatically: run `sudo mac-pump system install`
after an upgrade.

## Why did my free space not go up?

Time Machine takes a local snapshot every hour and keeps it for a day. A
snapshot holds every block that existed when it was taken, so files deleted
afterwards keep their space until it expires. macOS drops snapshots by itself
when space runs out, and `mac-pump clean` thins them once free space is under
`low_disk_gb`.

## Uninstall

```sh
brew services stop mac-pump
mac-pump app uninstall            # only if you installed the app
sudo mac-pump system uninstall    # only if you installed the helper
brew uninstall mac-pump
rm -rf ~/.config/mac-pump
```

## Contributing

Issues and pull requests are welcome. A new cleaner is one entry in
`cleaners.go`; it must only remove data that can be regenerated, and it must
respect `--dry-run`.

```sh
go test ./...
go run . scan
```

## License

[MIT](LICENSE)

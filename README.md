# tines ⑂

**Safe, redundant backups from your terminal.** Back up one source to as many
targets as you like, watch every connection live, and never worry about an
accidental overwrite.

Like the tines of a fork, `tines` fans a single source out to N targets: an
external drive, a NAS over SMB, a server over SSH, a cloud bucket. All of it is
managed from a Bubble Tea dashboard that draws your backups as a flow chart.

```
 STREAMS               ● Photos
 › ● Photos            trash kept 90d · tripwire 20% · verify on · config mirror on
   ◐ Documents
                                                  ╭──────────────────────────────╮
                                                  │ ● ssd  12ms                  │
                                          ┌─────▶ │ ✔ in sync  checked just now  │
 ╭────────────────────╮                   │       │ last backup: 2h ago ✔        │
 │ ● SOURCE  4ms      │───────────────────┼─────▶ │ ● nas  41ms                  │
 │ /Users/me/Photos   │                   │       │ ◐ 12 file(s) behind          │
 ╰────────────────────╯                   └┈┈┈┈┈▷ │ ○ usb-stick  offline         │
```

## Why tines

Backup tools usually fail in the boring ways: the wrong disk mounted, an empty
source "mirrored" over a full target, an `rsync --delete` typo. `tines` is built
around making those mistakes hard to make.

### Safety model

| Guard | What it does |
|---|---|
| **Plan first** | Every run starts with a dry run that lists what will be copied, overwritten and trashed. Nothing is written until you confirm, and a target is refused if it changed since, or if the run would now overwrite or trash something the plan did not list. |
| **Trash, not delete** | Files that are overwritten or removed on a target are *moved* to `<target>/.tines-trash/<timestamp>/`. Trash is only pruned after your retention period (default 90 days). |
| **Target markers** | A target gets a `.tines-target.json` marker. `tines` refuses to write into a folder with a marker from a different stream (if it carries this stream's ID or name, as after re-adding a stream or target, you can type `reclaim`), and into a non-empty folder without a marker unless you type `adopt`. |
| **Unplugged drive detection** | A missing `/Volumes/X` (or `/media/...`) is never silently recreated on your boot disk. |
| **Mass-delete tripwire** | A plan that would trash more than N% of a target (default 20%) needs a typed confirmation. So does an empty source. |
| **No overlaps** | Source and targets (and targets of other streams) may never be the same folder or nested inside each other. |
| **One run at a time** | A per-stream lock prevents concurrent runs, even across processes. |
| **Free-space check** | If the plan copies more than the target has free, the run is blocked before anything is written; a target that would end up over 90% full gets a warning. |
| **Verify** | Optional checksum verification after each run, or on demand with `tines verify`. It is read-only. |
| **Typed confirmations** | Risky steps require typing a word (`init`, `adopt`, `reclaim`, `delete`, `empty`), not just pressing `y`. |
| **Deleting a stream is safe** | Removing a stream or target only edits the config. Backup data is never touched. |

## Features

- **1 → N streams**: one source, any number of targets: a full copy on each (`mirror`), or one backup spread over several drives (`fill`).
- **Wizard** to create a stream in a minute: it tests every connection as you go.
- **Live dashboard**: connection status and latency of the source and every target (refreshed every 5 s), sync state per target ("in sync" / "12 files behind"), animated transfer lines, progress, speed and ETA.
- **Duplicate finder** (`f`): scan a stream's source, one of its targets or any other folder for byte-identical files (any file type). Same-sized files are compared by MD5, so most files are never read. Browse groups with path, size and date, mark copies with `space` (`a` marks all but the oldest), and delete them after typing `delete`. At least one copy per group is always kept. Deleted files are removed for good, not trashed.
- **Manual start** from the dashboard (`r`) or the command line (`tines run`).
- **Many named streams**, each with its own settings (excludes, bandwidth limit, retention, tripwire, verification, notifications).
- **One global config** (`~/.config/tines/config.yaml`) describing everything. It is also copied into each target (`.tines-meta/config.yaml`), so a lost laptop does not mean a lost setup.
- **Any backend** through [rclone](https://rclone.org): local folders, external drives, SFTP, SMB, S3, B2, WebDAV, Google Drive, and about 50 more.

## Install

`tines` uses [rclone](https://rclone.org/install/) as its transfer engine.

With Homebrew (macOS and Linux; also installs `rclone`):

```sh
brew install chriha/tines/tines
tines doctor
```

Upgrade with `brew upgrade tines`.

With Go:

```sh
brew install rclone            # or see https://rclone.org/install/
go install github.com/chriha/tines/cmd/tines@latest
tines doctor
```

Or build from source:

```sh
git clone https://github.com/chriha/tines && cd tines
make build && ./bin/tines
```

Supported: macOS and Linux.

## Quick start

```sh
tines            # open the dashboard (the wizard starts if you have no streams yet)
```

1. Press **`t`** and **`a`** to register a target (a drive, stick, card, NAS or cloud bucket). It has to be connected.
2. Press **`n`** and follow the wizard: name → source → pick one or more registered targets → safety settings.
3. Press **`s`** to preview exactly what a sync would and would not touch.
4. Press **`r`** to see the plan, confirm, and start the backup.
5. Press **`c`** any time to re-check whether targets are in sync, **`v`** to verify checksums.

### Targets

Targets are registered once and shared by as many streams as you like. Press **`t`** on the dashboard
(or run `tines targets`):

```
   NAME                TYPE      CAPACITY   LEFT       USED          STATUS
 › ● Desk SSD          SSD       931.5 GiB  412.3 GiB  ███████░░░░░  connected 3ms
   ○ Old stick         USB stick 14.9 GiB   3.1 GiB    █████████░░░  not connected
```

- **Only connected targets can be added.** tines connects, reads the capacity, and refuses a target it cannot reach.
- **Type** is one of microSD, HDD, SSD, USB stick, NAS, Cloud or Other. It is a label you choose; tines does not guess it from the hardware.
- **Capacity left** is re-read whenever a target is connected (on every status check, after each run, and with `r` in the Targets view). While a target is unplugged, the **last known** value stays visible, marked as such.
- Connections that cannot report their size (some cloud remotes) show `—`.
- **`U` unmounts** the selected target's removable volume (press it twice to confirm; `diskutil` on macOS, `umount` on Linux). It is refused while a stream using the target is running or being checked, and macOS refuses it while files are open. Afterwards it is safe to unplug.
- A target that is not connected has an **unknown** sync state (never "behind"): the last known state is kept until it is back.
- A target that a stream still uses cannot be removed. Removing a target only forgets it in tines; its files are never touched.

### Streams and connected targets

A stream can sync as soon as **at least one** of its targets is connected; it then backs up to the connected ones and
says so ("1 of 2 targets connected"). In `fill` mode it needs all of them. Streams with **no** connected target move to an **UNAVAILABLE** list below the
others, still selectable but not runnable.

### Several targets: mirror or fill

Each stream has a mode. Set it in the wizard, with `e` on the dashboard, or with `tines mode <stream> mirror|fill`.

| Mode | What happens |
|---|---|
| `mirror` (default) | Every target gets a **full copy**. A target that is too small is blocked; the others still run. |
| `fill` | Each file is stored **once**. Targets are filled in order; when one is full, the next one takes the rest. |

`fill` gives you more space, **not redundancy**: if a drive dies, the files on it are gone from the backup. Also:

- **All targets must be connected** for every run, because they hold one backup together. `--target` is refused.
- Files stay on the target they are on. If a changed file no longer fits there, the new version goes to another target and then the old one moves to trash.
- A run is blocked before anything is written if the files do not fit on all targets together. tines leaves 1% of each target (at most 1 GiB) free.
- Local targets on the same filesystem (two folders on one disk or mounted share) share its free space. tines cannot detect this for remotes (two paths on one SFTP server or cloud account) or for APFS volumes of one container: each counts the full free space, so a run can fill up partway.
- A target that does not report its free space (some cloud remotes) never counts as full, so put it last.
- To restore, copy the contents of all targets into one folder.
- Switching from `mirror` to `fill` keeps the copies you already have; only new files are stored once.
- It needs rclone 1.75 or newer.

### Sync preview

Press **`s`** on a stream for a scrollable, read-only list of every source file and what a sync does with it, per target:

| Row | Meaning |
|---|---|
| `+ new` / `~ update` | will be copied (an overwritten file's old version goes to trash) |
| `- to trash` | only on the target; will be moved to trash |
| `= in sync` | included, already identical |
| `· skipped` (muted) | **not synced**: matches one of your excludes, or is an OS system file |
| `· elsewhere` (muted) | `fill` mode: stored on another target of the stream |
| `! no room` | `fill` mode: fits on no target; a run is blocked |
| `? unknown` | included, but the target is offline so it could not be compared |

`tab` switches target, `m` cycles the filter (all / changes only / synced only / not synced), `g` `G` jump to the ends, `r` reloads.

### Dashboard keys

| Key | Action | Key | Action |
|---|---|---|---|
| `↑` `↓` | switch stream | `n` | new stream (wizard) |
| `r` | plan + run backup | `a` | add a registered target to this stream |
| `s` | sync preview | `t` | targets view |
| `c` | check sync state | `e` | edit settings |
| `v` | verify (read-only) | `d` | remove target from stream / delete stream |
| `x` | cancel running backup | `?` | safety help |
| `p` | ping all connections now | `q` | quit |

### Command line

```
tines                      open the dashboard
tines new                  open the wizard
tines list                 list streams and targets   [--json]
tines targets              registered targets: type, capacity, capacity left, connection
tines status [stream]      connection + sync state + capacity left (scriptable)
tines run <stream>         plan, confirm and run   [--dry-run] [--yes] [--target name]
                           [--init-targets] [--allow-mass-delete]
tines mode <stream> [m]    show or set the mode: mirror or fill
tines verify <stream>      compare source and every target (read-only)
tines schedule <stream>    print a crontab line for unattended runs
tines export [file]        write the global config
tines import <file>        restore config, or: tines import --from <target-path>
tines doctor               check the rclone installation
```

`--yes` only skips the final "start?" question. It never bypasses a safety
confirmation; claiming a new target needs `--init-targets` and a large delete
needs `--allow-mass-delete`. Unattended runs therefore skip anything unusual and
fail loudly instead of guessing: if a target is blocked (full, not connected, …), skipped at a confirmation or fails,
or the source cannot be read, `notify_command` runs and the exit code is 1, even if the other targets succeeded.

A delete is large when it exceeds the stream's `max_delete_percent` of the files on the target (`0` turns the check off).
Up to 10 files are never treated as large, even if they are everything on the target. If the size of the target cannot be
determined, any delete needs the confirmation.

`tines list --json` prints one object per target of each stream, for other front ends: the stream's mode, the last run and its outcome,
the target's capacity and, under `sizes`, how much the backup held after each of the last 60 successful runs.

## Configuration

```yaml
version: 1
defaults:                      # copied into every new stream, and fills in settings a stream leaves out
  trash_retention_days: 90
  max_delete_percent: 20
  mirror_config: true
targets:                       # registered once, shared by streams
  - { id: 9b1c0a77d2, name: ssd, type: SSD, kind: local, spec: /Volumes/Backup/Photos }
  - { id: 51e7f2a0cc, name: nas, type: NAS, kind: smb, spec: ":smb,host='nas.local',user='me',pass='enc:v1:…':media/photos" }
streams:
  - id: 3fa9c1d2e8
    name: Photos
    source: { kind: local, spec: /Users/me/Photos }
    targets: [9b1c0a77d2, 51e7f2a0cc]      # target ids
    settings:
      excludes: ["/Cache/**", "/Projects/big.iso", "node_modules/**", "*.tmp"]
      fill: false                          # true: continue on the next target when one is full
      bandwidth_limit: 10M
      checksum: false
      transfers: 4
      trash_retention_days: 90
      max_delete_percent: 20
      verify_after: true
      mirror_config: true
      notify_command: osascript -e 'display notification "$TINES_MESSAGE"'
      schedule: "0 3 * * *"
```

A `spec` is any [rclone path](https://rclone.org/docs/#syntax-of-remote-paths), so
existing rclone remotes (`mynas:backups/photos`) work out of the box.

Older configs that list targets inline inside each stream are migrated automatically the next time the config is saved
(the previous file is kept as `config.yaml.bak`). Migrated local targets get the type `Other`; press `e` in the Targets view to set it.

State (last runs, sync cache, last known capacity of each target) lives separately in `~/.local/state/tines/`. The config
file is written atomically with mode `0600` and the previous version is kept as `config.yaml.bak`.

**Secrets:** SFTP uses your ssh-agent or a key file and stores no password. SMB passwords are
*encrypted* (AES-256-GCM) in the config as `pass='enc:v1:…'`. The key is kept in the macOS Keychain, or
in `~/.config/tines/secret.key` (mode `0600`) elsewhere; it is never written to the config or mirrored to
targets. After restoring a config on a new machine, re-add SMB targets (the key does not travel with the config).
The password is decrypted only in memory when rclone is started, and passed to it in its environment, not on its command line.

### Disaster recovery

Because each target carries a copy of the config:

```sh
tines import --from /Volumes/Backup/Photos      # any target path or rclone spec
```

If the imported config has a `notify_command`, `import` shows it and keeps it only when you answer `y`.

### Scheduling

`tines schedule Photos` prints a ready-to-paste crontab line. It sets `TINES_RCLONE` to the rclone found
now, because cron's `PATH` is minimal. If `TINES_CONFIG` or `TINES_STATE_DIR` is set in your shell, the line
sets it too (as an absolute path), so scheduled runs use the same config and state. Print the line again if
rclone moves or one of these variables changes. Run each stream once interactively first, so that targets are
initialised and the safety confirmations have been given.

## How it works

`tines` is a safety and UX layer over `rclone sync`:
`--backup-dir` provides the trash, `--dry-run` provides the plan, `rclone check` provides verification,
and a reserved `.tines-*` namespace on each target is excluded from every sync so tines' own files can never be deleted by a sync.

## Development

```sh
make test      # unit tests; integration tests use real rclone and skip if it is missing (fail when CI is set)
make build
make release   # tag and push the next release
```

### Releasing

`make release` tags the next release from the [Conventional Commits](https://www.conventionalcommits.org) since
the last `v*` tag: a `feat` bumps the minor version, anything else the patch; the first release is `v1.0.0`. It
checks that you are on `main` with a clean tree, in sync with `origin/main`, that the tag doesn't exist yet and that
the `ci` workflow succeeded on HEAD (needs `gh`). It then shows the version and the commits and asks before it
creates and pushes an annotated tag. The pushed tag runs the release workflow, which tests, builds the binaries with
GoReleaser, publishes the GitHub release with a grouped changelog and pushes the formula to the Homebrew tap.

| Variable     | Effect                                                                                    |
|--------------|-------------------------------------------------------------------------------------------|
| `DRY_RUN=1`  | show the version and commits, create no tag                                               |
| `MAJOR=1`    | allow a major bump (a `type!:` commit or a `BREAKING CHANGE:` footer); refused otherwise, as v2+ needs a `/v2` module path for `go install …@latest` to see it |
| `V=vX.Y.Z`   | tag this version instead; must be greater than the last release                           |
| `SKIP_CI=1`  | skip the CI and `HOMEBREW_TAP_TOKEN` checks                                               |

Example: `make release DRY_RUN=1`.

#### One-time Homebrew setup

The release workflow pushes the formula to the tap `chriha/homebrew-tines` (install: `brew install
chriha/tines/tines`). That needs a fine-grained personal access token with *Contents: read and write* on the tap
repo only, stored as the `HOMEBREW_TAP_TOKEN` secret of this repo: `gh secret set HOMEBREW_TAP_TOKEN`. `make
release` refuses to tag while the secret is missing.

## License

[MIT](LICENSE)

## Excludes

Every stream has an `excludes` list (edit it in the TUI or in the config). Patterns use
[rclone filter syntax](https://rclone.org/filtering/) and apply to sync, plan, size and verify alike:

| Pattern | Matches |
|---|---|
| `/Cache/**` | the top-level `Cache` directory and everything in it |
| `/Projects/big.iso` | exactly that one file |
| `node_modules/**` | a `node_modules` directory at any depth |
| `*.tmp` | any `.tmp` file at any depth |

A leading `/` anchors the pattern to the source root; without it the pattern matches at any depth.
Use `**` to exclude a directory's contents. Excluded paths are neither copied nor deleted from the target.

### macOS and Windows system files (always excluded)

macOS and Windows create files on volumes on their own, which would otherwise make `verify` fail.
These are excluded from every stream automatically: `._*`, `.DS_Store`, `.AppleDouble`, `.Spotlight-V100`,
`.Trashes`, `.fseventsd`, `.TemporaryItems`, `.DocumentRevisions-V100`, `.VolumeIcon.icns`, `.apdisk`,
`.localized`, `.com.apple.timemachine.donotpresent`, `Thumbs.db`, `desktop.ini`, `$RECYCLE.BIN`,
`System Volume Information`.

`._name` files are AppleDouble sidecars: on filesystems that cannot store macOS metadata natively
(exFAT, FAT32, SMB/NFS shares), macOS writes extended attributes, tags and resource forks into a hidden `._name`
file next to `name`. They are not your data.

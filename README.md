# Music Sync for Windows

Two-way sync between a music folder on your PC and the Raspberry Pi: the Windows
counterpart of the [Android app](https://github.com/RainTomorow/music-sync-app).
One `.exe`, no installer, and it only runs while its window is open.

## Download

**[MusicSync.exe (latest build)](https://github.com/RainTomorow/music-sync-windows/releases/download/latest/MusicSync.exe)**:
rebuilt automatically on every push to `main`. Put it anywhere and double-click it.

The window is a Microsoft Edge InPrivate "app" window (no tabs or address bar, never signed in
or synced; Edge ships with Windows 10/11). Closing it quits the app. Without Edge, it opens in
your default browser.

**Antivirus:** the exe is unsigned, so a few machine-learning scanners may flag it as
"suspicious" until it builds reputation. It's built by GitHub Actions from this repo; compare
the SHA-256 on the release with your download.

## First run

1. **Trust the Pi once.** The app checks the Pi's identity against your `known_hosts`.
   If you've ever connected with `ssh pi@raspberrypi.local` and answered *yes*, you're set.
2. **SSH key.** The app logs in with your SSH key (default `%USERPROFILE%\.ssh\id_ed25519`),
   which must be in the Pi's `~/.ssh/authorized_keys` and have no passphrase. No passwords
   are stored anywhere.
3. **Music folder.** Enter your music folder (for example `D:\Music`) or use **Browse…**.
   Everything else is under *Connection & options*.
4. Press **MERGE**. The first sync for a folder never deletes anything; it records the
   baseline that later syncs use to detect deletions and moves.

## Buttons

| | Behaviour |
|---|---|
| **PUSH TO PI** | Full overwrite of the Pi: uploads every PC file (even ones the Pi already has) and removes Pi-only files. |
| **PULL FROM PI** | Full overwrite of the PC: downloads every Pi file and removes PC-only files. |
| **MERGE** | Two-way. Asks which copy to keep for every file that differs between the sides. |

- **Auto-merge newer files** (checkbox under the buttons): in MERGE the newer copy wins without asking.
  Copies with the same date but different content still ask.
- **Deleted on one side**: MERGE asks for each file whether to delete it on the other side too or restore
  it; nothing is pre-selected. With *Auto-merge newer files*, a copy edited since the last sync is
  restored without asking. PUSH/PULL list their removals for confirmation, all pre-selected.
- **Nothing is erased.** Deleted files go to `Music/.trash` on the Pi (hidden by the web dashboard) or to
  `.trash` inside your PC music folder.
- **Moves and renames** (same size and date under a new path) are repeated on the other side in MERGE
  instead of re-transferring the file.
- **Interrupted transfers can't corrupt songs**: a song is written to `<name>.tmp`, checked against the
  expected size, and only then put in place of the old file. **Cancel** stops mid-file and cleans up;
  `.tmp` files left by a crash or lost connection are removed at the start of the next sync.
- **Safety stop**: if either side suddenly looks empty (unplugged drive, wrong folder) while
  files were synced before, or the source of a PUSH/PULL is empty, the sync stops instead of
  deleting everything on the other side.
- **Ignored**: hidden files and folders (`.trash`, `.nomedia`), `*.tmp`, `desktop.ini`,
  `Thumbs.db`, and the folders you list (default: `SD Playlists`).
- **Windows names**: Pi files whose names can't exist on Windows (`:` `?` `*`, a trailing dot,
  or names differing only by case) are skipped and listed in the log.
- **Playlists** (`.m3u`/`.m3u8`) are stored with paths relative to the music folder, which
  works for playlists in the root of both `D:\Music` and the Pi's `Music` folder. Absolute
  Windows paths, phone paths (`/storage/…/Music/…`) and SD-card style `Music/…` lines are
  converted automatically.

Settings, the per-folder sync record and a log live in `%APPDATA%\MusicSync\`.

## Building

CI (`.github/workflows/build.yml`) runs `go vet`, the unit tests and the build on Windows,
then updates the `latest` release. Locally:

```
go mod tidy
go test ./...
go build -trimpath -ldflags "-H windowsgui" -o MusicSync.exe .
```

The sync decisions (`planner.go`) are a direct port of the Android app's `SyncPlanner.kt`
and share its test cases, so both apps make the same decisions. A PC folder and a phone that
sync with the same Pi each keep their own record of the last sync.

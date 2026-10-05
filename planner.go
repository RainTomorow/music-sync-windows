package main

// --- SYNC PLANNING ---
// Pure decision logic (no network or disk access) so it can be unit tested.
// Port of the Android app's SyncPlanner.kt: both apps must decide the same way.

import (
	"sort"
	"strings"

	"golang.org/x/text/unicode/norm"
)

// FileState is a file's modification time (Unix seconds) and size in bytes.
type FileState struct {
	Time int64
	Size int64
}

// FileStates maps a path relative to the music root ("Rock/song.flac") to its state.
type FileStates map[string]FileState

// ManifestEntry records both sides of a file right after the last successful sync.
type ManifestEntry struct {
	LocalTime, LocalSize, RemoteTime, RemoteSize int64
}

type Rename struct {
	From string `json:"from"`
	To   string `json:"to"`
}

type Conflict struct {
	File       string `json:"file"`
	LocalTime  int64  `json:"localTime"`
	RemoteTime int64  `json:"remoteTime"`
	LocalSize  int64  `json:"localSize"`
	RemoteSize int64  `json:"remoteSize"`
}

type SyncMode string

const (
	ModePush  SyncMode = "PUSH"
	ModePull  SyncMode = "PULL"
	ModeMerge SyncMode = "MERGE"
)

type SyncPlan struct {
	Upload       []string
	Download     []string
	Conflicts    []Conflict
	DeleteRemote []string // deleted on the PC since the last sync: remove from the Pi
	DeleteLocal  []string // deleted on the Pi since the last sync: remove from the PC
	RenameRemote []Rename // moved/renamed on the PC: repeat the move on the Pi
	RenameLocal  []Rename // moved/renamed on the Pi: repeat the move on the PC
}

func isPlaylist(p string) bool {
	l := strings.ToLower(p)
	return strings.HasSuffix(l, ".m3u") || strings.HasSuffix(l, ".m3u8")
}

// Hidden files/folders (.trash, .nomedia, .thumbnails) and leftovers from interrupted transfers are never synced.
func isIgnoredName(name string) bool {
	return strings.HasPrefix(name, ".") || strings.HasSuffix(strings.ToLower(name), ".tmp")
}

// foldKey compares paths the way Windows does (case-insensitive), and treats
// NFC/NFD spellings of the same name as equal.
func foldKey(p string) string {
	return norm.NFC.String(strings.ToLower(p))
}

func abs64(x int64) int64 {
	if x < 0 {
		return -x
	}
	return x
}

// FAT32/exFAT round mtimes to 2s. Playlist sizes differ between sides because of path normalisation.
func differs(p string, aTime, aSize, bTime, bSize int64) bool {
	return abs64(aTime-bTime) > 2 || (!isPlaylist(p) && aSize != bSize)
}

func unionKeys(local, remote FileStates, manifest map[string]ManifestEntry) []string {
	set := make(map[string]struct{}, len(local)+len(remote))
	for k := range local {
		set[k] = struct{}{}
	}
	for k := range remote {
		set[k] = struct{}{}
	}
	for k := range manifest {
		set[k] = struct{}{}
	}
	keys := make([]string, 0, len(set))
	for k := range set {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// planSync decides what to transfer.
//
// PUSH: the PC wins. Uploads new/changed files and removes from the Pi what was deleted on the PC.
// PULL: the Pi wins. Downloads new/changed files and removes from the PC what was deleted on the Pi.
// MERGE: changes on either side are applied; only files changed on both sides are conflicts.
//
// Deletions are only ever inferred for files in manifest (seen on both sides at the last
// successful sync), so a missing manifest means nothing is deleted.
func planSync(mode SyncMode, local, remote FileStates, manifest map[string]ManifestEntry, canRenameLocal bool) *SyncPlan {
	plan := &SyncPlan{}
	var newLocal, newRemote []string

	for _, f := range unionKeys(local, remote, manifest) {
		l, hasL := local[f]
		r, hasR := remote[f]
		m, hasM := manifest[f]
		localChanged := hasL && hasM && differs(f, l.Time, l.Size, m.LocalTime, m.LocalSize)
		remoteChanged := hasR && hasM && differs(f, r.Time, r.Size, m.RemoteTime, m.RemoteSize)

		switch {
		case hasL && hasR:
			if !differs(f, l.Time, l.Size, r.Time, r.Size) {
				continue
			}
			// Untouched on both sides since the last sync
			if hasM && !localChanged && !remoteChanged {
				continue
			}
			switch mode {
			case ModePush:
				plan.Upload = append(plan.Upload, f)
			case ModePull:
				plan.Download = append(plan.Download, f)
			default:
				switch {
				case hasM && localChanged && !remoteChanged:
					plan.Upload = append(plan.Upload, f)
				case hasM && remoteChanged && !localChanged:
					plan.Download = append(plan.Download, f)
				default:
					plan.Conflicts = append(plan.Conflicts, Conflict{f, l.Time, r.Time, l.Size, r.Size})
				}
			}
		case hasL:
			if !hasM {
				if mode != ModePull {
					plan.Upload = append(plan.Upload, f)
					newLocal = append(newLocal, f)
				}
				continue
			}
			// Was on both sides, now gone from the Pi: deleted there. Local edits since then are never discarded.
			switch mode {
			case ModePush:
				plan.Upload = append(plan.Upload, f)
			case ModePull:
				if !localChanged {
					plan.DeleteLocal = append(plan.DeleteLocal, f)
				}
			default:
				if localChanged {
					plan.Upload = append(plan.Upload, f)
				} else {
					plan.DeleteLocal = append(plan.DeleteLocal, f)
				}
			}
		case hasR:
			if !hasM {
				if mode != ModePush {
					plan.Download = append(plan.Download, f)
					newRemote = append(newRemote, f)
				}
				continue
			}
			// Was on both sides, now gone from the PC: deleted here. Pi edits since then are never discarded.
			switch mode {
			case ModePush:
				if !remoteChanged {
					plan.DeleteRemote = append(plan.DeleteRemote, f)
				}
			case ModePull:
				plan.Download = append(plan.Download, f)
			default:
				if remoteChanged {
					plan.Download = append(plan.Download, f)
				} else {
					plan.DeleteRemote = append(plan.DeleteRemote, f)
				}
			}
		}
		// Gone from both sides: nothing to do, its manifest entry is simply dropped.
	}

	plan.DeleteRemote, plan.Upload, plan.RenameRemote = matchRenames(plan.DeleteRemote, newLocal, plan.Upload, local,
		func(d string) FileState { m := manifest[d]; return FileState{m.LocalTime, m.LocalSize} })
	if canRenameLocal {
		plan.DeleteLocal, plan.Download, plan.RenameLocal = matchRenames(plan.DeleteLocal, newRemote, plan.Download, remote,
			func(d string) FileState { m := manifest[d]; return FileState{m.RemoteTime, m.RemoteSize} })
	}
	return plan
}

// matchRenames treats a file that disappeared from one side plus a new file on that same side
// with the same size and mtime as a move/rename. Only unambiguous one-to-one matches count;
// everything else stays a delete + transfer.
func matchRenames(deleted, added, transfers []string, current FileStates, lastSeen func(string) FileState) ([]string, []string, []Rename) {
	same := func(d, n string) bool {
		seen, now := lastSeen(d), current[n]
		return seen.Size == now.Size && abs64(seen.Time-now.Time) <= 2
	}
	var renames []Rename
	movedFrom, movedTo := map[string]bool{}, map[string]bool{}
	for _, d := range deleted {
		hit, hits := "", 0
		for _, n := range added {
			if same(d, n) {
				hit, hits = n, hits+1
			}
		}
		if hits != 1 {
			continue
		}
		rivals := 0
		for _, other := range deleted {
			if same(other, hit) {
				rivals++
			}
		}
		if rivals != 1 {
			continue
		}
		renames = append(renames, Rename{d, hit})
		movedFrom[d], movedTo[hit] = true, true
	}
	return without(deleted, movedFrom), without(transfers, movedTo), renames
}

func without(list []string, drop map[string]bool) []string {
	var out []string
	for _, s := range list {
		if !drop[s] {
			out = append(out, s)
		}
	}
	return out
}

// buildManifest returns what to remember for the next sync: every file present on both sides
// that is either in sync now, was transferred this run, or was already recorded and hasn't
// changed since. Unresolved conflicts are left out so they come up again instead of being
// silently accepted as the new baseline.
func buildManifest(local, remote FileStates, previous map[string]ManifestEntry, transferred map[string]bool) map[string]ManifestEntry {
	result := make(map[string]ManifestEntry)
	for f, l := range local {
		r, ok := remote[f]
		if !ok {
			continue
		}
		old, hasOld := previous[f]
		switch {
		case transferred[f] || !differs(f, l.Time, l.Size, r.Time, r.Size):
			result[f] = ManifestEntry{l.Time, l.Size, r.Time, r.Size}
		case hasOld && !differs(f, l.Time, l.Size, old.LocalTime, old.LocalSize) &&
			!differs(f, r.Time, r.Size, old.RemoteTime, old.RemoteSize):
			result[f] = old
		}
	}
	return result
}

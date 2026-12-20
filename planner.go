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

// planSync decides what to transfer. Must decide exactly like the Android app's planSync.
//
// PUSH: a full overwrite of the Pi from the PC. Every PC file is uploaded, even one the Pi already has an
//       identical copy of, and every file that exists only on the Pi is removed from it (moved to the Pi's
//       trash), so the Pi ends up an exact copy.
// PULL: the same in the other direction: every Pi file is downloaded and the PC ends up an exact copy.
// MERGE: two-way. A file on only one side is copied to the other, unless it was on both sides at the last
//        sync (then it was deleted on the other side, and the user chooses: delete it here too, or restore
//        it; with autoMergeNewer, a copy edited since the last sync is restored without asking).
//        A file that differs between the sides is a conflict the user resolves, or, with autoMergeNewer,
//        the newer copy wins; copies with the same time but different content still ask.
//
// In MERGE, deletions are only ever inferred for files in manifest (seen on both sides at the last
// successful sync), so a missing manifest means nothing is deleted.
func planSync(mode SyncMode, local, remote FileStates, manifest map[string]ManifestEntry, canRenameLocal, autoMergeNewer bool) *SyncPlan {
	plan := &SyncPlan{}
	var newLocal, newRemote []string

	for _, f := range unionKeys(local, remote, manifest) {
		l, hasL := local[f]
		r, hasR := remote[f]
		m, hasM := manifest[f]
		// MERGE only: in sync at the last sync and untouched on both sides since. The content is the same even
		// if the times don't match (e.g. a copy whose mtime couldn't be set). Not a change, not a conflict.
		if mode == ModeMerge && hasL && hasR && hasM &&
			!differs(f, l.Time, l.Size, m.LocalTime, m.LocalSize) &&
			!differs(f, r.Time, r.Size, m.RemoteTime, m.RemoteSize) {
			continue
		}

		switch mode {
		case ModePush:
			switch {
			case hasL:
				plan.Upload = append(plan.Upload, f)
			case hasR:
				plan.DeleteRemote = append(plan.DeleteRemote, f)
			}

		case ModePull:
			switch {
			case hasR:
				plan.Download = append(plan.Download, f)
			case hasL:
				plan.DeleteLocal = append(plan.DeleteLocal, f)
			}

		default: // MERGE
			switch {
			case hasL && hasR:
				if !differs(f, l.Time, l.Size, r.Time, r.Size) {
					continue
				}
				gap := l.Time - r.Time
				switch {
				case autoMergeNewer && gap > 2:
					plan.Upload = append(plan.Upload, f)
				case autoMergeNewer && gap < -2:
					plan.Download = append(plan.Download, f)
				default:
					plan.Conflicts = append(plan.Conflicts, Conflict{f, l.Time, r.Time, l.Size, r.Size})
				}
			case hasL:
				if !hasM {
					plan.Upload = append(plan.Upload, f)
					newLocal = append(newLocal, f)
					continue
				}
				// Was on both sides, now gone from the Pi: deleted there. The user chooses delete or restore,
				// except that with autoMergeNewer a PC copy edited since the last sync is restored.
				if autoMergeNewer && differs(f, l.Time, l.Size, m.LocalTime, m.LocalSize) {
					plan.Upload = append(plan.Upload, f)
				} else {
					plan.DeleteLocal = append(plan.DeleteLocal, f)
				}
			case hasR:
				if !hasM {
					plan.Download = append(plan.Download, f)
					newRemote = append(newRemote, f)
					continue
				}
				// Was on both sides, now gone from the PC: deleted here. The user chooses delete or restore,
				// except that with autoMergeNewer a Pi copy edited since the last sync is restored.
				if autoMergeNewer && differs(f, r.Time, r.Size, m.RemoteTime, m.RemoteSize) {
					plan.Download = append(plan.Download, f)
				} else {
					plan.DeleteRemote = append(plan.DeleteRemote, f)
				}
			}
			// Gone from both sides: nothing to do, its manifest entry is simply dropped.
		}
	}

	// MERGE: a file about to be removed from one side plus a new file on that side with the same size and
	// mtime is a move: repeat the move instead of transferring the file again. PUSH/PULL transfer everything,
	// so newLocal/newRemote stay empty there and nothing is matched.
	goneFromPC := func(d string) FileState {
		if m, ok := manifest[d]; ok {
			return FileState{m.LocalTime, m.LocalSize}
		}
		return remote[d]
	}
	goneFromPi := func(d string) FileState {
		if m, ok := manifest[d]; ok {
			return FileState{m.RemoteTime, m.RemoteSize}
		}
		return local[d]
	}
	plan.DeleteRemote, plan.Upload, plan.RenameRemote = matchRenames(plan.DeleteRemote, newLocal, plan.Upload, local, goneFromPC)
	if canRenameLocal {
		plan.DeleteLocal, plan.Download, plan.RenameLocal = matchRenames(plan.DeleteLocal, newRemote, plan.Download, remote, goneFromPi)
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

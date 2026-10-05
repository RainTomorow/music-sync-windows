package main

import (
	"reflect"
	"sort"
	"testing"
)

// Same cases as the Android app's SyncPlannerTest.kt.

const t0 = int64(1_700_000_000)

func synced(files map[string]FileState) map[string]ManifestEntry {
	m := make(map[string]ManifestEntry, len(files))
	for f, s := range files {
		m[f] = ManifestEntry{s.Time, s.Size, s.Time, s.Size}
	}
	return m
}

func eq(t *testing.T, what string, got, want []string) {
	t.Helper()
	g, w := append([]string(nil), got...), append([]string(nil), want...)
	sort.Strings(g)
	sort.Strings(w)
	if len(g) == 0 && len(w) == 0 {
		return
	}
	if !reflect.DeepEqual(g, w) {
		t.Errorf("%s = %v, want %v", what, got, want)
	}
}

func TestNoManifestMeansNoDeletions(t *testing.T) {
	p := planSync(ModeMerge, FileStates{"a.flac": {t0, 10}}, FileStates{"b.flac": {t0, 20}}, nil, true)
	eq(t, "upload", p.Upload, []string{"a.flac"})
	eq(t, "download", p.Download, []string{"b.flac"})
	eq(t, "deleteRemote", p.DeleteRemote, nil)
	eq(t, "deleteLocal", p.DeleteLocal, nil)
}

func TestDeletedOnPCIsDeletedOnPiInMergeAndPush(t *testing.T) {
	manifest := synced(map[string]FileState{"a.flac": {t0, 10}})
	for _, mode := range []SyncMode{ModeMerge, ModePush} {
		p := planSync(mode, FileStates{}, FileStates{"a.flac": {t0, 10}}, manifest, true)
		eq(t, string(mode)+" deleteRemote", p.DeleteRemote, []string{"a.flac"})
		eq(t, string(mode)+" download", p.Download, nil)
	}
}

func TestPullRestoresFileDeletedOnPC(t *testing.T) {
	p := planSync(ModePull, FileStates{}, FileStates{"a.flac": {t0, 10}}, synced(map[string]FileState{"a.flac": {t0, 10}}), true)
	eq(t, "download", p.Download, []string{"a.flac"})
	eq(t, "deleteRemote", p.DeleteRemote, nil)
}

func TestDeletedOnPiIsDeletedOnPCInMergeAndPull(t *testing.T) {
	manifest := synced(map[string]FileState{"a.flac": {t0, 10}})
	for _, mode := range []SyncMode{ModeMerge, ModePull} {
		p := planSync(mode, FileStates{"a.flac": {t0, 10}}, FileStates{}, manifest, true)
		eq(t, string(mode)+" deleteLocal", p.DeleteLocal, []string{"a.flac"})
	}
}

func TestDeletionNeverDiscardsEditsMadeOnTheOtherSide(t *testing.T) {
	manifest := synced(map[string]FileState{"a.flac": {t0, 10}})
	// Deleted on the PC, but retagged on the Pi since the last sync: bring it back instead.
	p := planSync(ModeMerge, FileStates{}, FileStates{"a.flac": {t0 + 100, 12}}, manifest, true)
	eq(t, "download", p.Download, []string{"a.flac"})
	eq(t, "deleteRemote", p.DeleteRemote, nil)
	// Deleted on the Pi, but edited on the PC since the last sync.
	p = planSync(ModeMerge, FileStates{"a.flac": {t0 + 100, 12}}, FileStates{}, manifest, true)
	eq(t, "upload", p.Upload, []string{"a.flac"})
	eq(t, "deleteLocal", p.DeleteLocal, nil)
}

func TestOneSidedEditIsNotAConflict(t *testing.T) {
	manifest := synced(map[string]FileState{"list.m3u": {t0, 100}, "a.flac": {t0, 10}})
	local := FileStates{"list.m3u": {t0 + 60, 120}, "a.flac": {t0, 10}}
	remote := FileStates{"list.m3u": {t0, 100}, "a.flac": {t0 + 60, 11}}
	p := planSync(ModeMerge, local, remote, manifest, true)
	eq(t, "upload", p.Upload, []string{"list.m3u"})
	eq(t, "download", p.Download, []string{"a.flac"})
	if len(p.Conflicts) != 0 {
		t.Errorf("conflicts = %v, want none", p.Conflicts)
	}
}

func TestEditedOnBothSidesIsAConflict(t *testing.T) {
	manifest := synced(map[string]FileState{"a.flac": {t0, 10}})
	p := planSync(ModeMerge, FileStates{"a.flac": {t0 + 60, 11}}, FileStates{"a.flac": {t0 + 90, 12}}, manifest, true)
	if len(p.Conflicts) != 1 || p.Conflicts[0].File != "a.flac" {
		t.Errorf("conflicts = %v, want [a.flac]", p.Conflicts)
	}
}

func TestUnchangedOutOfSyncTimestampsAreLeftAlone(t *testing.T) {
	manifest := map[string]ManifestEntry{"a.flac": {t0 + 500, 10, t0, 10}}
	p := planSync(ModeMerge, FileStates{"a.flac": {t0 + 500, 10}}, FileStates{"a.flac": {t0, 10}}, manifest, true)
	if len(p.Conflicts)+len(p.Upload)+len(p.Download) != 0 {
		t.Errorf("plan = %+v, want nothing", p)
	}
}

func TestMoveOnPCBecomesRenameOnPi(t *testing.T) {
	manifest := synced(map[string]FileState{"Old/a.flac": {t0, 10}})
	p := planSync(ModeMerge, FileStates{"New/a.flac": {t0, 10}}, FileStates{"Old/a.flac": {t0, 10}}, manifest, true)
	if !reflect.DeepEqual(p.RenameRemote, []Rename{{"Old/a.flac", "New/a.flac"}}) {
		t.Errorf("renameRemote = %v", p.RenameRemote)
	}
	eq(t, "upload", p.Upload, nil)
	eq(t, "deleteRemote", p.DeleteRemote, nil)
}

func TestMoveOnPiBecomesRenameOnPCUnlessDisabled(t *testing.T) {
	manifest := synced(map[string]FileState{"Old/a.flac": {t0, 10}})
	local, remote := FileStates{"Old/a.flac": {t0, 10}}, FileStates{"New/a.flac": {t0, 10}}
	p := planSync(ModeMerge, local, remote, manifest, true)
	if !reflect.DeepEqual(p.RenameLocal, []Rename{{"Old/a.flac", "New/a.flac"}}) {
		t.Errorf("renameLocal = %v", p.RenameLocal)
	}
	p = planSync(ModeMerge, local, remote, manifest, false)
	if len(p.RenameLocal) != 0 {
		t.Errorf("renameLocal = %v, want none", p.RenameLocal)
	}
	eq(t, "download", p.Download, []string{"New/a.flac"})
	eq(t, "deleteLocal", p.DeleteLocal, []string{"Old/a.flac"})
}

func TestAmbiguousMovesAreNotRenames(t *testing.T) {
	manifest := synced(map[string]FileState{"a.flac": {t0, 10}, "b.flac": {t0, 10}})
	p := planSync(ModeMerge, FileStates{"c.flac": {t0, 10}}, FileStates{"a.flac": {t0, 10}, "b.flac": {t0, 10}}, manifest, true)
	if len(p.RenameRemote) != 0 {
		t.Errorf("renameRemote = %v, want none", p.RenameRemote)
	}
	eq(t, "upload", p.Upload, []string{"c.flac"})
	eq(t, "deleteRemote", p.DeleteRemote, []string{"a.flac", "b.flac"})
}

func TestManifestLeavesOutUnresolvedConflicts(t *testing.T) {
	previous := synced(map[string]FileState{"a.flac": {t0, 10}, "b.flac": {t0, 10}})
	local := FileStates{"a.flac": {t0 + 60, 11}, "b.flac": {t0, 10}, "c.flac": {t0, 5}}
	remote := FileStates{"a.flac": {t0 + 90, 12}, "b.flac": {t0, 10}, "c.flac": {t0, 5}}
	got := buildManifest(local, remote, previous, map[string]bool{})
	var keys []string
	for k := range got {
		keys = append(keys, k)
	}
	eq(t, "manifest keys", keys, []string{"b.flac", "c.flac"})
}

func TestIgnoredNames(t *testing.T) {
	for _, n := range []string{".trash", ".nomedia", "song.flac.tmp", "SONG.FLAC.TMP"} {
		if !isIgnoredName(n) {
			t.Errorf("%q should be ignored", n)
		}
	}
	if isIgnoredName("song.flac") {
		t.Error("song.flac should not be ignored")
	}
}

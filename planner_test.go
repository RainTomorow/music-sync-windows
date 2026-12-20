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
	p := planSync(ModeMerge, FileStates{"a.flac": {t0, 10}}, FileStates{"b.flac": {t0, 20}}, nil, true, false)
	eq(t, "upload", p.Upload, []string{"a.flac"})
	eq(t, "download", p.Download, []string{"b.flac"})
	eq(t, "deleteRemote", p.DeleteRemote, nil)
	eq(t, "deleteLocal", p.DeleteLocal, nil)
}

func TestDeletedOnPCIsDeletedOnPiInMergeAndPush(t *testing.T) {
	manifest := synced(map[string]FileState{"a.flac": {t0, 10}})
	for _, mode := range []SyncMode{ModeMerge, ModePush} {
		p := planSync(mode, FileStates{}, FileStates{"a.flac": {t0, 10}}, manifest, true, false)
		eq(t, string(mode)+" deleteRemote", p.DeleteRemote, []string{"a.flac"})
		eq(t, string(mode)+" download", p.Download, nil)
	}
}

func TestPullRestoresFileDeletedOnPC(t *testing.T) {
	p := planSync(ModePull, FileStates{}, FileStates{"a.flac": {t0, 10}}, synced(map[string]FileState{"a.flac": {t0, 10}}), true, false)
	eq(t, "download", p.Download, []string{"a.flac"})
	eq(t, "deleteRemote", p.DeleteRemote, nil)
}

func TestDeletedOnPiIsDeletedOnPCInMergeAndPull(t *testing.T) {
	manifest := synced(map[string]FileState{"a.flac": {t0, 10}})
	for _, mode := range []SyncMode{ModeMerge, ModePull} {
		p := planSync(mode, FileStates{"a.flac": {t0, 10}}, FileStates{}, manifest, true, false)
		eq(t, string(mode)+" deleteLocal", p.DeleteLocal, []string{"a.flac"})
	}
}

func TestDeletedHereEditedThereAsksUnlessAutoMergeNewer(t *testing.T) {
	manifest := synced(map[string]FileState{"a.flac": {t0, 10}})
	retaggedOnPi := FileStates{"a.flac": {t0 + 100, 12}}
	// Deleted on the PC, retagged on the Pi since the last sync: asked (delete vs restore) ...
	p := planSync(ModeMerge, FileStates{}, retaggedOnPi, manifest, true, false)
	eq(t, "ask deleteRemote", p.DeleteRemote, []string{"a.flac"})
	eq(t, "ask download", p.Download, nil)
	// ... or, with auto-merge newer, the edited copy is brought back without asking.
	p = planSync(ModeMerge, FileStates{}, retaggedOnPi, manifest, true, true)
	eq(t, "auto download", p.Download, []string{"a.flac"})
	eq(t, "auto deleteRemote", p.DeleteRemote, nil)
	// Same the other way: deleted on the Pi, edited on the PC.
	editedOnPC := FileStates{"a.flac": {t0 + 100, 12}}
	p = planSync(ModeMerge, editedOnPC, FileStates{}, manifest, true, false)
	eq(t, "ask deleteLocal", p.DeleteLocal, []string{"a.flac"})
	p = planSync(ModeMerge, editedOnPC, FileStates{}, manifest, true, true)
	eq(t, "auto upload", p.Upload, []string{"a.flac"})
	eq(t, "auto deleteLocal", p.DeleteLocal, nil)
}

func TestMergeAsksAboutEveryDifferenceUnlessAutoMergeNewer(t *testing.T) {
	manifest := synced(map[string]FileState{"list.m3u": {t0, 100}, "a.flac": {t0, 10}})
	local := FileStates{"list.m3u": {t0 + 60, 120}, "a.flac": {t0, 10}}
	remote := FileStates{"list.m3u": {t0, 100}, "a.flac": {t0 + 60, 11}}
	ask := planSync(ModeMerge, local, remote, manifest, true, false)
	var files []string
	for _, c := range ask.Conflicts {
		files = append(files, c.File)
	}
	eq(t, "conflicts", files, []string{"list.m3u", "a.flac"})
	eq(t, "ask upload", ask.Upload, nil)
	eq(t, "ask download", ask.Download, nil)

	auto := planSync(ModeMerge, local, remote, manifest, true, true)
	eq(t, "auto upload", auto.Upload, []string{"list.m3u"})
	eq(t, "auto download", auto.Download, []string{"a.flac"})
	if len(auto.Conflicts) != 0 {
		t.Errorf("auto conflicts = %v, want none", auto.Conflicts)
	}
}

func TestAutoMergeNewerStillAsksWhenTimesAreEqual(t *testing.T) {
	p := planSync(ModeMerge, FileStates{"a.flac": {t0, 10}}, FileStates{"a.flac": {t0 + 1, 12}}, nil, true, true)
	if len(p.Conflicts) != 1 || p.Conflicts[0].File != "a.flac" {
		t.Errorf("conflicts = %v, want [a.flac]", p.Conflicts)
	}
}

func TestPushMakesThePiAnExactCopy(t *testing.T) {
	// A full overwrite: every PC file is uploaded (newer Pi copies and identical ones too) and
	// Pi-only files are removed, even with no manifest at all.
	local := FileStates{"a.flac": {t0, 10}, "same.flac": {t0, 5}, "new.flac": {t0, 7}}
	remote := FileStates{"a.flac": {t0 + 500, 11}, "same.flac": {t0, 5}, "piOnly.flac": {t0, 9}}
	p := planSync(ModePush, local, remote, nil, true, false)
	eq(t, "upload", p.Upload, []string{"a.flac", "same.flac", "new.flac"})
	eq(t, "deleteRemote", p.DeleteRemote, []string{"piOnly.flac"})
	eq(t, "download", p.Download, nil)
	eq(t, "deleteLocal", p.DeleteLocal, nil)
	if len(p.Conflicts) != 0 {
		t.Errorf("conflicts = %v, want none", p.Conflicts)
	}
}

func TestPullMakesThePCAnExactCopy(t *testing.T) {
	local := FileStates{"a.flac": {t0 + 500, 11}, "same.flac": {t0, 5}, "pcOnly.flac": {t0, 9}}
	remote := FileStates{"a.flac": {t0, 10}, "same.flac": {t0, 5}, "new.flac": {t0, 7}}
	p := planSync(ModePull, local, remote, nil, true, false)
	eq(t, "download", p.Download, []string{"a.flac", "same.flac", "new.flac"})
	eq(t, "deleteLocal", p.DeleteLocal, []string{"pcOnly.flac"})
	eq(t, "upload", p.Upload, nil)
	eq(t, "deleteRemote", p.DeleteRemote, nil)
}

func TestPushOverwritesFilesRecordedAsInSyncAndMovedFiles(t *testing.T) {
	manifest := synced(map[string]FileState{"a.flac": {t0, 10}, "Old/b.flac": {t0, 20}})
	local := FileStates{"a.flac": {t0, 10}, "New/b.flac": {t0, 20}}
	remote := FileStates{"a.flac": {t0, 10}, "Old/b.flac": {t0, 20}}
	push := planSync(ModePush, local, remote, manifest, true, false)
	eq(t, "push upload", push.Upload, []string{"a.flac", "New/b.flac"})
	eq(t, "push deleteRemote", push.DeleteRemote, []string{"Old/b.flac"})
	if len(push.RenameRemote) != 0 {
		t.Errorf("push renameRemote = %v, want none", push.RenameRemote)
	}
	pull := planSync(ModePull, local, remote, manifest, true, false)
	eq(t, "pull download", pull.Download, []string{"a.flac", "Old/b.flac"})
	eq(t, "pull deleteLocal", pull.DeleteLocal, []string{"New/b.flac"})
	if len(pull.RenameLocal) != 0 {
		t.Errorf("pull renameLocal = %v, want none", pull.RenameLocal)
	}
}

func TestEditedOnBothSidesIsAConflict(t *testing.T) {
	manifest := synced(map[string]FileState{"a.flac": {t0, 10}})
	p := planSync(ModeMerge, FileStates{"a.flac": {t0 + 60, 11}}, FileStates{"a.flac": {t0 + 90, 12}}, manifest, true, false)
	if len(p.Conflicts) != 1 || p.Conflicts[0].File != "a.flac" {
		t.Errorf("conflicts = %v, want [a.flac]", p.Conflicts)
	}
}

func TestUnchangedOutOfSyncTimestampsAreLeftAlone(t *testing.T) {
	manifest := map[string]ManifestEntry{"a.flac": {t0 + 500, 10, t0, 10}}
	p := planSync(ModeMerge, FileStates{"a.flac": {t0 + 500, 10}}, FileStates{"a.flac": {t0, 10}}, manifest, true, false)
	if len(p.Conflicts)+len(p.Upload)+len(p.Download) != 0 {
		t.Errorf("plan = %+v, want nothing", p)
	}
}

func TestMoveOnPCBecomesRenameOnPi(t *testing.T) {
	manifest := synced(map[string]FileState{"Old/a.flac": {t0, 10}})
	p := planSync(ModeMerge, FileStates{"New/a.flac": {t0, 10}}, FileStates{"Old/a.flac": {t0, 10}}, manifest, true, false)
	if !reflect.DeepEqual(p.RenameRemote, []Rename{{"Old/a.flac", "New/a.flac"}}) {
		t.Errorf("renameRemote = %v", p.RenameRemote)
	}
	eq(t, "upload", p.Upload, nil)
	eq(t, "deleteRemote", p.DeleteRemote, nil)
}

func TestMoveOnPiBecomesRenameOnPCUnlessDisabled(t *testing.T) {
	manifest := synced(map[string]FileState{"Old/a.flac": {t0, 10}})
	local, remote := FileStates{"Old/a.flac": {t0, 10}}, FileStates{"New/a.flac": {t0, 10}}
	p := planSync(ModeMerge, local, remote, manifest, true, false)
	if !reflect.DeepEqual(p.RenameLocal, []Rename{{"Old/a.flac", "New/a.flac"}}) {
		t.Errorf("renameLocal = %v", p.RenameLocal)
	}
	p = planSync(ModeMerge, local, remote, manifest, false, false)
	if len(p.RenameLocal) != 0 {
		t.Errorf("renameLocal = %v, want none", p.RenameLocal)
	}
	eq(t, "download", p.Download, []string{"New/a.flac"})
	eq(t, "deleteLocal", p.DeleteLocal, []string{"Old/a.flac"})
}

func TestAmbiguousMovesAreNotRenames(t *testing.T) {
	manifest := synced(map[string]FileState{"a.flac": {t0, 10}, "b.flac": {t0, 10}})
	p := planSync(ModeMerge, FileStates{"c.flac": {t0, 10}}, FileStates{"a.flac": {t0, 10}, "b.flac": {t0, 10}}, manifest, true, false)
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

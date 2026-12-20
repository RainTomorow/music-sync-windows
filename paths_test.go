package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestCanonicalizeLocalUsesPiSpellingForCaseOnlyDifferences(t *testing.T) {
	local := FileStates{"Rock/Song.flac": {t0, 10}, "Jazz/x.flac": {t0, 5}}
	remote := FileStates{"Rock/song.flac": {t0, 10}}
	got, actual := canonicalizeLocal(local, remote)
	if _, ok := got["Rock/song.flac"]; !ok {
		t.Fatalf("keys = %v, want Rock/song.flac", got)
	}
	if actual["Rock/song.flac"] != "Rock/Song.flac" {
		t.Errorf("real path = %q, want Rock/Song.flac", actual["Rock/song.flac"])
	}
	if _, ok := got["Jazz/x.flac"]; !ok {
		t.Errorf("unrelated file lost: %v", got)
	}
	// So the planner sees one identical file, not an upload plus a download.
	p := planSync(ModeMerge, got, remote, nil, true, false)
	if len(p.Download) != 0 || !reflect.DeepEqual(p.Upload, []string{"Jazz/x.flac"}) {
		t.Errorf("plan upload=%v download=%v, want only Jazz/x.flac uploaded", p.Upload, p.Download)
	}
}

func TestWindowsInvalidNames(t *testing.T) {
	bad := []string{"Rock/a:b.flac", "Rock/what?.mp3", "Rock/ends.with.dot.", "Rock/trailing space ", "CON.flac", "Rock/lpt1.mp3", "a/\x01.flac"}
	for _, p := range bad {
		if windowsInvalidReason(p) == "" {
			t.Errorf("%q should be invalid on Windows", p)
		}
	}
	good := []string{"Rock/0EC10A.B.C.flac", "Rock/AB-CD - Road to Nowhere.flac", "Electronic/ＮＩＧＨＴＷＡＶＥ.mp3", "Rock/console.flac", "Rock/com10.flac"}
	for _, p := range good {
		if r := windowsInvalidReason(p); r != "" {
			t.Errorf("%q flagged invalid: %s", p, r)
		}
	}
}

func TestFilterRemoteDropsCaseCollisionsAndInvalidNames(t *testing.T) {
	remote := FileStates{"Rock/A.flac": {t0, 1}, "Rock/a.flac": {t0, 2}, "Rock/b:c.flac": {t0, 3}, "Rock/ok.flac": {t0, 4}}
	got, skipped := filterRemote(remote)
	if len(got) != 2 || len(skipped) != 2 {
		t.Errorf("kept %v, skipped %v", got, skipped)
	}
	if _, ok := got["Rock/ok.flac"]; !ok {
		t.Errorf("ok.flac dropped: %v", got)
	}
}

func TestNormalizePlaylist(t *testing.T) {
	known := map[string]string{}
	for _, k := range []string{"Rock/Delia.flac", "Jazz/Silver Lake.flac", "Electronic/ＮＩＧＨＴＷＡＶＥ.mp3"} {
		known[foldKey(k)] = k
	}
	in := "\ufeff#EXTM3U\r\n" +
		"#EXTINF:423,Owen Marsh - Delia\r\n" +
		"Music/Rock/Delia.flac\r\n" + // SD-card style
		`D:\Music\Jazz\Silver Lake.flac` + "\r\n" + // absolute Windows path
		"/storage/1234-ABCD/Music/Electronic/ＮＩＧＨＴＷＡＶＥ.mp3\r\n" + // phone path
		"rock/delia.FLAC\r\n" + // case differs
		`Other\missing.flac` + "\r\n"
	want := "#EXTM3U\n" +
		"#EXTINF:423,Owen Marsh - Delia\n" +
		"Rock/Delia.flac\n" +
		"Jazz/Silver Lake.flac\n" +
		"Electronic/ＮＩＧＨＴＷＡＶＥ.mp3\n" +
		"Rock/Delia.flac\n" +
		"Other/missing.flac\n"
	if got := normalizePlaylist(in, `D:\Music`, known); got != want {
		t.Errorf("normalizePlaylist:\n got %q\nwant %q", got, want)
	}
}

func TestManifestRoundTrip(t *testing.T) {
	file := filepath.Join(t.TempDir(), "m.tsv")
	in := map[string]ManifestEntry{"Rock/a.flac": {1, 2, 3, 4}, "Jazz/ＮＩＧ b.flac": {5, 6, 7, 8}}
	if err := saveManifest(file, in); err != nil {
		t.Fatal(err)
	}
	if got := loadManifest(file); !reflect.DeepEqual(got, in) {
		t.Errorf("round trip = %v, want %v", got, in)
	}
	if got := loadManifest(filepath.Join(t.TempDir(), "missing.tsv")); len(got) != 0 {
		t.Errorf("missing manifest = %v, want empty", got)
	}
	_ = os.Remove(file)
}

func TestConfigValidation(t *testing.T) {
	cfg := defaultConfig()
	cfg.LocalDir = `D:\Music`
	cfg.IgnoreFolders = []string{` SD Playlists\ `, ""}
	cfg.RemoteDir = `Music/`
	cfg.normalize()
	if err := cfg.validate(); err != nil {
		t.Fatalf("valid config rejected: %v", err)
	}
	if !reflect.DeepEqual(cfg.IgnoreFolders, []string{"SD Playlists"}) || cfg.RemoteDir != "Music" {
		t.Errorf("normalize: ignore=%q remote=%q", cfg.IgnoreFolders, cfg.RemoteDir)
	}
	cfg.LocalDir = "Music"
	if cfg.validate() == nil {
		t.Error("relative music folder should be rejected")
	}
}

func TestSnapshotSendsEmptyListsNotNull(t *testing.T) {
	data, err := json.Marshal((&State{}).snapshot())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"log":[]`) {
		t.Errorf("fresh snapshot = %s, want \"log\":[] (the page reads log.length)", data)
	}
}

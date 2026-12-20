package main

import "testing"

func TestTransferLeftoverNames(t *testing.T) {
	for _, n := range []string{"song.flac.tmp", "SONG.FLAC.TMP", "Playlist.m3u.tmp"} {
		if !isTransferLeftover(n) {
			t.Errorf("%q should count as an unfinished transfer", n)
		}
	}
	// Only "<file>.<ext>.tmp" is ours: a user's own "notes.tmp" or a song is never deleted.
	for _, n := range []string{"notes.tmp", "song.flac", "tmp"} {
		if isTransferLeftover(n) {
			t.Errorf("%q should not count as an unfinished transfer", n)
		}
	}
}

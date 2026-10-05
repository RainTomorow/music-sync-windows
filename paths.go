package main

import (
	"fmt"
	"sort"
	"strings"
)

// Windows-generated files that should never travel to the Pi.
func isWindowsJunk(name string) bool {
	switch strings.ToLower(name) {
	case "desktop.ini", "thumbs.db", "ehthumbs.db":
		return true
	}
	return false
}

var reservedWindowsNames = map[string]bool{"con": true, "prn": true, "aux": true, "nul": true}

// windowsInvalidReason explains why a Pi path can't be stored on NTFS, or returns "".
func windowsInvalidReason(rel string) string {
	for _, part := range strings.Split(rel, "/") {
		if part == "" {
			return "empty path component"
		}
		if strings.ContainsAny(part, `<>:"|?*`) {
			return `name contains one of < > : " | ? *`
		}
		for _, r := range part {
			if r < 32 {
				return "name contains a control character"
			}
		}
		if strings.HasSuffix(part, ".") || strings.HasSuffix(part, " ") {
			return "name ends with a dot or a space"
		}
		base := strings.ToLower(part)
		if i := strings.Index(base, "."); i >= 0 {
			base = base[:i]
		}
		base = strings.TrimRight(base, " ")
		if reservedWindowsNames[base] ||
			(len(base) == 4 && (strings.HasPrefix(base, "com") || strings.HasPrefix(base, "lpt")) && base[3] >= '1' && base[3] <= '9') {
			return "uses a reserved Windows name"
		}
	}
	return ""
}

// filterRemote drops Pi files that can't exist on Windows: invalid names, and paths that differ
// only by letter case (they would overwrite each other on NTFS). Returns human-readable skips.
func filterRemote(remote FileStates) (FileStates, []string) {
	keys := make([]string, 0, len(remote))
	for k := range remote {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make(FileStates, len(remote))
	seen := make(map[string]string, len(remote))
	var skipped []string
	for _, k := range keys {
		if reason := windowsInvalidReason(k); reason != "" {
			skipped = append(skipped, fmt.Sprintf("%s (%s)", k, reason))
			continue
		}
		if first, dup := seen[foldKey(k)]; dup {
			skipped = append(skipped, fmt.Sprintf("%s (differs from %s only by letter case)", k, first))
			continue
		}
		seen[foldKey(k)] = k
		out[k] = remote[k]
	}
	return out, skipped
}

// canonicalizeLocal re-keys PC files under the Pi's spelling when they differ only by case or
// Unicode normalisation, so "Rock/Song.flac" here and "Rock/song.flac" on the Pi are one file
// instead of an upload + a download that overwrite each other. The second result maps each key
// back to the real path on disk.
func canonicalizeLocal(local, remote FileStates) (FileStates, map[string]string) {
	byFold := make(map[string]string, len(remote))
	for p := range remote {
		byFold[foldKey(p)] = p
	}
	out := make(FileStates, len(local))
	actual := make(map[string]string, len(local))
	for p, st := range local {
		key := p
		if _, exact := remote[p]; !exact {
			if rp, ok := byFold[foldKey(p)]; ok {
				key = rp
			}
		}
		out[key] = st
		actual[key] = p
	}
	return out, actual
}

// normalizePlaylist rewrites each track line to a path relative to the music root, which works
// for playlists in the root of both D:\Music and the Pi's Music folder. Handles absolute
// Windows paths, backslashes, SD-card style "Music/Rock/x.flac" and phone paths
// "/storage/XXXX/Music/Rock/x.flac". Unknown lines are kept (with forward slashes).
func normalizePlaylist(content, localRoot string, known map[string]string) string {
	content = strings.TrimPrefix(strings.ReplaceAll(content, "\r\n", "\n"), "\ufeff")
	lines := strings.Split(content, "\n")
	for i, line := range lines {
		lines[i] = normalizePlaylistLine(line, localRoot, known)
	}
	return strings.Join(lines, "\n")
}

func normalizePlaylistLine(line, localRoot string, known map[string]string) string {
	t := strings.TrimSpace(line)
	if t == "" || strings.HasPrefix(t, "#") {
		return t
	}
	p := strings.ReplaceAll(t, `\`, "/")
	root := strings.TrimRight(strings.ReplaceAll(localRoot, `\`, "/"), "/")
	if root != "" && len(p) > len(root)+1 && strings.EqualFold(p[:len(root)+1], root+"/") {
		p = p[len(root)+1:]
	}
	// Longest known suffix wins: "Music/Rock/x.flac" or "/storage/XXXX/Music/Rock/x.flac" -> "Rock/x.flac"
	for cand := p; ; {
		if k, ok := known[foldKey(cand)]; ok {
			return k
		}
		i := strings.Index(cand, "/")
		if i < 0 {
			break
		}
		cand = cand[i+1:]
	}
	return p
}

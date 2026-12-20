package main

// --- CORE SYNC ENGINE ---
// Port of the Android app's SyncEngine.kt for a plain Windows folder.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/pkg/sftp"
)

// Deleted files are moved here (on the Pi and in the PC folder), not erased.
// The Pi's web app already ignores this folder, and both scanners skip dot-folders.
const trashDir = ".trash"

type syncer struct {
	ctx         context.Context
	cfg         Config
	st          *State
	sftp        *sftp.Client
	remoteRoot  string
	localRoot   string
	local       FileStates
	remote      FileStates
	localPath   map[string]string // key -> real path on disk relative to localRoot
	known       map[string]string // foldKey -> key, for resolving playlist lines
	madeDirs    map[string]bool
	transferred map[string]bool
}

func runSync(ctx context.Context, cfg Config, mode SyncMode, st *State) error {
	localRoot := filepath.Clean(cfg.LocalDir)
	if fi, err := os.Stat(localRoot); err != nil || !fi.IsDir() {
		return fmt.Errorf("music folder %q not found (is the drive connected?)", cfg.LocalDir)
	}

	st.setStatus(0, "Connecting to %s...", cfg.Host)
	client, err := dialPi(cfg)
	if err != nil {
		return err
	}
	defer client.Close()
	stopKeepAlive := make(chan struct{})
	defer close(stopKeepAlive)
	go keepAlive(client, stopKeepAlive)

	sc, err := sftp.NewClient(client, sftp.UseConcurrentWrites(true), sftp.MaxConcurrentRequestsPerFile(64))
	if err != nil {
		return fmt.Errorf("starting SFTP on the Pi: %w", err)
	}
	defer sc.Close()

	s := &syncer{
		ctx: ctx, cfg: cfg, st: st, sftp: sc,
		remoteRoot:  cfg.RemoteDir,
		localRoot:   localRoot,
		madeDirs:    map[string]bool{},
		transferred: map[string]bool{},
	}

	// Leftovers from transfers interrupted in an earlier run (app closed, connection lost).
	nowSec := time.Now().Unix()
	if n := s.cleanRemoteLeftovers(s.remoteRoot, nowSec); n > 0 {
		st.logf("Removed %d unfinished transfer(s) left on the Pi by an interrupted sync.", n)
	}
	if n := cleanLocalLeftovers(localRoot, nowSec); n > 0 {
		st.logf("Removed %d unfinished transfer(s) left on this PC by an interrupted sync.", n)
	}

	st.setStatus(0, "Scanning the Pi and %s...", localRoot)
	remote, err := s.scanRemote()
	if err != nil {
		return err
	}
	remote, skipped := filterRemote(remote)
	for _, msg := range skipped {
		st.logf("Skipped (can't be stored on Windows): %s", msg)
	}
	rawLocal, err := s.scanLocal()
	if err != nil {
		return err
	}
	s.remote = remote
	s.local, s.localPath = canonicalizeLocal(rawLocal, remote)
	s.known = make(map[string]string, len(s.local)+len(s.remote))
	for k := range s.local {
		s.known[foldKey(k)] = k
	}
	for k := range s.remote {
		s.known[foldKey(k)] = k
	}
	st.logf("Pi: %d files, PC: %d files", len(s.remote), len(s.local))

	manifestFile := manifestPath(cfg)
	manifest := loadManifest(manifestFile)
	// An unplugged drive or a wrong folder looks exactly like "every file was deleted".
	if len(manifest) > 0 && len(s.local) == 0 {
		return fmt.Errorf("%s looks empty, but %d files were synced before. Stopped so nothing gets deleted on the Pi", localRoot, len(manifest))
	}
	if len(manifest) > 0 && len(s.remote) == 0 {
		return fmt.Errorf("the Pi's %s folder looks empty, but %d files were synced before. Stopped so nothing gets deleted on this PC", cfg.RemoteDir, len(manifest))
	}
	// Push/Pull make the other side an exact copy, so an empty source would wipe it.
	if mode == ModePush && len(s.local) == 0 && len(s.remote) > 0 {
		return fmt.Errorf("%s is empty, so Push would remove everything from the Pi. Stopped. Check the music folder", localRoot)
	}
	if mode == ModePull && len(s.remote) == 0 && len(s.local) > 0 {
		return fmt.Errorf("the Pi's %s folder is empty, so Pull would remove everything from this PC. Stopped", cfg.RemoteDir)
	}
	if len(manifest) == 0 && mode == ModeMerge {
		st.logf("First sync for this folder: nothing will be deleted; this run records the baseline.")
	}

	plan := planSync(mode, s.local, s.remote, manifest, true, cfg.AutoMergeNewer)

	if len(plan.Conflicts) > 0 {
		st.setStatus(-1, "Action required: %d conflicts. Choose which version to keep.", len(plan.Conflicts))
		choices, err := st.askConflicts(ctx, plan.Conflicts)
		if err != nil {
			return err
		}
		for _, c := range plan.Conflicts {
			switch choices[c.File] {
			case "local":
				plan.Upload = append(plan.Upload, c.File)
			case "remote":
				plan.Download = append(plan.Download, c.File)
			}
		}
	}

	var items []DeletionItem
	for _, f := range plan.DeleteRemote {
		r := s.remote[f]
		items = append(items, DeletionItem{ID: "pi:" + f, File: f, OnPi: true, Time: r.Time, Size: r.Size})
	}
	for _, f := range plan.DeleteLocal {
		l := s.local[f]
		items = append(items, DeletionItem{ID: "pc:" + f, File: f, OnPi: false, Time: l.Time, Size: l.Size})
	}
	var deleteOnPi, deleteOnPC []string
	if len(items) > 0 {
		st.setStatus(-1, "Action required: %d deletions to confirm.", len(items))
		approved, err := st.askDeletions(ctx, DeletionRequest{Items: items, KeptAreRestored: mode == ModeMerge})
		if err != nil {
			return err
		}
		for _, it := range items {
			switch {
			case approved[it.ID] && it.OnPi:
				deleteOnPi = append(deleteOnPi, it.File)
			case approved[it.ID]:
				deleteOnPC = append(deleteOnPC, it.File)
			case mode == ModeMerge && it.OnPi: // kept: copy it back to the PC
				plan.Download = append(plan.Download, it.File)
			case mode == ModeMerge:
				plan.Upload = append(plan.Upload, it.File)
			}
		}
	}

	baseline := make(map[string]ManifestEntry, len(manifest))
	for k, v := range manifest {
		baseline[k] = v
	}
	total := len(plan.RenameRemote) + len(plan.RenameLocal) + len(plan.Upload) + len(plan.Download) + len(deleteOnPi) + len(deleteOnPC)
	done := 0
	step := func(label, what string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		st.setStatus(float64(done)/float64(total), "%s (%d/%d): %s", label, done+1, total, what)
		return nil
	}

	// Moves first, then copies, deletions last: an interrupted sync never deletes before it has copied.
	for _, r := range plan.RenameRemote {
		if err := step("Moving on the Pi", r.From+" → "+r.To); err != nil {
			return err
		}
		if err := s.renameRemote(r); err != nil {
			return err
		}
		if m, ok := manifest[r.From]; ok {
			baseline[r.To] = m
		}
		done++
	}
	for _, r := range plan.RenameLocal {
		if err := step("Moving on this PC", r.From+" → "+r.To); err != nil {
			return err
		}
		if err := s.renameLocal(r); err != nil {
			return err
		}
		if m, ok := manifest[r.From]; ok {
			baseline[r.To] = m
		}
		done++
	}
	for _, f := range plan.Upload {
		if err := step("Uploading", f); err != nil {
			return err
		}
		if err := s.upload(f); err != nil {
			return err
		}
		done++
	}
	for _, f := range plan.Download {
		if err := step("Downloading", f); err != nil {
			return err
		}
		if err := s.download(f); err != nil {
			return err
		}
		done++
	}
	for _, f := range deleteOnPi {
		if err := step("Moving to the Pi's trash", f); err != nil {
			return err
		}
		if err := s.trashRemote(f); err != nil {
			return err
		}
		done++
	}
	for _, f := range deleteOnPC {
		if err := step("Moving to this PC's trash", f); err != nil {
			return err
		}
		if err := s.trashLocal(f); err != nil {
			return err
		}
		done++
	}

	if err := saveManifest(manifestFile, buildManifest(s.local, s.remote, baseline, s.transferred)); err != nil {
		return fmt.Errorf("saving the sync record: %w", err)
	}
	if total == 0 {
		st.setStatus(1, "Everything is up to date!")
	} else {
		st.setStatus(1, "Finished! Uploaded: %d, Downloaded: %d, Moved: %d, Deleted on Pi: %d, Deleted on PC: %d",
			len(plan.Upload), len(plan.Download), len(plan.RenameRemote)+len(plan.RenameLocal), len(deleteOnPi), len(deleteOnPC))
	}
	return nil
}

func joinRel(base, name string) string {
	if base == "" {
		return name
	}
	return base + "/" + name
}

func (s *syncer) isIgnoredFolder(rel string) bool {
	for _, f := range s.cfg.IgnoreFolders {
		if foldKey(f) == foldKey(rel) {
			return true
		}
	}
	return false
}

func (s *syncer) scanRemote() (FileStates, error) {
	out := FileStates{}
	var walk func(dir, rel string) error
	walk = func(dir, rel string) error {
		if err := s.ctx.Err(); err != nil {
			return err
		}
		entries, err := s.sftp.ReadDir(dir)
		if err != nil {
			// A partial listing would make MERGE/PUSH re-upload everything: abort instead.
			return fmt.Errorf("failed to list %q on the Pi: %w", dir, err)
		}
		for _, e := range entries {
			name := e.Name()
			if isIgnoredName(name) {
				continue
			}
			childRel := joinRel(rel, name)
			switch {
			case e.IsDir():
				if s.isIgnoredFolder(childRel) {
					continue
				}
				if err := walk(path.Join(dir, name), childRel); err != nil {
					return err
				}
			case e.Mode().IsRegular():
				out[childRel] = FileState{e.ModTime().Unix(), e.Size()}
			}
		}
		return nil
	}
	return out, walk(s.remoteRoot, "")
}

func (s *syncer) scanLocal() (FileStates, error) {
	out := FileStates{}
	err := filepath.WalkDir(s.localRoot, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == s.localRoot {
			return nil
		}
		if err := s.ctx.Err(); err != nil {
			return err
		}
		relOS, err := filepath.Rel(s.localRoot, p)
		if err != nil {
			return err
		}
		rel := filepath.ToSlash(relOS)
		if isIgnoredName(d.Name()) || isWindowsJunk(d.Name()) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			if s.isIgnoredFolder(rel) {
				return fs.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		out[rel] = FileState{info.ModTime().Unix(), info.Size()}
		return nil
	})
	if err != nil && !errors.Is(err, context.Canceled) {
		return nil, fmt.Errorf("scanning %s: %w", s.localRoot, err)
	}
	return out, err
}

func (s *syncer) actualLocal(key string) string {
	if p, ok := s.localPath[key]; ok {
		return p
	}
	return key
}

func (s *syncer) localFile(key string) string {
	return filepath.Join(s.localRoot, filepath.FromSlash(s.actualLocal(key)))
}

func (s *syncer) ensureRemoteParent(p string) error {
	dir := path.Dir(p)
	if s.madeDirs[dir] {
		return nil
	}
	if err := s.sftp.MkdirAll(dir); err != nil {
		return fmt.Errorf("creating %s on the Pi: %w", dir, err)
	}
	s.madeDirs[dir] = true
	return nil
}

// replaceRemote atomically moves a finished upload over the old file.
func (s *syncer) replaceRemote(tmp, final string) error {
	if err := s.sftp.PosixRename(tmp, final); err == nil {
		return nil
	}
	_ = s.sftp.Remove(final)
	if err := s.sftp.Rename(tmp, final); err != nil {
		_ = s.sftp.Remove(tmp)
		return fmt.Errorf("finishing upload of %s: %w", final, err)
	}
	return nil
}

// ctxReader/ctxWriter abort a transfer mid-file when the sync is cancelled.
// Size lets pkg/sftp keep using parallel writes for uploads.
type ctxReader struct {
	ctx  context.Context
	r    io.Reader
	size int64
}

func (c *ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

func (c *ctxReader) Size() int64 { return c.size }

type ctxWriter struct {
	ctx context.Context
	w   io.Writer
}

func (c *ctxWriter) Write(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.w.Write(p)
}

// upload writes to <name>.tmp on the Pi and renames only when complete, so a cut connection
// never leaves a truncated song behind.
func (s *syncer) upload(key string) error {
	remotePath := path.Join(s.remoteRoot, key)
	tmp := remotePath + ".tmp"
	if err := s.ensureRemoteParent(remotePath); err != nil {
		return err
	}

	var src io.Reader
	var size int64
	if isPlaylist(key) {
		data, err := os.ReadFile(s.localFile(key))
		if err != nil {
			return err
		}
		out := normalizePlaylist(string(data), s.localRoot, s.known)
		src, size = strings.NewReader(out), int64(len(out))
	} else {
		fh, err := os.Open(s.localFile(key))
		if err != nil {
			return err
		}
		defer fh.Close()
		fi, err := fh.Stat()
		if err != nil {
			return err
		}
		src, size = fh, fi.Size()
	}

	dst, err := s.sftp.Create(tmp)
	if err != nil {
		return fmt.Errorf("creating %s on the Pi: %w", tmp, err)
	}
	_, err = dst.ReadFrom(&ctxReader{ctx: s.ctx, r: src, size: size})
	if closeErr := dst.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		_ = s.sftp.Remove(tmp)
		if errors.Is(err, context.Canceled) {
			return err
		}
		return fmt.Errorf("uploading %s: %w", key, err)
	}
	// Only a complete copy may replace the old file.
	if fi, err := s.sftp.Stat(tmp); err != nil || fi.Size() != size {
		_ = s.sftp.Remove(tmp)
		got := int64(-1)
		if err == nil {
			got = fi.Size()
		}
		return fmt.Errorf("upload of %s was incomplete (%d of %d bytes); the Pi's copy was left as it was", key, got, size)
	}
	if err := s.replaceRemote(tmp, remotePath); err != nil {
		return err
	}
	mtime := time.Unix(s.local[key].Time, 0)
	if err := s.sftp.Chtimes(remotePath, mtime, mtime); err != nil {
		return fmt.Errorf("setting the date of %s on the Pi: %w", key, err)
	}
	fi, err := s.sftp.Stat(remotePath)
	if err != nil {
		return err
	}
	s.remote[key] = FileState{fi.ModTime().Unix(), fi.Size()}
	s.transferred[key] = true
	return nil
}

// download writes to <name>.tmp next to the target and renames only when complete.
func (s *syncer) download(key string) error {
	remotePath := path.Join(s.remoteRoot, key)
	target := s.localFile(key)
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	tmp := target + ".tmp"

	src, err := s.sftp.Open(remotePath)
	if err != nil {
		return fmt.Errorf("opening %s on the Pi: %w", key, err)
	}
	defer src.Close()
	info, err := src.Stat()
	if err != nil {
		return fmt.Errorf("reading the size of %s on the Pi: %w", key, err)
	}
	expected := info.Size()

	var got int64
	if isPlaylist(key) {
		var data []byte
		if data, err = io.ReadAll(&ctxReader{ctx: s.ctx, r: src}); err == nil {
			got = int64(len(data))
			if got == expected {
				err = os.WriteFile(tmp, []byte(normalizePlaylist(string(data), s.localRoot, s.known)), 0o644)
			}
		}
	} else {
		var dst *os.File
		if dst, err = os.Create(tmp); err == nil {
			got, err = src.WriteTo(&ctxWriter{ctx: s.ctx, w: dst})
			if closeErr := dst.Close(); err == nil {
				err = closeErr
			}
		}
	}
	// Only a complete copy may replace the old file.
	if err == nil && got != expected {
		err = fmt.Errorf("incomplete (%d of %d bytes); this PC's copy was left as it was", got, expected)
	}
	if err != nil {
		_ = os.Remove(tmp)
		if errors.Is(err, context.Canceled) {
			return err
		}
		return fmt.Errorf("downloading %s: %w", key, err)
	}
	if err := os.Rename(tmp, target); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("replacing %s (is it open in a player?): %w", target, err)
	}
	mtime := time.Unix(s.remote[key].Time, 0)
	_ = os.Chtimes(target, mtime, mtime)
	fi, err := os.Stat(target)
	if err != nil {
		return err
	}
	s.local[key] = FileState{fi.ModTime().Unix(), fi.Size()}
	s.localPath[key] = s.actualLocal(key)
	s.transferred[key] = true
	return nil
}

func (s *syncer) trashRemote(key string) error {
	src := path.Join(s.remoteRoot, key)
	dst := path.Join(s.remoteRoot, trashDir, key)
	if err := s.ensureRemoteParent(dst); err != nil {
		return err
	}
	_ = s.sftp.Remove(dst)
	if err := s.sftp.Rename(src, dst); err != nil {
		return fmt.Errorf("moving %s to the Pi's trash: %w", key, err)
	}
	delete(s.remote, key)
	s.pruneRemoteDirs(src)
	return nil
}

func (s *syncer) trashLocal(key string) error {
	rel := s.actualLocal(key)
	src := filepath.Join(s.localRoot, filepath.FromSlash(rel))
	dst := filepath.Join(s.localRoot, trashDir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	_ = os.Remove(dst)
	if err := os.Rename(src, dst); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("moving %s to %s: %w", src, filepath.Join(s.localRoot, trashDir), err)
	}
	delete(s.local, key)
	delete(s.localPath, key)
	s.pruneLocalDirs(src)
	return nil
}

func (s *syncer) renameRemote(r Rename) error {
	from, to := path.Join(s.remoteRoot, r.From), path.Join(s.remoteRoot, r.To)
	if err := s.ensureRemoteParent(to); err == nil {
		if err = s.sftp.PosixRename(from, to); err == nil {
			if st, ok := s.remote[r.From]; ok {
				s.remote[r.To] = st
				delete(s.remote, r.From)
			}
			s.pruneRemoteDirs(from)
			return nil
		}
	}
	// The content now lives at the new path on the PC, so the old Pi copy is safe to trash.
	if err := s.upload(r.To); err != nil {
		return err
	}
	return s.trashRemote(r.From)
}

func (s *syncer) renameLocal(r Rename) error {
	from := s.localFile(r.From)
	to := filepath.Join(s.localRoot, filepath.FromSlash(r.To))
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err == nil {
		if err = os.Rename(from, to); err == nil {
			if st, ok := s.local[r.From]; ok {
				s.local[r.To] = st
				delete(s.local, r.From)
			}
			delete(s.localPath, r.From)
			s.localPath[r.To] = r.To
			s.pruneLocalDirs(from)
			return nil
		}
	}
	// The content now lives at the new path on the Pi, so the old local copy is safe to trash.
	if err := s.download(r.To); err != nil {
		return err
	}
	return s.trashLocal(r.From)
}

// Remove folders left empty by moves/deletions, up to (not including) the music root.
func (s *syncer) pruneRemoteDirs(p string) {
	trash := path.Join(s.remoteRoot, trashDir)
	for dir := path.Dir(p); strings.HasPrefix(dir, s.remoteRoot+"/") && dir != trash; dir = path.Dir(dir) {
		entries, err := s.sftp.ReadDir(dir)
		if err != nil || len(entries) > 0 {
			return
		}
		if s.sftp.RemoveDirectory(dir) != nil {
			return
		}
		delete(s.madeDirs, dir)
	}
}

func (s *syncer) pruneLocalDirs(p string) {
	trash := filepath.Join(s.localRoot, trashDir)
	prefix := s.localRoot + string(filepath.Separator)
	for dir := filepath.Dir(p); strings.HasPrefix(dir, prefix) && dir != trash; dir = filepath.Dir(dir) {
		entries, err := os.ReadDir(dir)
		if err != nil || len(entries) > 0 {
			return
		}
		if os.Remove(dir) != nil {
			return
		}
	}
}

// Every transfer is written to "<name>.tmp" first, checked against the expected size, and only then put in
// place of the real file. A .tmp older than this is left over from an interrupted sync and is deleted.
const staleTmpAgeSec = 15 * 60

// isTransferLeftover matches "<song>.<ext>.tmp", the name a transfer in progress is written to.
func isTransferLeftover(name string) bool {
	l := strings.ToLower(name)
	return strings.HasSuffix(l, ".tmp") && strings.Contains(strings.TrimSuffix(l, ".tmp"), ".")
}

// cleanRemoteLeftovers removes stale .tmp leftovers under dir on the Pi; hidden folders (.trash, ...) are skipped.
func (s *syncer) cleanRemoteLeftovers(dir string, nowSec int64) int {
	entries, err := s.sftp.ReadDir(dir)
	if err != nil {
		return 0
	}
	removed := 0
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		p := path.Join(dir, name)
		switch {
		case e.IsDir():
			removed += s.cleanRemoteLeftovers(p, nowSec)
		case e.Mode().IsRegular() && isTransferLeftover(name) && nowSec-e.ModTime().Unix() > staleTmpAgeSec:
			if s.sftp.Remove(p) == nil {
				removed++
			}
		}
	}
	return removed
}

// cleanLocalLeftovers removes stale .tmp leftovers under dir on this PC; hidden folders are skipped.
func cleanLocalLeftovers(dir string, nowSec int64) int {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	removed := 0
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		p := filepath.Join(dir, name)
		if e.IsDir() {
			removed += cleanLocalLeftovers(p, nowSec)
			continue
		}
		if !e.Type().IsRegular() || !isTransferLeftover(name) {
			continue
		}
		if info, err := e.Info(); err == nil && nowSec-info.ModTime().Unix() > staleTmpAgeSec && os.Remove(p) == nil {
			removed++
		}
	}
	return removed
}

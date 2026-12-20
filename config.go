package main

import (
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// Config is edited in the window and saved to %APPDATA%\MusicSync\config.json.
type Config struct {
	Host          string   `json:"host"`
	Port          int      `json:"port"`
	User          string   `json:"user"`
	KeyFile       string   `json:"keyFile"`
	KnownHosts    string   `json:"knownHosts"`
	RemoteDir     string   `json:"remoteDir"`
	LocalDir      string   `json:"localDir"`
	IgnoreFolders []string `json:"ignoreFolders"`
	// MERGE: let the newer copy win instead of asking (equal times with different content still ask).
	AutoMergeNewer bool `json:"autoMergeNewer"`
}

func appDir() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		dir = "."
	}
	return filepath.Join(dir, "MusicSync")
}

func configPath() string { return filepath.Join(appDir(), "config.json") }

func defaultConfig() Config {
	home, _ := os.UserHomeDir()
	sshDir := filepath.Join(home, ".ssh")
	return Config{
		Host:       "raspberrypi.local",
		Port:       22,
		User:       "pi",
		KeyFile:    filepath.Join(sshDir, "id_ed25519"),
		KnownHosts: filepath.Join(sshDir, "known_hosts"),
		RemoteDir:  "Music",
		LocalDir:   filepath.Join(home, "Music"),
		// PC-only playlists in SD-card format; uploading them would break them for the Pi and phone.
		IgnoreFolders: []string{"SD Playlists"},
	}
}

func loadConfig() Config {
	cfg := defaultConfig()
	if data, err := os.ReadFile(configPath()); err == nil {
		_ = json.Unmarshal(data, &cfg)
	}
	return cfg
}

func saveConfig(cfg Config) error {
	if err := os.MkdirAll(appDir(), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	tmp := configPath() + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, configPath())
}

func (c *Config) normalize() {
	c.Host = strings.TrimSpace(c.Host)
	c.User = strings.TrimSpace(c.User)
	c.KeyFile = strings.TrimSpace(c.KeyFile)
	c.KnownHosts = strings.TrimSpace(c.KnownHosts)
	c.RemoteDir = strings.TrimRight(strings.ReplaceAll(strings.TrimSpace(c.RemoteDir), `\`, "/"), "/")
	c.LocalDir = strings.TrimSpace(c.LocalDir)
	var folders []string
	for _, f := range c.IgnoreFolders {
		f = strings.Trim(strings.ReplaceAll(strings.TrimSpace(f), `\`, "/"), "/")
		if f != "" {
			folders = append(folders, f)
		}
	}
	c.IgnoreFolders = folders
}

func (c Config) validate() error {
	switch {
	case c.LocalDir == "":
		return errors.New("enter your music folder path")
	case !filepath.IsAbs(c.LocalDir):
		return errors.New(`the music folder must be a full path, like D:\Music`)
	case c.Host == "":
		return errors.New("enter the Pi's address")
	case c.Port <= 0 || c.Port > 65535:
		return errors.New("the SSH port must be between 1 and 65535")
	case c.User == "":
		return errors.New("enter the SSH user")
	case c.RemoteDir == "":
		return errors.New("enter the music folder on the Pi")
	}
	return nil
}

// Each PC folder / Pi folder pair keeps its own record of the last sync.
func manifestPath(c Config) string {
	id := strings.ToLower(fmt.Sprintf("%s|%d|%s|%s|%s", c.Host, c.Port, c.User, c.RemoteDir, filepath.Clean(c.LocalDir)))
	sum := sha1.Sum([]byte(id))
	return filepath.Join(appDir(), "manifest_"+hex.EncodeToString(sum[:6])+".tsv")
}

// --- MANIFEST (same TSV layout as the Android app) ---

func loadManifest(file string) map[string]ManifestEntry {
	result := make(map[string]ManifestEntry)
	data, err := os.ReadFile(file)
	if err != nil {
		return result
	}
	for _, line := range strings.Split(string(data), "\n") {
		parts := strings.Split(strings.TrimRight(line, "\r"), "\t")
		if len(parts) != 5 {
			continue
		}
		var n [4]int64
		ok := true
		for i := range n {
			v, err := strconv.ParseInt(parts[i+1], 10, 64)
			if err != nil {
				ok = false
				break
			}
			n[i] = v
		}
		if ok {
			result[parts[0]] = ManifestEntry{n[0], n[1], n[2], n[3]}
		}
	}
	return result
}

func saveManifest(file string, entries map[string]ManifestEntry) error {
	keys := make([]string, 0, len(entries))
	for k := range entries {
		if !strings.ContainsAny(k, "\t\n") {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		e := entries[k]
		fmt.Fprintf(&b, "%s\t%d\t%d\t%d\t%d\n", k, e.LocalTime, e.LocalSize, e.RemoteTime, e.RemoteSize)
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return err
	}
	tmp := file + ".tmp"
	if err := os.WriteFile(tmp, []byte(b.String()), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, file)
}

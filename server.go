package main

import (
	"crypto/rand"
	"crypto/subtle"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

//go:embed web/index.html
var indexHTML []byte

// App holds the current settings and the sync state behind the window.
type App struct {
	mu       sync.Mutex
	cfg      Config
	st       *State
	lastSeen atomic.Int64 // UnixNano of the page's last API call: tells us the window is still open
	byeAt      atomic.Int64 // UnixNano of the page's goodbye beacon (window closing or reloading)
	serverDown atomic.Bool  // the UI server stopped; nothing can reach the app any more
}

func (a *App) touch() { a.lastSeen.Store(time.Now().UnixNano()) }

func (a *App) idle() time.Duration { return time.Since(time.Unix(0, a.lastSeen.Load())) }

func (a *App) config() Config {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.cfg
}

// serve starts the UI backend on a random localhost port and returns the URL to open.
// Every API call must carry the per-launch token, and the Host header must match, so other
// local programs and web pages (DNS rebinding) can't drive the sync.
func (a *App) serve() (string, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	token, host := hex.EncodeToString(buf), ln.Addr().String()

	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(indexHTML)
	})
	mux.HandleFunc("/api/state", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, a.st.snapshot())
	})
	mux.HandleFunc("/api/config", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			writeJSON(w, a.config())
			return
		}
		var cfg Config
		if err := json.NewDecoder(r.Body).Decode(&cfg); err != nil {
			httpError(w, "bad settings: "+err.Error())
			return
		}
		cfg.normalize()
		if err := cfg.validate(); err != nil {
			httpError(w, err.Error())
			return
		}
		if err := saveConfig(cfg); err != nil {
			httpError(w, "can't save settings: "+err.Error())
			return
		}
		a.mu.Lock()
		a.cfg = cfg
		a.mu.Unlock()
		writeJSON(w, cfg)
	})
	mux.HandleFunc("/api/sync", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Mode SyncMode `json:"mode"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httpError(w, "bad request")
			return
		}
		if req.Mode != ModePush && req.Mode != ModePull && req.Mode != ModeMerge {
			httpError(w, "unknown mode")
			return
		}
		cfg := a.config()
		if err := cfg.validate(); err != nil {
			httpError(w, err.Error())
			return
		}
		if err := a.st.start(cfg, req.Mode); err != nil {
			httpError(w, err.Error())
			return
		}
		writeJSON(w, map[string]bool{"ok": true})
	})
	mux.HandleFunc("/api/cancel", func(w http.ResponseWriter, r *http.Request) {
		a.st.cancelSync()
		writeJSON(w, map[string]bool{"ok": true})
	})
	mux.HandleFunc("/api/conflicts", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Choices map[string]string `json:"choices"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httpError(w, "bad request")
			return
		}
		writeJSON(w, map[string]bool{"ok": a.st.resolveConflicts(req.Choices)})
	})
	mux.HandleFunc("/api/deletions", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Approved []string `json:"approved"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httpError(w, "bad request")
			return
		}
		writeJSON(w, map[string]bool{"ok": a.st.resolveDeletions(req.Approved)})
	})
	mux.HandleFunc("/api/browse", func(w http.ResponseWriter, r *http.Request) {
		picked, err := browseFolder(a.config().LocalDir)
		if err != nil {
			a.st.diag("Folder picker failed: %v", err)
			httpError(w, err.Error())
			return
		}
		writeJSON(w, map[string]string{"path": picked})
	})
	mux.HandleFunc("/api/bye", func(w http.ResponseWriter, r *http.Request) {
		a.byeAt.Store(time.Now().UnixNano())
		a.st.diag("Goodbye from the window (closing or reloading)")
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/api/quit", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]bool{"ok": true})
		go func() {
			a.st.cancelAndWait(5 * time.Second)
			os.Exit(0)
		}()
	})

	guarded := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != host {
			a.st.diag("Rejected %s %s: Host %q", r.Method, r.URL.Path, r.Host)
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/api/") {
			got := r.Header.Get("X-Token")
			if got == "" && r.URL.Path == "/api/bye" {
				got = r.URL.Query().Get("t") // navigator.sendBeacon can't set headers
			}
			if subtle.ConstantTimeCompare([]byte(got), []byte(token)) != 1 {
				a.st.diag("Rejected %s %s: missing or wrong token", r.Method, r.URL.Path)
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
			if r.URL.Path != "/api/bye" {
				a.touch()
			}
			if r.URL.Path != "/api/state" && r.URL.Path != "/api/config" && r.Method != http.MethodPost {
				http.Error(w, "use POST", http.StatusMethodNotAllowed)
				return
			}
		}
		mux.ServeHTTP(w, r)
	})
	a.st.diag("UI server listening on %s", host)
	go func() {
		err := http.Serve(ln, guarded)
		a.st.diag("UI server stopped: %v", err)
		a.serverDown.Store(true)
	}()
	return "http://" + host + "/?t=" + token, nil
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(v)
}

func httpError(w http.ResponseWriter, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusBadRequest)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

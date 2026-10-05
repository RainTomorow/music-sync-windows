// Music Sync for Windows: two-way sync between a PC music folder and the Raspberry Pi,
// the desktop counterpart of the Android app. Runs only while its window is open.
package main

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"runtime/debug"
	"time"
)

// version is set by CI (-ldflags "-X main.version=...").
var version = "dev"

func main() {
	if len(os.Args) > 1 && os.Args[1] == "--pick-folder" {
		// Child process that only shows the folder picker (see browseFolder).
		path, err := pickFolderDialog()
		if err != nil {
			os.Exit(2)
		}
		fmt.Print(path)
		return
	}
	// For testing: print the UI address instead of opening a window.
	noWindow := len(os.Args) > 1 && os.Args[1] == "--no-window"

	redirectCrashOutput()
	// An earlier build gave the window its own Edge profile, which Edge signed into the user's
	// Microsoft account. It's no longer used: remove it.
	_ = os.RemoveAll(filepath.Join(appDir(), "window"))

	app := &App{cfg: loadConfig(), st: newState()}
	app.st.diag("Music Sync %s started (pid %d)", version, os.Getpid())
	url, err := app.serve()
	if err != nil {
		app.st.diag("Can't start the UI server: %v", err)
		showError(fmt.Sprintf("Music Sync couldn't start: %v", err))
		os.Exit(1)
	}
	app.touch()
	if noWindow {
		fmt.Println(url)
		app.st.diag("Started with --no-window; UI address printed to stdout")
	} else if err := openWindow(url); err != nil {
		app.st.diag("Edge window failed (%v); opening the default browser", err)
		openBrowser(url)
	} else {
		app.st.diag("Opened the Edge InPrivate app window")
	}
	reason := app.waitUntilClosed()
	app.st.diag("Exiting: %s", reason)
	// Window gone: stop a running sync so it removes its temp files before we exit.
	app.st.cancelAndWait(5 * time.Second)
}

// redirectCrashOutput sends Go's panic/fatal output and net/http errors, normally lost in a
// windowed app, to crash.log.
func redirectCrashOutput() {
	if err := os.MkdirAll(appDir(), 0o755); err != nil {
		return
	}
	f, err := os.OpenFile(filepath.Join(appDir(), "crash.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	_ = debug.SetCrashOutput(f, debug.CrashOptions{})
	log.SetOutput(f)
	os.Stderr = f
}

// waitUntilClosed returns (with the reason) once nobody is looking at the UI any more. Closing
// the window fires a goodbye beacon; if the page doesn't poll again within a few seconds (a reload
// would), it's gone. As a backstop, 3 minutes without any poll while no sync runs also ends the
// app (the page polls every 0.5-2 s; minimised windows are throttled but still poll).
func (a *App) waitUntilClosed() string {
	for range time.Tick(time.Second) {
		if a.serverDown.Load() {
			return "the UI server stopped (see the line above)"
		}
		if bye := a.byeAt.Load(); bye != 0 && a.lastSeen.Load() <= bye && time.Since(time.Unix(0, bye)) > 4*time.Second {
			return "the window was closed"
		}
		if !a.st.isSyncing() && a.idle() > 3*time.Minute {
			return "no contact from the window for 3 minutes"
		}
	}
	return ""
}

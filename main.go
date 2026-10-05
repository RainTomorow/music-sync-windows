// Music Sync for Windows: two-way sync between a PC music folder and the Raspberry Pi,
// the desktop counterpart of the Android app. Runs only while its window is open.
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"time"
)

func main() {
	// An earlier build gave the window its own Edge profile, which Edge signed into the user's
	// Microsoft account. It's no longer used: remove it.
	_ = os.RemoveAll(filepath.Join(appDir(), "window"))

	app := &App{cfg: loadConfig(), st: newState()}
	url, err := app.serve()
	if err != nil {
		showError(fmt.Sprintf("Music Sync couldn't start: %v", err))
		os.Exit(1)
	}
	app.touch()
	if err := openWindow(url); err != nil {
		openBrowser(url) // no Edge: use the default browser
	}
	app.waitUntilClosed()
	// Window gone: stop a running sync so it removes its temp files before we exit.
	app.st.cancelAndWait(5 * time.Second)
}

// waitUntilClosed returns once nobody is looking at the UI any more. Closing the window fires a
// goodbye beacon; if the page doesn't poll again within a few seconds (a reload would), it's gone.
// As a backstop, 3 minutes without any poll while no sync runs also ends the app (the page polls
// every 0.5-2 s; minimised windows are throttled but still poll).
func (a *App) waitUntilClosed() {
	for range time.Tick(time.Second) {
		if bye := a.byeAt.Load(); bye != 0 && a.lastSeen.Load() <= bye && time.Since(time.Unix(0, bye)) > 4*time.Second {
			return
		}
		if !a.st.isSyncing() && a.idle() > 3*time.Minute {
			return
		}
	}
}

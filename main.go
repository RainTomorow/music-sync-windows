// Music Sync for Windows: two-way sync between a PC music folder and the Raspberry Pi,
// the desktop counterpart of the Android app. Runs only while its window is open.
package main

import (
	"fmt"
	"os"
	"time"
)

func main() {
	app := &App{cfg: loadConfig(), st: newState()}
	url, err := app.serve()
	if err != nil {
		showError(fmt.Sprintf("Music Sync couldn't start: %v", err))
		os.Exit(1)
	}
	app.touch()

	windowClosed := make(chan struct{})
	if cmd, err := openWindow(url); err == nil {
		go func() {
			_ = cmd.Wait()
			close(windowClosed)
		}()
	} else {
		// No Edge: use the default browser; the page's Quit button or closing the tab ends the app.
		openBrowser(url)
	}
	app.waitUntilClosed(windowClosed)
	// Window gone: stop a running sync so it removes its temp files before we exit.
	app.st.cancelAndWait(5 * time.Second)
}

// waitUntilClosed returns once nobody is looking at the UI any more: the Edge window process has
// exited and the page stopped polling, or (browser fallback / hidden tab) nothing has polled for
// a few minutes while no sync is running. The page polls every 0.5-2 s while open.
func (a *App) waitUntilClosed(windowClosed <-chan struct{}) {
	closed := false
	for range time.Tick(2 * time.Second) {
		select {
		case <-windowClosed:
			closed = true
		default:
		}
		idle := a.idle()
		if closed && idle > 10*time.Second {
			return
		}
		if !a.st.isSyncing() && idle > 3*time.Minute {
			return
		}
	}
}

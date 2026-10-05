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
	if !openWindow(url) {
		// No WebView2: use the default browser; the page's Quit button ends the app.
		openBrowser(url)
		select {}
	}
	// Window closed: stop a running sync so it removes its temp files before we exit.
	app.st.cancelAndWait(5 * time.Second)
}

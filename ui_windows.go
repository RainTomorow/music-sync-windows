package main

import (
	"os"
	"os/exec"
	"strings"
	"syscall"

	webview2 "github.com/jchv/go-webview2"
	"golang.org/x/sys/windows"
)

// openWindow shows the UI in a native window (WebView2 ships with Windows 11).
// It returns false if WebView2 isn't available, so the caller can fall back to the browser.
func openWindow(url string) bool {
	w := webview2.NewWithOptions(webview2.WebViewOptions{
		AutoFocus: true,
		WindowOptions: webview2.WindowOptions{
			Title:  "Music Sync",
			Width:  1000,
			Height: 780,
			Center: true,
		},
	})
	if w == nil {
		return false
	}
	defer w.Destroy()
	w.Navigate(url)
	w.Run()
	return true
}

func openBrowser(url string) {
	_ = exec.Command("rundll32", "url.dll,FileProtocolHandler", url).Start()
}

const (
	mbIconError    = 0x00000010 // MB_OK | MB_ICONERROR
	createNoWindow = 0x08000000 // CREATE_NO_WINDOW
)

func showError(msg string) {
	text, _ := windows.UTF16PtrFromString(msg)
	title, _ := windows.UTF16PtrFromString("Music Sync")
	_, _ = windows.MessageBox(0, text, title, mbIconError)
}

// browseFolder shows the standard Windows folder picker and returns the chosen path ("" if cancelled).
func browseFolder(start string) (string, error) {
	script := `[Console]::OutputEncoding = [Text.Encoding]::UTF8
Add-Type -AssemblyName System.Windows.Forms
$owner = New-Object System.Windows.Forms.Form -Property @{TopMost = $true}
$d = New-Object System.Windows.Forms.FolderBrowserDialog
$d.Description = 'Choose your music folder'
$d.SelectedPath = $env:MUSICSYNC_START
if ($d.ShowDialog($owner) -eq 'OK') { $d.SelectedPath }`
	cmd := exec.Command("powershell", "-NoProfile", "-NonInteractive", "-STA", "-Command", script)
	cmd.Env = append(os.Environ(), "MUSICSYNC_START="+start)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: createNoWindow}
	out, err := cmd.Output()
	return strings.TrimSpace(string(out)), err
}

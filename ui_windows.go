package main

import (
	"errors"
	"runtime"
	"syscall"
	"unsafe"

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

const (
	swShowNormal        = 1
	mbIconError         = 0x00000010 // MB_OK | MB_ICONERROR
	bifReturnOnlyFSDirs = 0x00000001
	bifNewDialogStyle   = 0x00000040
)

func openBrowser(url string) {
	verb, _ := windows.UTF16PtrFromString("open")
	target, _ := windows.UTF16PtrFromString(url)
	_ = windows.ShellExecute(0, verb, target, nil, nil, swShowNormal)
}

func showError(msg string) {
	text, _ := windows.UTF16PtrFromString(msg)
	title, _ := windows.UTF16PtrFromString("Music Sync")
	_, _ = windows.MessageBox(0, text, title, mbIconError)
}

var (
	shell32                   = windows.NewLazySystemDLL("shell32.dll")
	procSHBrowseForFolderW    = shell32.NewProc("SHBrowseForFolderW")
	procSHGetPathFromIDListW  = shell32.NewProc("SHGetPathFromIDListW")
	ole32                     = windows.NewLazySystemDLL("ole32.dll")
	procCoTaskMemFree         = ole32.NewProc("CoTaskMemFree")
	user32                    = windows.NewLazySystemDLL("user32.dll")
	procGetForegroundWindow   = user32.NewProc("GetForegroundWindow")
	errFolderNotOnFileSystem  = errors.New("that location isn't a regular folder")
)

// BROWSEINFOW
type browseInfo struct {
	Owner       uintptr
	Root        uintptr
	DisplayName *uint16
	Title       *uint16
	Flags       uint32
	Callback    uintptr
	LParam      uintptr
	Image       int32
}

// browseFolder shows the standard Windows folder picker and returns the chosen path ("" if cancelled).
func browseFolder(_ string) (string, error) {
	// The dialog needs COM in single-threaded apartment mode on one fixed OS thread.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := windows.CoInitializeEx(0, windows.COINIT_APARTMENTTHREADED); err == nil || err == syscall.Errno(1) { // S_FALSE: already initialised
		defer windows.CoUninitialize()
	}

	title, _ := windows.UTF16PtrFromString("Choose your music folder")
	display := make([]uint16, windows.MAX_PATH)
	owner, _, _ := procGetForegroundWindow.Call() // our window, so the dialog stays on top of it
	info := browseInfo{
		Owner:       owner,
		DisplayName: &display[0],
		Title:       title,
		Flags:       bifReturnOnlyFSDirs | bifNewDialogStyle,
	}
	pidl, _, _ := procSHBrowseForFolderW.Call(uintptr(unsafe.Pointer(&info)))
	if pidl == 0 {
		return "", nil // cancelled
	}
	defer procCoTaskMemFree.Call(pidl)

	path := make([]uint16, windows.MAX_PATH)
	if ok, _, _ := procSHGetPathFromIDListW.Call(pidl, uintptr(unsafe.Pointer(&path[0]))); ok == 0 {
		return "", errFolderNotOnFileSystem
	}
	return windows.UTF16ToString(path), nil
}

package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// findEdge locates Microsoft Edge, which ships with Windows 10/11.
func findEdge() string {
	for _, env := range []string{"ProgramFiles(x86)", "ProgramFiles", "LocalAppData"} {
		if base := os.Getenv(env); base != "" {
			p := filepath.Join(base, "Microsoft", "Edge", "Application", "msedge.exe")
			if _, err := os.Stat(p); err == nil {
				return p
			}
		}
	}
	if p, err := exec.LookPath("msedge.exe"); err == nil {
		return p
	}
	return ""
}

// openWindow shows the UI as an Edge "app" window (no tabs or address bar). InPrivate keeps Edge
// from signing the window into the user's Microsoft account, syncing it or saving anything.
// (A separate --user-data-dir profile gets signed in automatically, so it's not used.)
// No embedded browser engine or in-memory DLL loading: those trip antivirus heuristics.
func openWindow(url string) error {
	edge := findEdge()
	if edge == "" {
		return errors.New("Microsoft Edge not found")
	}
	cmd := exec.Command(edge, "--inprivate", "--app="+url, "--window-size=1000,820")
	if err := cmd.Start(); err != nil {
		return err
	}
	// Edge hands the window to its already-running instance, so this process says nothing about
	// the window's lifetime; the page's heartbeat does (see waitUntilClosed).
	return cmd.Process.Release()
}

const (
	swShowNormal        = 1
	mbIconError         = 0x00000010 // MB_OK | MB_ICONERROR
	bifReturnOnlyFSDirs = 0x00000001
	bifNewDialogStyle   = 0x00000040
)

// openBrowser is the fallback when Edge is missing: the default browser via ShellExecute.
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
	shell32                  = windows.NewLazySystemDLL("shell32.dll")
	procSHBrowseForFolderW   = shell32.NewProc("SHBrowseForFolderW")
	procSHGetPathFromIDListW = shell32.NewProc("SHGetPathFromIDListW")
	ole32                    = windows.NewLazySystemDLL("ole32.dll")
	procCoTaskMemFree        = ole32.NewProc("CoTaskMemFree")
	user32                   = windows.NewLazySystemDLL("user32.dll")
	procGetForegroundWindow  = user32.NewProc("GetForegroundWindow")
	errFolderNotOnFileSystem = errors.New("that location isn't a regular folder")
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

// browseFolder shows the Windows folder picker in a child copy of this exe ("--pick-folder") and
// returns the chosen path ("" if cancelled). The dialog loads shell extensions (cloud drives,
// archivers, antivirus menus) into whatever process shows it, and a misbehaving one can break that
// process; in the main app that took down the UI server. In a child, the worst case is a failed pick.
func browseFolder(start string) (string, error) {
	self, err := os.Executable()
	if err != nil {
		return "", err
	}
	out, err := exec.Command(self, "--pick-folder", start).Output()
	if err != nil {
		return "", fmt.Errorf("the folder picker exited with an error: %w", err)
	}
	return strings.TrimSpace(string(out)), nil
}

// pickFolderDialog runs in the "--pick-folder" child: the standard Windows folder picker.
func pickFolderDialog() (string, error) {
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

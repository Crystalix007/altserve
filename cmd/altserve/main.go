package main

import (
	"log"
	"os"
	"path/filepath"
	"strings"

	"github.com/michaelkuc6/alt-serve/internal/cli"
	"github.com/michaelkuc6/alt-serve/internal/state"
)

func main() {
	// Launched as a .app bundle from Finder (no CLI args): run the daemon
	// with the status-bar tray instead of printing help and exiting.
	if len(os.Args) == 1 && inAppBundle() {
		redirectAppLogs()
		os.Args = append(os.Args, "serve")
	}
	if err := cli.Execute(); err != nil {
		log.Fatal(err)
	}
}

// inAppBundle reports whether the executable lives inside a macOS .app
// bundle (e.g. /Applications/altserve.app/Contents/MacOS/altserve).
func inAppBundle() bool {
	exe, err := os.Executable()
	if err != nil {
		return false
	}
	return strings.Contains(exe, ".app/Contents/MacOS/")
}

// redirectAppLogs sends stdout/stderr to <stateDir>/logs/app.log: Finder
// launches apps without a console, so the daemon's logging would otherwise
// be lost. log.SetOutput is required as well — the default logger captures
// os.Stderr at init time, so reassigning os.Stderr alone would not help.
func redirectAppLogs() {
	dir, err := state.DefaultDir()
	if err != nil {
		return
	}
	logsDir := filepath.Join(dir, "logs")
	if err := os.MkdirAll(logsDir, 0o755); err != nil {
		return
	}
	f, err := os.OpenFile(filepath.Join(logsDir, "app.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	os.Stderr = f
	os.Stdout = f
	log.SetOutput(f)
}

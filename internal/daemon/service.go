package daemon

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

const (
	launchdLabel    = "com.altserve.daemon"
	systemdUnitName = "altserve.service"
)

// Install writes and enables the OS service unit that runs
// "<binPath> serve --state-dir <stateDir>": a launchd LaunchAgent on macOS,
// a systemd user unit on Linux. It errors on unsupported platforms.
func Install(binPath, stateDir string) error {
	// The unit files interpolate these paths verbatim (XML for launchd, INI
	// for systemd); control characters could inject directives or break the
	// file, so refuse rather than write a malformed unit.
	if err := validateUnitPath("binary path", binPath); err != nil {
		return err
	}
	if err := validateUnitPath("state dir", stateDir); err != nil {
		return err
	}
	switch runtime.GOOS {
	case "darwin":
		return installLaunchd(binPath, stateDir)
	case "linux":
		return installSystemd(binPath, stateDir)
	default:
		return fmt.Errorf("daemon: unsupported platform %q", runtime.GOOS)
	}
}

// Uninstall removes the service unit and stops it. Errors on unsupported
// platforms; best-effort (already-stopped services are not an error).
func Uninstall() error {
	switch runtime.GOOS {
	case "darwin":
		return uninstallLaunchd()
	case "linux":
		return uninstallSystemd()
	default:
		return fmt.Errorf("daemon: unsupported platform %q", runtime.GOOS)
	}
}

// Start ensures the service is running (launchctl bootstrap / systemctl
// --user start). Idempotent: an already-running service is not an error.
func Start() error {
	switch runtime.GOOS {
	case "darwin":
		return bootstrapLaunchd()
	case "linux":
		if err := runCombined("systemctl", "--user", "start", systemdUnitName); err != nil {
			if running, rerr := ServiceRunning(); rerr == nil && running {
				return nil
			}
			return err
		}
		return nil
	default:
		return fmt.Errorf("daemon: unsupported platform %q", runtime.GOOS)
	}
}

// Stop stops the service. Best-effort: an already-stopped service is not an
// error.
func Stop() error {
	switch runtime.GOOS {
	case "darwin":
		out, err := exec.Command("launchctl", "bootout",
			fmt.Sprintf("gui/%d/%s", os.Getuid(), launchdLabel)).CombinedOutput()
		if err != nil && !strings.Contains(string(out), "Could not find service") {
			return fmt.Errorf("daemon: launchctl bootout: %w: %s", err, out)
		}
		return nil
	case "linux":
		out, err := exec.Command("systemctl", "--user", "stop", systemdUnitName).CombinedOutput()
		if err != nil && !strings.Contains(string(out), "not loaded") {
			return fmt.Errorf("daemon: systemctl stop: %w: %s", err, out)
		}
		return nil
	default:
		return fmt.Errorf("daemon: unsupported platform %q", runtime.GOOS)
	}
}

// ServiceRunning reports whether the managed OS service (launchd/systemd) is
// currently active (best effort). It does NOT see foreground `serve`
// processes — use Running for that.
func ServiceRunning() (bool, error) {
	switch runtime.GOOS {
	case "darwin":
		err := exec.Command("launchctl", "print",
			fmt.Sprintf("gui/%d/%s", os.Getuid(), launchdLabel)).Run()
		return err == nil, nil
	case "linux":
		out, err := exec.Command("systemctl", "--user", "is-active", systemdUnitName).CombinedOutput()
		if err != nil {
			return false, nil // inactive units make is-active exit non-zero
		}
		return strings.TrimSpace(string(out)) == "active", nil
	default:
		return false, fmt.Errorf("daemon: unsupported platform %q", runtime.GOOS)
	}
}

// Running reports whether a daemon is running at all: either the managed OS
// service or a foreground process with a live daemon.pid.
func Running(stateDir string) (bool, error) {
	if service, err := ServiceRunning(); err != nil {
		return false, err
	} else if service {
		return true, nil
	}
	return ForegroundPid(stateDir) != 0, nil
}

// ForegroundPid returns the pid of a live foreground daemon as recorded in
// <stateDir>/daemon.pid, or 0 when there is none (no file, stale pid, or
// unsupported platform check).
func ForegroundPid(stateDir string) int {
	data, err := os.ReadFile(filepath.Join(stateDir, "daemon.pid"))
	if err != nil {
		return 0
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 0 {
		return 0
	}
	if !processAlive(pid) {
		return 0
	}
	return pid
}

// --- macOS / launchd ---

func launchdPlistPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "Library", "LaunchAgents", launchdLabel+".plist"), nil
}

func installLaunchd(binPath, stateDir string) error {
	plist, err := launchdPlistPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(plist), 0o755); err != nil {
		return err
	}
	unit := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>%s</string>
	<key>ProgramArguments</key>
	<array>
		<string>%s</string>
		<string>serve</string>
		<string>--state-dir</string>
		<string>%s</string>
	</array>
	<key>RunAtLoad</key>
	<true/>
	<key>KeepAlive</key>
	<true/>
	<key>StandardOutPath</key>
	<string>%s</string>
	<key>StandardErrorPath</key>
	<string>%s</string>
</dict>
</plist>
`, launchdLabel, binPath, stateDir,
		filepath.Join(stateDir, "logs", "daemon.log"),
		filepath.Join(stateDir, "logs", "daemon.err.log"))
	if err := os.MkdirAll(filepath.Join(stateDir, "logs"), 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(plist, []byte(unit), 0o600); err != nil {
		return err
	}
	return bootstrapLaunchd()
}

func uninstallLaunchd() error {
	_ = Stop()
	plist, err := launchdPlistPath()
	if err != nil {
		return err
	}
	if err := os.Remove(plist); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

func bootstrapLaunchd() error {
	plist, err := launchdPlistPath()
	if err != nil {
		return err
	}
	out, err := exec.Command("launchctl", "bootstrap",
		fmt.Sprintf("gui/%d", os.Getuid()), plist).CombinedOutput()
	if err != nil {
		msg := string(out)
		if strings.Contains(msg, "already bootstrapped") ||
			strings.Contains(msg, "service already loaded") ||
			strings.Contains(msg, "Bootstrap failed: 5") {
			return nil // already running
		}
		return fmt.Errorf("daemon: launchctl bootstrap: %w: %s", err, msg)
	}
	return nil
}

// --- Linux / systemd ---

func systemdUnitPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", "systemd", "user", systemdUnitName), nil
}

func installSystemd(binPath, stateDir string) error {
	unitPath, err := systemdUnitPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(unitPath), 0o755); err != nil {
		return err
	}
	unit := fmt.Sprintf(`[Unit]
Description=altserve daemon
After=network-online.target
Wants=network-online.target

[Service]
ExecStart=%s serve --state-dir %s
Restart=on-failure
RestartSec=3

[Install]
WantedBy=default.target
`, binPath, stateDir)
	if err := os.WriteFile(unitPath, []byte(unit), 0o600); err != nil {
		return err
	}
	if err := runCombined("systemctl", "--user", "daemon-reload"); err != nil {
		return err
	}
	return runCombined("systemctl", "--user", "enable", systemdUnitName)
}

func uninstallSystemd() error {
	out, err := exec.Command("systemctl", "--user", "disable", "--now", systemdUnitName).CombinedOutput()
	if err != nil && !strings.Contains(string(out), "not loaded") {
		return fmt.Errorf("daemon: systemctl disable: %w: %s", err, out)
	}
	unitPath, err := systemdUnitPath()
	if err != nil {
		return err
	}
	if err := os.Remove(unitPath); err != nil && !os.IsNotExist(err) {
		return err
	}
	return runCombined("systemctl", "--user", "daemon-reload")
}

func runCombined(name string, args ...string) error {
	out, err := exec.Command(name, args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("daemon: %s %s: %w: %s", name, strings.Join(args, " "), err, out)
	}
	return nil
}

// validateUnitPath rejects paths with control characters before they are
// interpolated into a launchd plist or systemd unit.
func validateUnitPath(label, p string) error {
	for _, r := range p {
		if r < 0x20 || r == 0x7f {
			return fmt.Errorf("daemon: %s %q contains control characters; refusing to write a service unit", label, p)
		}
	}
	return nil
}

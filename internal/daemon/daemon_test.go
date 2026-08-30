package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// waitForStatus polls for a valid status.json (pid > 0) and returns it.
func waitForStatus(t *testing.T, dir string) Status {
	t.Helper()
	statusPath := filepath.Join(dir, "status.json")
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if data, err := os.ReadFile(statusPath); err == nil {
			var st Status
			if json.Unmarshal(data, &st) == nil && st.Pid > 0 {
				return st
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("status.json not written with a pid within 5s")
	return Status{}
}

func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	return port
}

func TestRunLocalWritesStatusAndStops(t *testing.T) {
	dir := t.TempDir()
	port := freePort(t)
	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() { errCh <- Run(ctx, Options{StateDir: dir, Local: true, Port: port}) }()

	st := waitForStatus(t, dir)
	if st.Mode != "local" {
		t.Errorf("mode = %q, want local", st.Mode)
	}
	if st.Pid != os.Getpid() {
		t.Errorf("pid = %d, want %d", st.Pid, os.Getpid())
	}
	if st.URL != "" {
		t.Errorf("url = %q, want empty in local mode", st.URL)
	}

	resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/healthz", port))
	if err != nil {
		t.Fatalf("GET /healthz: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("healthz status = %d, want 200 (body: %s)", resp.StatusCode, body)
	}

	cancel()
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("Run returned error after cancel: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return within 5s after cancel")
	}
	if _, err := os.Stat(filepath.Join(dir, "daemon.pid")); !os.IsNotExist(err) {
		t.Errorf("daemon.pid still exists after clean exit")
	}
}

func TestRunSingleInstanceLock(t *testing.T) {
	dir := t.TempDir()
	port := freePort(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errCh := make(chan error, 1)
	go func() { errCh <- Run(ctx, Options{StateDir: dir, Local: true, Port: port}) }()
	waitForStatus(t, dir)

	err := Run(context.Background(), Options{StateDir: dir, Local: true, Port: port})
	if err == nil {
		t.Fatal("second Run should fail on the single-instance lock")
	}

	cancel()
	if err := <-errCh; err != nil {
		t.Fatalf("first Run returned error: %v", err)
	}
}

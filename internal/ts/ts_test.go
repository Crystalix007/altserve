package ts

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/michaelkuc6/alt-serve/internal/state"
)

// TestNewCreatesStateDir verifies New provisions the tsnet state directory up
// front, since tsnet requires it to exist before any call.
func TestNewCreatesStateDir(t *testing.T) {
	dir := t.TempDir()
	s := New(state.Config{Hostname: "altserve"}, dir)
	if s == nil {
		t.Fatal("New returned nil")
	}
	if _, err := os.Stat(filepath.Join(dir, "tsnet")); err != nil {
		t.Fatalf("tsnet state dir not created: %v", err)
	}
	if s.Logf == nil {
		t.Fatal("Logf must default to a quiet no-op, not nil")
	}
	if s.UserLogf == nil {
		t.Fatal("UserLogf must default to a logger, not nil (the auth URL goes through it)")
	}
	// No live tailnet: Close must be safe on a never-started server.
	if err := s.Close(); err != nil {
		t.Fatalf("Close on never-started server: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
}

package watcher

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/fsnotify/fsnotify"
)

func TestRestartEvents(t *testing.T) {
	for _, event := range []fsnotify.Op{fsnotify.Remove, fsnotify.Rename, fsnotify.Write, fsnotify.Create} {
		if !isRelevantEvent(fsnotify.Event{Name: "example.rego", Op: event}) {
			t.Errorf("ignored %v", event)
		}
	}
}

func TestReplacementRequestsRestart(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "policy.rego")
	if err := os.WriteFile(path, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	restart := make(chan struct{})
	w, err := OnChange(t.Context(), root, func() { close(restart) })
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = w.Close() }()
	if err := os.Rename(path, path+".previous"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-restart:
	case <-time.After(3 * time.Second):
		t.Fatal("rename left obsolete policy active")
	}
}

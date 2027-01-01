package watcher

import (
	"context"
	"io"
	"io/fs"
	"path/filepath"

	"github.com/fsnotify/fsnotify"
	"github.com/unbasical/kelon/pkg/constants/logging"
)

// OnChange requests a supervised restart. Never combine new policies with old mappings or operands.
func OnChange(ctx context.Context, root string, restart func()) (io.Closer, error) {
	w, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, err
	}
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return w.Add(path)
		}
		return nil
	})
	if err != nil {
		_ = w.Close()
		return nil, err
	}
	go monitor(ctx, w, restart)
	return w, nil
}

// Stop after the first notification so one save cannot request multiple restarts.
func monitor(ctx context.Context, w *fsnotify.Watcher, restart func()) {
	for {
		select {
		case <-ctx.Done():
			return
		case err, ok := <-w.Errors:
			if !ok {
				return
			}
			logging.LogForComponent("watcher").WithError(err).Warn("Watch failed, requesting restart")
			restart()
			return
		case event, ok := <-w.Events:
			if !ok {
				return
			}
			if isRelevantEvent(event) {
				restart()
				return
			}
		}
	}
}

// Atomic saves, deletions and edits all invalidate the loaded revision.
func isRelevantEvent(event fsnotify.Event) bool {
	return event.Op&(fsnotify.Create|fsnotify.Write|fsnotify.Remove|fsnotify.Rename) != 0
}

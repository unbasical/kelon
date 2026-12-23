package watcher

import (
	"github.com/unbasical/kelon/internal/pkg/config"
)

// Implements pkg.watcher.ConfigWatcher by loading local files.
func NewSimple(loader config.ConfigLoader) ConfigWatcher {
	newWatcher := simpleConfigWatcher{
		loader: loader,
	}
	return &newWatcher
}

type simpleConfigWatcher struct {
	loader config.ConfigLoader
}

// See pkg.watcher.ConfigWatcher
func (w *simpleConfigWatcher) Watch(callback func(ChangeType, *config.ExternalConfig, error)) {
	loaded, err := w.loader.Load()
	callback(ChangeAll, loaded, err)
}

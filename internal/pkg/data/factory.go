package data

import (
	"io"

	"github.com/unbasical/kelon/configs"
	"github.com/unbasical/kelon/pkg/constants/logging"
	"github.com/unbasical/kelon/pkg/data"
)

// MakeDatastores instantiates a new datastores instances based on the provided configuration.
// If loggingMode is enabled, a logging variant will be created
func MakeDatastores(config *configs.ExternalConfig, dsLoggingWriter io.Writer, loggingMode bool) map[string]*data.Datastore {
	result := make(map[string]*data.Datastore)
	for alias, conf := range config.Datastores {
		backend, ok := backends[conf.Type]
		if !ok {
			logging.LogForComponent("factory").Fatalf("Unsupported datastore type %q", conf.Type)
		}
		var executor data.DatastoreExecutor
		if loggingMode {
			executor = NewLoggingDatastoreExecutor(dsLoggingWriter)
		} else {
			executor = backend.executor()
		}
		ds := NewDatastore(backend.translator(), executor)
		result[alias] = &ds
	}
	return result
}

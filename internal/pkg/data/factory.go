package data

import (
	"io"

	"github.com/unbasical/kelon/internal/pkg/config"
	"github.com/unbasical/kelon/internal/pkg/constants/logging"
)

// MakeDatastores instantiates a new datastores instances based on the provided configuration.
// If loggingMode is enabled, a logging variant will be created
func MakeDatastores(config *config.ExternalConfig, dsLoggingWriter io.Writer, loggingMode bool) map[string]*Datastore {
	if loggingMode {
		return makeLoggingDatastores(config, dsLoggingWriter)
	}
	return makeExecutingDatastores(config)
}

// makeExecutingDatastores instantiates database type specific datastore backends
func makeExecutingDatastores(config *config.ExternalConfig) map[string]*Datastore {
	result := make(map[string]*Datastore)
	for dsName, ds := range config.Datastores {
		switch ds.Type {
		case TypeMysql, TypePostgres:
			newDs := NewDatastore(NewSQLDatastoreTranslator(), NewSQLDatastoreExecutor())
			logging.LogForComponent("factory").Infof("Init SqlDatastore of type [%s] with alias [%s]", ds.Type, dsName)
			result[dsName] = &newDs
		case TypeMongo:
			newDs := NewDatastore(NewMongoDatastoreTranslator(), NewMongoDatastoreExecuter())
			logging.LogForComponent("factory").Infof("Init MongoDatastore of type [%s] with alias [%s]", ds.Type, dsName)
			result[dsName] = &newDs
		default:
			logging.LogForComponent("factory").Fatalf("Unable to init datastore of type %q! Type is not supported yet!", ds.Type)
		}
	}
	return result
}

// makeLoggingDatastores instantiates database type specific datastore logging backends
func makeLoggingDatastores(config *config.ExternalConfig, dsLoggingWriter io.Writer) map[string]*Datastore {
	result := make(map[string]*Datastore)
	for dsName, ds := range config.Datastores {
		switch ds.Type {
		case TypeMysql, TypePostgres:
			newDs := NewDatastore(NewSQLDatastoreTranslator(), NewLoggingDatastoreExecutor(dsLoggingWriter))
			logging.LogForComponent("factory").Infof("Init DryRun SqlDatastore of type [%s] with alias [%s]", ds.Type, dsName)
			result[dsName] = &newDs
		case TypeMongo:
			newDs := NewDatastore(NewMongoDatastoreTranslator(), NewLoggingDatastoreExecutor(dsLoggingWriter))
			logging.LogForComponent("factory").Infof("Init DryRun MongoDatastore of type [%s] with alias [%s]", ds.Type, dsName)
			result[dsName] = &newDs
		default:
			logging.LogForComponent("factory").Fatalf("Unable to init datastore of type %q! Type is not supported yet!", ds.Type)
		}
	}
	return result
}

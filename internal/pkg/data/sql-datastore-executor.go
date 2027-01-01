package data

import (
	"context"
	"database/sql"
	"strconv"
	"time"

	"github.com/pkg/errors"
	"github.com/unbasical/kelon/configs"
	"github.com/unbasical/kelon/pkg/constants"

	"github.com/unbasical/kelon/pkg/data"

	// Import mysql dirver
	_ "github.com/go-sql-driver/mysql"
	// import postgres driver
	_ "github.com/lib/pq"
)

type sqlDatastoreExecutor struct {
	dbPool         *sql.DB
	readinessQuery string
	appConf        *configs.AppConfig
}

// NewSQLDatastoreExecutor instantiates a new DatastoreExecutor, which can be used for MySQL and PostgreSQL queries.
func NewSQLDatastoreExecutor() data.DatastoreExecutor {
	return &sqlDatastoreExecutor{
		dbPool:  nil,
		appConf: nil,
	}
}

// Configure -- see data.DatastoreExecutor
func (ds *sqlDatastoreExecutor) Configure(appConf *configs.AppConfig, alias string) error {
	// Validate config
	conf, e := extractAndValidateDatastore(appConf, alias)
	if e != nil {
		return errors.Wrap(e, "sqlDatastoreExecutor:")
	}

	// Init database connection pool
	db, err := sql.Open(conf.Type, getConnectionStringForPlatform(conf.Type, conf.Connection))
	if err != nil {
		return errors.Wrap(err, "SqlDatastore: Error while connecting to database")
	}

	// Configure metadata
	metadataError := ds.applyMetadataConfigs(conf, db)
	if metadataError != nil {
		_ = db.Close()
		return errors.Wrap(metadataError, "sqlDatastoreExecutor: Error while configuring metadata")
	}

	// Ping database for 60 seconds every 3 seconds
	err = pingUntilReachable(alias, func() error {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		return db.PingContext(ctx)
	})
	if err != nil {
		_ = db.Close()
		return errors.Wrap(err, "sqlDatastoreExecutor:")
	}

	ds.appConf = appConf
	ds.dbPool = db
	ds.readinessQuery = conf.Metadata["readinessQuery"]
	return nil
}

// applyMetadataConfigs sets optional connections meta configurations
func (ds *sqlDatastoreExecutor) applyMetadataConfigs(conf *configs.Datastore, db *sql.DB) error {
	if conf.Metadata == nil {
		return nil
	}
	// max open connections
	if maxOpenValue, ok := conf.Metadata[constants.MetaMaxOpenConnections]; ok {
		maxOpen, err := strconv.Atoi(maxOpenValue)
		if err != nil {
			return errors.Wrap(err, "sqlDatastoreExecutor: Error while setting maxOpenConnections")
		}
		db.SetMaxOpenConns(maxOpen)
	}
	// max idle connections
	if maxIdleValue, ok := conf.Metadata[constants.MetaMaxIdleConnections]; ok {
		maxIdle, err := strconv.Atoi(maxIdleValue)
		if err != nil {
			return errors.Wrap(err, "sqlDatastoreExecutor: Error while setting maxIdleConnections")
		}
		db.SetMaxIdleConns(maxIdle)
	}
	// max connection lifetime
	if maxLifetimeSecondsValue, ok := conf.Metadata[constants.MetaConnectionMaxLifetimeSeconds]; ok {
		maxLifetimeSeconds, err := strconv.Atoi(maxLifetimeSecondsValue)
		if err != nil {
			return errors.Wrap(err, "sqlDatastoreExecutor: Error while setting connectionMaxLifetimeSeconds")
		}
		db.SetConnMaxLifetime(time.Second * time.Duration(maxLifetimeSeconds))
	}
	return nil
}

// Execute -- see data.DatastoreExecutor
func (ds *sqlDatastoreExecutor) Execute(ctx context.Context, query data.DatastoreQuery) (bool, error) {
	sqlStatement, ok := query.Statement.(string)
	if !ok {
		return false, errors.Errorf("Passed statement was not of type string but of type: %T", query.Statement)
	}

	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	rows, err := ds.dbPool.QueryContext(ctx, sqlStatement, query.Parameters...)
	if err != nil {
		return false, errors.Wrap(err, "execute datastore query")
	}
	defer func() { _ = rows.Close() }()
	allowed := false
	for rows.Next() {
		var count int
		if err := rows.Scan(&count); err != nil {
			return false, errors.Wrap(err, "read datastore count")
		}
		allowed = allowed || count > 0
	}
	if err := rows.Err(); err != nil {
		return false, errors.Wrap(err, "read datastore rows")
	}
	return allowed, rows.Close()
}

func (ds *sqlDatastoreExecutor) Ready(ctx context.Context) error {
	if ds.dbPool == nil {
		return errors.New("uninitialized database pool")
	}
	if ds.readinessQuery == "" {
		return ds.dbPool.PingContext(ctx)
	}
	var result any
	return ds.dbPool.QueryRowContext(ctx, ds.readinessQuery).Scan(&result)
}

func (ds *sqlDatastoreExecutor) Close(_ context.Context) error { return ds.dbPool.Close() }

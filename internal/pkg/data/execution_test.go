package data

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/unbasical/kelon/configs"
	"github.com/unbasical/kelon/pkg/data"
)

type auditDriver struct{}

func (auditDriver) Open(string) (driver.Conn, error) { return auditConn{}, nil }

type auditConn struct{ driver.Conn }

func (auditConn) Close() error { return nil }
func (auditConn) QueryContext(ctx context.Context, _ string, _ []driver.NamedValue) (driver.Rows, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return auditRows{}, nil
}

type auditRows struct{}

func (auditRows) Columns() []string         { return []string{"count"} }
func (auditRows) Close() error              { return nil }
func (auditRows) Next([]driver.Value) error { return errors.New("simulated read failure") }

func TestCursorFailureAndCancellation(t *testing.T) {
	registerDriver()
	db, _ := sql.Open("audit-driver", "")
	defer func() { _ = db.Close() }()
	d := sqlDatastoreExecutor{dbPool: db}
	for _, cancelled := range []bool{false, true} {
		ctx, cancel := context.WithCancel(context.Background())
		if cancelled {
			cancel()
		}
		v, e := d.Execute(ctx, data.DatastoreQuery{Statement: "test"})
		t.Log("cancelled", cancelled, "read failure yielded", v, e)
		if e == nil || v || cancelled && !errors.Is(e, context.Canceled) {
			t.Fail()
		}
		cancel()
	}
}

var registerDriver = sync.OnceFunc(func() { sql.Register("audit-driver", auditDriver{}) })

func TestInvalidPoolMetadata(t *testing.T) {
	ds := &sqlDatastoreExecutor{}
	cfg := &configs.AppConfig{ExternalConfig: configs.ExternalConfig{Datastores: map[string]*configs.Datastore{"db": {Type: "postgres", Connection: map[string]string{"host": "localhost", "port": "5432", "database": "test", "user": "test", "password": "test"}, Metadata: map[string]string{"maxOpenConnections": "bad"}}}}}
	err := ds.Configure(cfg, "db")
	t.Log("Configure err", err, "nil pool", ds.dbPool == nil)
	if err == nil || ds.dbPool != nil {
		t.Fail()
	}
}

func TestFilterDecodeError(t *testing.T) {
	_, err := new(mongoDatastoreExecuter).Execute(t.Context(), data.DatastoreQuery{Statement: map[string]string{"things": "{"}})
	if err == nil {
		t.Fatal("expected filter error")
	}
}

func TestBackendModes(t *testing.T) {
	for kind := range backends {
		cfg := &configs.ExternalConfig{Datastores: map[string]*configs.Datastore{"db": {Type: kind}}}
		for _, validate := range []bool{false, true} {
			stores := MakeDatastores(cfg, nil, validate)
			if stores["db"] == nil || (len(Resources(stores)) == 0) != validate {
				t.Fatalf("invalid backend %s validation=%v", kind, validate)
			}
		}
	}
}

type blockedDriver struct{ entered chan struct{} }
type blockedConn struct {
	auditConn
	entered chan struct{}
}

func (d blockedDriver) Open(string) (driver.Conn, error) { return blockedConn{entered: d.entered}, nil }
func (c blockedConn) QueryContext(ctx context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	if query == "probe" {
		return nil, errors.New("no function privilege")
	}
	if _, ok := ctx.Deadline(); !ok {
		return nil, errors.New("missing deadline")
	}
	c.entered <- struct{}{}
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestCancellationReleasesFullPool(t *testing.T) {
	entered := make(chan struct{}, 5)
	name := fmt.Sprintf("blocking-%p", entered)
	sql.Register(name, blockedDriver{entered})
	db, err := sql.Open(name, "")
	require.NoError(t, err)
	db.SetMaxOpenConns(5)
	d := sqlDatastoreExecutor{dbPool: db, readinessQuery: "probe"}
	defer func() { _ = d.Close(t.Context()) }()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	finished := make(chan error, 5)
	for range 5 {
		go func() {
			_, e := d.Execute(ctx, data.DatastoreQuery{Statement: "slow"})
			finished <- e
		}()
	}
	for range 5 {
		select {
		case <-entered:
		case <-time.After(3 * time.Second):
			t.Fatal("all connections should be busy")
		}
	}
	cancel()
	for range 5 {
		select {
		case e := <-finished:
			require.ErrorIs(t, e, context.Canceled)
		case <-time.After(time.Second):
			t.Fatal("cancelled work still holds a connection")
		}
	}
	require.Zero(t, db.Stats().InUse)
	require.ErrorContains(t, d.Ready(t.Context()), "no function privilege")
}

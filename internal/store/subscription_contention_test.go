package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"modernc.org/sqlite"
)

func TestSaveOutlineUsageConcurrentObservations(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lotsman.db")
	latest, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer latest.Close()
	key := []byte("outline-key")
	observed := time.Unix(1000, 0)
	expiry := observed.Add(24 * time.Hour)

	// Commit the newer reading on another connection just before the older
	// poll issues its first write. A prior SELECT in the older transaction
	// would pin a snapshot which SQLite can no longer upgrade to a writer.
	connector, err := sqlite.NewConnector(path + "?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	beforeWrite := sync.OnceValue(func() error {
		return latest.SaveOutlineUsage(map[string]OutlineUsage{
			"exit": {KeyHash: key, ObservedAt: observed, Exhausted: true, ExpiresAt: expiry},
		})
	})
	older := &Store{db: sql.OpenDB(outlinePollConnector{connector, beforeWrite})}
	defer older.Close()
	if err := older.SaveOutlineUsage(map[string]OutlineUsage{
		"exit": {KeyHash: key, ObservedAt: observed.Add(-time.Minute)},
	}); err != nil {
		t.Fatal(err)
	}
	usage, err := latest.OutlineUsage()
	if err != nil {
		t.Fatal(err)
	}
	if got := usage["exit"]; !got.Exhausted || !got.ExpiresAt.Equal(expiry) {
		t.Fatalf("stored quota = %+v, want the newer exhausted reading expiring at %v", got, expiry)
	}
}

type outlinePollConnector struct {
	driver.Connector
	beforeWrite func() error
}

func (c outlinePollConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.Connector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return outlinePollConn{conn, c.beforeWrite}, nil
}

type outlinePollConn struct {
	driver.Conn
	beforeWrite func() error
}

func (c outlinePollConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	if err := c.beforeWrite(); err != nil {
		return nil, err
	}
	return c.Conn.(driver.ExecerContext).ExecContext(ctx, query, args)
}

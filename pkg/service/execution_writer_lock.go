package service

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"strings"

	"github.com/jmoiron/sqlx"
)

// mysqlLockNameMax is MySQL's limit on the length of a named lock.
const mysqlLockNameMax = 64

const (
	executionWriterLockPrefix = "bbgo.execution-writer."

	// executionWriterLockHashLen is the number of hex digits of the hash of
	// the database and the session that ends the lock name.
	executionWriterLockHashLen = 16
)

// ExecutionWriterLockName is the MySQL named lock that the process writing a
// session's trades and orders through its execution feed holds.
//
// A MySQL named lock belongs to the whole server, not to a database, so the
// name carries a hash of the database and the session: two deployments that
// share a server but not a database, and both name a session binance, must
// not share the lock. The session name is kept in front, cut to fit the 64
// characters MySQL allows, so that the lock can still be recognized; the hash
// tells apart the sessions whose names are cut alike.
func ExecutionWriterLockName(database, sessionName string) string {
	sum := sha256.Sum256([]byte(database + "\x00" + sessionName))
	hash := hex.EncodeToString(sum[:])[:executionWriterLockHashLen]

	session := sessionName
	if room := mysqlLockNameMax - len(executionWriterLockPrefix) - 1 - len(hash); len(session) > room {
		session = session[:room]
	}
	return executionWriterLockPrefix + session + "." + hash
}

type queryRower interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// executionWriterLockName names the session's lock in the database q is
// connected to.
func executionWriterLockName(ctx context.Context, q queryRower, sessionName string) (string, error) {
	var database sql.NullString
	if err := q.QueryRowContext(ctx, "SELECT DATABASE()").Scan(&database); err != nil {
		return "", fmt.Errorf("unable to query the current database: %w", err)
	}
	return ExecutionWriterLockName(database.String, sessionName), nil
}

// ExecutionWriterLock is a held execution writer lock.
type ExecutionWriterLock struct {
	conn *sql.Conn
	name string
}

// Name returns the name of the lock.
func (l *ExecutionWriterLock) Name() string {
	return l.name
}

// Release releases the lock and its connection.
func (l *ExecutionWriterLock) Release(ctx context.Context) error {
	if l == nil {
		return nil
	}

	_, err := l.conn.ExecContext(ctx, "SELECT RELEASE_LOCK(?)", l.name)
	if cerr := l.conn.Close(); err == nil {
		err = cerr
	}
	return err
}

// ExecutionWriterLockHolder is the connection that holds an execution writer
// lock.
type ExecutionWriterLockHolder struct {
	// LockName is the name of the lock.
	LockName string

	// ConnectionID is the MySQL connection that holds the lock, zero when it
	// was released before it could be read.
	ConnectionID int64

	// Host is the host name the holding process gave as its bbgo_host
	// connection attribute (the pod name on Kubernetes). It is empty when
	// performance_schema is off or cannot be read.
	Host string

	// Address is the client address of the holding connection, from the
	// process list. It is empty when the process list does not show it,
	// which needs the PROCESS privilege for another user's connection.
	Address string
}

// String describes the holder by what is known of it.
func (h *ExecutionWriterLockHolder) String() string {
	var parts []string
	if h.Host != "" {
		parts = append(parts, "host "+h.Host)
	}
	if h.Address != "" {
		parts = append(parts, "address "+h.Address)
	}
	if h.ConnectionID != 0 {
		parts = append(parts, fmt.Sprintf("connection %d", h.ConnectionID))
	}
	if len(parts) == 0 {
		return "an unknown connection"
	}
	return strings.Join(parts, ", ")
}

// AcquireExecutionWriterLock takes the session's execution writer lock
// without waiting, on a connection of its own that it keeps: a MySQL named
// lock lives as long as its connection.
//
// When another connection holds the lock it returns a nil lock, the holder
// and no error. When the database is not MySQL, which has no named locks, it
// returns neither.
//
// The lock is advisory: it lets `bbgo sync` warn that it writes what the
// main process already writes.
func AcquireExecutionWriterLock(
	ctx context.Context, db *sqlx.DB, sessionName string,
) (*ExecutionWriterLock, *ExecutionWriterLockHolder, error) {
	if db.DriverName() != "mysql" {
		return nil, nil, nil
	}

	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, nil, err
	}

	name, err := executionWriterLockName(ctx, conn, sessionName)
	if err != nil {
		_ = conn.Close()
		return nil, nil, err
	}

	var got sql.NullInt64
	if err := conn.QueryRowContext(ctx, "SELECT GET_LOCK(?, 0)", name).Scan(&got); err != nil {
		_ = conn.Close()
		return nil, nil, fmt.Errorf("unable to take the lock %s: %w", name, err)
	}

	if got.Valid && got.Int64 == 1 {
		return &ExecutionWriterLock{conn: conn, name: name}, nil, nil
	}

	_ = conn.Close()

	holder, err := lockHolder(ctx, db, name)
	if err != nil {
		return nil, nil, err
	}
	if holder == nil {
		// released in between: still report who was there
		holder = &ExecutionWriterLockHolder{LockName: name}
	}
	return nil, holder, nil
}

// ExecutionWriterLockHeldBy returns the holder of the session's execution
// writer lock, or nil when no process holds it. It is always nil when the
// database is not MySQL.
func ExecutionWriterLockHeldBy(ctx context.Context, db *sqlx.DB, sessionName string) (*ExecutionWriterLockHolder, error) {
	if db.DriverName() != "mysql" {
		return nil, nil
	}

	name, err := executionWriterLockName(ctx, db, sessionName)
	if err != nil {
		return nil, err
	}
	return lockHolder(ctx, db, name)
}

// lockHolder returns the connection that holds the named lock, or nil. The
// host and the address are best effort: a lookup that fails leaves its field
// empty.
func lockHolder(ctx context.Context, db *sqlx.DB, name string) (*ExecutionWriterLockHolder, error) {
	var id sql.NullInt64
	if err := db.QueryRowContext(ctx, "SELECT IS_USED_LOCK(?)", name).Scan(&id); err != nil {
		return nil, err
	}
	if !id.Valid {
		return nil, nil
	}

	holder := &ExecutionWriterLockHolder{LockName: name, ConnectionID: id.Int64}

	var host sql.NullString
	if err := db.QueryRowContext(ctx,
		"SELECT ATTR_VALUE FROM performance_schema.session_connect_attrs WHERE PROCESSLIST_ID = ? AND ATTR_NAME = ?",
		id.Int64, HostConnectionAttribute,
	).Scan(&host); err == nil {
		holder.Host = host.String
	}

	var address sql.NullString
	if err := db.QueryRowContext(ctx,
		"SELECT HOST FROM information_schema.PROCESSLIST WHERE ID = ?", id.Int64,
	).Scan(&address); err == nil {
		holder.Address = address.String
	}

	return holder, nil
}

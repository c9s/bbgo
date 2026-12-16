package service

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"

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

// AcquireExecutionWriterLock takes the session's execution writer lock
// without waiting, on a connection of its own that it keeps: a MySQL named
// lock lives as long as its connection. It returns a nil lock and no error
// when another connection holds the lock, and when the database is not
// MySQL, which has no named locks. The name it returns is the lock's, set
// whenever the database is MySQL.
//
// The lock is advisory: it lets `bbgo sync` warn that it writes what the
// main process already writes.
func AcquireExecutionWriterLock(
	ctx context.Context, db *sqlx.DB, sessionName string,
) (lock *ExecutionWriterLock, name string, err error) {
	if db.DriverName() != "mysql" {
		return nil, "", nil
	}

	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, "", err
	}

	name, err = executionWriterLockName(ctx, conn, sessionName)
	if err != nil {
		_ = conn.Close()
		return nil, "", err
	}

	var got sql.NullInt64
	if err := conn.QueryRowContext(ctx, "SELECT GET_LOCK(?, 0)", name).Scan(&got); err != nil {
		_ = conn.Close()
		return nil, name, fmt.Errorf("unable to take the lock %s: %w", name, err)
	}

	if !got.Valid || got.Int64 != 1 {
		_ = conn.Close()
		return nil, name, nil
	}

	return &ExecutionWriterLock{conn: conn, name: name}, name, nil
}

// ExecutionWriterLockHeld reports whether a process holds the session's
// execution writer lock. It is always false when the database is not MySQL.
func ExecutionWriterLockHeld(ctx context.Context, db *sqlx.DB, sessionName string) (bool, error) {
	if db.DriverName() != "mysql" {
		return false, nil
	}

	name, err := executionWriterLockName(ctx, db, sessionName)
	if err != nil {
		return false, err
	}

	var holder sql.NullInt64
	if err := db.QueryRowContext(ctx, "SELECT IS_USED_LOCK(?)", name).Scan(&holder); err != nil {
		return false, err
	}
	return holder.Valid, nil
}

package service

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/jmoiron/sqlx"
)

// mysqlLockNameMax is MySQL's limit on the length of a named lock.
const mysqlLockNameMax = 64

// ExecutionWriterLockName is the MySQL named lock that the process writing a
// session's trades and orders through its execution feed holds.
func ExecutionWriterLockName(sessionName string) string {
	name := "bbgo.execution-writer." + sessionName
	if len(name) > mysqlLockNameMax {
		name = name[:mysqlLockNameMax]
	}
	return name
}

// ExecutionWriterLock is a held execution writer lock.
type ExecutionWriterLock struct {
	conn *sql.Conn
	name string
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
// MySQL, which has no named locks.
//
// The lock is advisory: it lets `bbgo sync` warn that it writes what the
// main process already writes.
func AcquireExecutionWriterLock(ctx context.Context, db *sqlx.DB, sessionName string) (*ExecutionWriterLock, error) {
	if db.DriverName() != "mysql" {
		return nil, nil
	}

	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, err
	}

	name := ExecutionWriterLockName(sessionName)

	var got sql.NullInt64
	if err := conn.QueryRowContext(ctx, "SELECT GET_LOCK(?, 0)", name).Scan(&got); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("unable to take the lock %s: %w", name, err)
	}

	if !got.Valid || got.Int64 != 1 {
		_ = conn.Close()
		return nil, nil
	}

	return &ExecutionWriterLock{conn: conn, name: name}, nil
}

// ExecutionWriterLockHeld reports whether a process holds the session's
// execution writer lock. It is always false when the database is not MySQL.
func ExecutionWriterLockHeld(ctx context.Context, db *sqlx.DB, sessionName string) (bool, error) {
	if db.DriverName() != "mysql" {
		return false, nil
	}

	var holder sql.NullInt64
	if err := db.QueryRowContext(ctx, "SELECT IS_USED_LOCK(?)", ExecutionWriterLockName(sessionName)).Scan(&holder); err != nil {
		return false, err
	}
	return holder.Valid, nil
}

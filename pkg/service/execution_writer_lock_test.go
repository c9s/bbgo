package service

import (
	"context"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/jmoiron/sqlx"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestExecutionWriterLockName(t *testing.T) {
	name := ExecutionWriterLockName("bbgo", "binance")
	assert.True(t, strings.HasPrefix(name, "bbgo.execution-writer.binance."), name)
	assert.Equal(t, name, ExecutionWriterLockName("bbgo", "binance"), "the name is stable")

	// a MySQL named lock belongs to the server: another database is another lock
	assert.NotEqual(t, name, ExecutionWriterLockName("bbgo_staging", "binance"))
	assert.NotEqual(t, name, ExecutionWriterLockName("bbgo", "max"))

	// the database and the session do not run into each other
	assert.NotEqual(t, ExecutionWriterLockName("ab", "c"), ExecutionWriterLockName("a", "bc"))

	// long session names are cut to fit, and still told apart
	long := strings.Repeat("x", 100)
	assert.Len(t, ExecutionWriterLockName("bbgo", long+"1"), mysqlLockNameMax)
	assert.NotEqual(t, ExecutionWriterLockName("bbgo", long+"1"), ExecutionWriterLockName("bbgo", long+"2"))
}

func TestExecutionWriterLock_MySQL(t *testing.T) {
	ctx := context.Background()
	rawDB, mock, err := sqlmock.New()
	require.NoError(t, err)
	db := sqlx.NewDb(rawDB, "mysql")

	lockName := ExecutionWriterLockName("bbgo", "binance")
	expectDatabase := func() {
		mock.ExpectQuery("SELECT DATABASE").WillReturnRows(sqlmock.NewRows([]string{"d"}).AddRow("bbgo"))
	}

	expectDatabase()
	mock.ExpectQuery("SELECT GET_LOCK").WithArgs(lockName).
		WillReturnRows(sqlmock.NewRows([]string{"l"}).AddRow(1))
	lock, name, err := AcquireExecutionWriterLock(ctx, db, "binance")
	require.NoError(t, err)
	require.NotNil(t, lock)
	assert.Equal(t, lockName, name)
	assert.Equal(t, lockName, lock.Name())

	expectDatabase()
	mock.ExpectQuery("SELECT IS_USED_LOCK").WithArgs(lockName).
		WillReturnRows(sqlmock.NewRows([]string{"l"}).AddRow(42))
	held, err := ExecutionWriterLockHeld(ctx, db, "binance")
	require.NoError(t, err)
	assert.True(t, held)

	mock.ExpectExec("SELECT RELEASE_LOCK").WithArgs(lockName).
		WillReturnResult(sqlmock.NewResult(0, 0))
	require.NoError(t, lock.Release(ctx))

	expectDatabase()
	mock.ExpectQuery("SELECT GET_LOCK").WillReturnRows(sqlmock.NewRows([]string{"l"}).AddRow(0))
	lock, name, err = AcquireExecutionWriterLock(ctx, db, "binance")
	require.NoError(t, err)
	assert.Nil(t, lock, "another process holds the lock")
	assert.Equal(t, lockName, name, "the name of the lock held elsewhere")

	expectDatabase()
	mock.ExpectQuery("SELECT IS_USED_LOCK").WillReturnRows(sqlmock.NewRows([]string{"l"}).AddRow(nil))
	held, err = ExecutionWriterLockHeld(ctx, db, "binance")
	require.NoError(t, err)
	assert.False(t, held)

	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestExecutionWriterLock_SQLite(t *testing.T) {
	store := newTestExecutionStore(t)

	lock, name, err := AcquireExecutionWriterLock(context.Background(), store.DB, "binance")
	require.NoError(t, err)
	assert.Nil(t, lock)
	assert.Empty(t, name)

	held, err := ExecutionWriterLockHeld(context.Background(), store.DB, "binance")
	require.NoError(t, err)
	assert.False(t, held)
}

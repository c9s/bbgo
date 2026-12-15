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
	assert.Equal(t, "bbgo.execution-writer.binance", ExecutionWriterLockName("binance"))
	assert.Len(t, ExecutionWriterLockName(strings.Repeat("x", 100)), mysqlLockNameMax)
}

func TestExecutionWriterLock_MySQL(t *testing.T) {
	ctx := context.Background()
	rawDB, mock, err := sqlmock.New()
	require.NoError(t, err)
	db := sqlx.NewDb(rawDB, "mysql")

	mock.ExpectQuery("SELECT GET_LOCK").WithArgs("bbgo.execution-writer.binance").
		WillReturnRows(sqlmock.NewRows([]string{"l"}).AddRow(1))
	lock, err := AcquireExecutionWriterLock(ctx, db, "binance")
	require.NoError(t, err)
	require.NotNil(t, lock)

	mock.ExpectQuery("SELECT IS_USED_LOCK").WithArgs("bbgo.execution-writer.binance").
		WillReturnRows(sqlmock.NewRows([]string{"l"}).AddRow(42))
	held, err := ExecutionWriterLockHeld(ctx, db, "binance")
	require.NoError(t, err)
	assert.True(t, held)

	mock.ExpectExec("SELECT RELEASE_LOCK").WithArgs("bbgo.execution-writer.binance").
		WillReturnResult(sqlmock.NewResult(0, 0))
	require.NoError(t, lock.Release(ctx))

	mock.ExpectQuery("SELECT GET_LOCK").WillReturnRows(sqlmock.NewRows([]string{"l"}).AddRow(0))
	lock, err = AcquireExecutionWriterLock(ctx, db, "binance")
	require.NoError(t, err)
	assert.Nil(t, lock, "another process holds the lock")

	mock.ExpectQuery("SELECT IS_USED_LOCK").WillReturnRows(sqlmock.NewRows([]string{"l"}).AddRow(nil))
	held, err = ExecutionWriterLockHeld(ctx, db, "binance")
	require.NoError(t, err)
	assert.False(t, held)

	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestExecutionWriterLock_SQLite(t *testing.T) {
	store := newTestExecutionStore(t)

	lock, err := AcquireExecutionWriterLock(context.Background(), store.DB, "binance")
	require.NoError(t, err)
	assert.Nil(t, lock)

	held, err := ExecutionWriterLockHeld(context.Background(), store.DB, "binance")
	require.NoError(t, err)
	assert.False(t, held)
}

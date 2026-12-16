package service

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/go-sql-driver/mysql"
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
	expectHolder := func(id any, host, address *string) {
		mock.ExpectQuery("SELECT IS_USED_LOCK").WithArgs(lockName).
			WillReturnRows(sqlmock.NewRows([]string{"l"}).AddRow(id))
		if id == nil {
			return
		}

		attrs := mock.ExpectQuery("FROM performance_schema.session_connect_attrs").WithArgs(id, HostConnectionAttribute)
		if host != nil {
			attrs.WillReturnRows(sqlmock.NewRows([]string{"v"}).AddRow(*host))
		} else {
			attrs.WillReturnError(errors.New("SELECT command denied"))
		}

		list := mock.ExpectQuery("FROM information_schema.PROCESSLIST").WithArgs(id)
		if address != nil {
			list.WillReturnRows(sqlmock.NewRows([]string{"h"}).AddRow(*address))
		} else {
			list.WillReturnRows(sqlmock.NewRows([]string{"h"}))
		}
	}
	pod, address := "xmaker-binance-7f9c", "10.0.3.7:51234"

	// take the lock
	expectDatabase()
	mock.ExpectQuery("SELECT GET_LOCK").WithArgs(lockName).
		WillReturnRows(sqlmock.NewRows([]string{"l"}).AddRow(1))
	lock, holder, err := AcquireExecutionWriterLock(ctx, db, "binance")
	require.NoError(t, err)
	require.NotNil(t, lock)
	assert.Nil(t, holder)
	assert.Equal(t, lockName, lock.Name())

	// bbgo sync sees who holds it
	expectDatabase()
	expectHolder(int64(42), &pod, &address)
	holder, err = ExecutionWriterLockHeldBy(ctx, db, "binance")
	require.NoError(t, err)
	require.NotNil(t, holder)
	assert.Equal(t, ExecutionWriterLockHolder{LockName: lockName, ConnectionID: 42, Host: pod, Address: address}, *holder)
	assert.Equal(t, "host xmaker-binance-7f9c, address 10.0.3.7:51234, connection 42", holder.String())

	mock.ExpectExec("SELECT RELEASE_LOCK").WithArgs(lockName).
		WillReturnResult(sqlmock.NewResult(0, 0))
	require.NoError(t, lock.Release(ctx))

	// another process holds it, and performance_schema cannot be read
	expectDatabase()
	mock.ExpectQuery("SELECT GET_LOCK").WillReturnRows(sqlmock.NewRows([]string{"l"}).AddRow(0))
	expectHolder(int64(43), nil, nil)
	lock, holder, err = AcquireExecutionWriterLock(ctx, db, "binance")
	require.NoError(t, err)
	assert.Nil(t, lock, "another process holds the lock")
	require.NotNil(t, holder)
	assert.Equal(t, "connection 43", holder.String())
	assert.Equal(t, lockName, holder.LockName)

	// the holder released it in between
	expectDatabase()
	mock.ExpectQuery("SELECT GET_LOCK").WillReturnRows(sqlmock.NewRows([]string{"l"}).AddRow(0))
	expectHolder(nil, nil, nil)
	lock, holder, err = AcquireExecutionWriterLock(ctx, db, "binance")
	require.NoError(t, err)
	assert.Nil(t, lock)
	require.NotNil(t, holder)
	assert.Equal(t, "an unknown connection", holder.String())

	// nobody holds it
	expectDatabase()
	expectHolder(nil, nil, nil)
	holder, err = ExecutionWriterLockHeldBy(ctx, db, "binance")
	require.NoError(t, err)
	assert.Nil(t, holder)

	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestExecutionWriterLock_SQLite(t *testing.T) {
	store := newTestExecutionStore(t)

	lock, holder, err := AcquireExecutionWriterLock(context.Background(), store.DB, "binance")
	require.NoError(t, err)
	assert.Nil(t, lock)
	assert.Nil(t, holder)

	holder, err = ExecutionWriterLockHeldBy(context.Background(), store.DB, "binance")
	require.NoError(t, err)
	assert.Nil(t, holder)
}

func TestAddConnectionAttribute(t *testing.T) {
	assert.Equal(t, "bbgo_host:pod-1", addConnectionAttribute("", "bbgo_host", "pod-1"))
	assert.Equal(t, "app:x,bbgo_host:pod-1", addConnectionAttribute("app:x", "bbgo_host", "pod-1"))
	assert.Equal(t, "bbgo_host:mine", addConnectionAttribute("bbgo_host:mine", "bbgo_host", "pod-1"), "a value set in the DSN wins")
	assert.Equal(t, "bbgo_host:ab", addConnectionAttribute("", "bbgo_host", "a:,b"), "the separators are dropped")
	assert.Equal(t, "", addConnectionAttribute("", "bbgo_host", ""))
}

func TestReformatMysqlDSN_HostAttribute(t *testing.T) {
	host, err := os.Hostname()
	require.NoError(t, err)

	dsn, err := ReformatMysqlDSN("user:pass@tcp(localhost:3306)/bbgo")
	require.NoError(t, err)

	config, err := mysql.ParseDSN(dsn)
	require.NoError(t, err)
	assert.True(t, config.ParseTime)
	assert.Contains(t, config.ConnectionAttributes, HostConnectionAttribute+":")
	if !strings.ContainsAny(host, ",:") {
		assert.Contains(t, config.ConnectionAttributes, HostConnectionAttribute+":"+host)
	}
}

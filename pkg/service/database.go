package service

import (
	"context"
	"os"
	"strings"

	"github.com/go-sql-driver/mysql"
	"github.com/jmoiron/sqlx"

	"github.com/c9s/rockhopper/v2"

	mysqlMigrations "github.com/c9s/bbgo/pkg/migrations/mysql"
	sqlite3Migrations "github.com/c9s/bbgo/pkg/migrations/sqlite3"
)

// reflect cache for database
var dbCache = NewReflectCache()

type DatabaseService struct {
	Driver string
	DSN    string
	DB     *sqlx.DB

	migrationPackages []string
}

func NewDatabaseService(driver, dsn string) *DatabaseService {
	if driver == "mysql" {
		var err error
		dsn, err = ReformatMysqlDSN(dsn)
		if err != nil {
			// incorrect mysql dsn is logical exception
			panic(err)
		}
	}

	return &DatabaseService{
		Driver: driver,
		DSN:    dsn,
	}
}

func (s *DatabaseService) Connect() error {
	var err error
	s.DB, err = sqlx.Connect(s.Driver, s.DSN)
	return err
}

func (s *DatabaseService) Insert(record interface{}) error {
	sql := dbCache.InsertSqlOf(record)
	_, err := s.DB.NamedExec(sql, record)
	return err
}

func (s *DatabaseService) AddMigrationPackages(pkgNames ...string) {
	s.migrationPackages = append(s.migrationPackages, pkgNames...)
}

func (s *DatabaseService) Close() error {
	return s.DB.Close()
}

func (s *DatabaseService) Upgrade(ctx context.Context) error {
	dialect, err := rockhopper.LoadDialect(s.Driver)
	if err != nil {
		return err
	}

	var migrations rockhopper.MigrationSlice

	switch s.Driver {
	case "sqlite3":
		migrations = sqlite3Migrations.Migrations()
	case "mysql":
		migrations = mysqlMigrations.Migrations()

	}

	// sqlx.DB is different from sql.DB
	rh := rockhopper.New(s.Driver, dialect, s.DB.DB, rockhopper.TableName)

	if err := rh.Touch(ctx); err != nil {
		return err
	}

	if len(migrations) == 0 {
		return nil
	}

	pkgNames := append([]string{rockhopper.DefaultPackageName}, s.migrationPackages...)
	return rockhopper.Upgrade(ctx, rh, migrations.FilterPackage(pkgNames))
}

func ReformatMysqlDSN(dsn string) (string, error) {
	config, err := mysql.ParseDSN(dsn)
	if err != nil {
		return "", err
	}

	// we need timestamp and datetime fields to be parsed into time.Time struct
	config.ParseTime = true

	if host, err := os.Hostname(); err == nil {
		config.ConnectionAttributes = addConnectionAttribute(config.ConnectionAttributes, HostConnectionAttribute, host)
	}

	dsn = config.FormatDSN()
	return dsn, nil
}

// HostConnectionAttribute is the MySQL connection attribute that carries the
// host name of the bbgo process, its pod name on Kubernetes. MySQL shows it
// in performance_schema.session_connect_attrs, which tells which process a
// connection belongs to when many share a server.
const HostConnectionAttribute = "bbgo_host"

// addConnectionAttribute adds key:value to the comma-separated connection
// attributes of a MySQL DSN, unless the key is already set there. The driver
// splits the attributes on "," and ":", so the value loses those.
func addConnectionAttribute(attrs, key, value string) string {
	value = strings.NewReplacer(",", "", ":", "").Replace(value)
	if value == "" {
		return attrs
	}

	for attr := range strings.SplitSeq(attrs, ",") {
		if k, _, _ := strings.Cut(attr, ":"); k == key {
			return attrs
		}
	}

	if attrs != "" {
		attrs += ","
	}
	return attrs + key + ":" + value
}

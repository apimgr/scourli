package database

import (
	"context"
	"crypto/tls"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"net/url"

	mssqlDriver "github.com/microsoft/go-mssqldb"
	"github.com/microsoft/go-mssqldb/msdsn"
	libsqlDriver "github.com/tursodatabase/libsql-client-go/libsql"
)

// openDialectDatabase routes every operation, including SQL issued by the
// mirror and restore paths, through the same database dialect adapter.
func openDialectDatabase(name, dsn string, settings *DatabaseConfig) (*sql.DB, error) {
	if name == "sqlserver" {
		parameters, err := msdsn.Parse(dsn)
		if err != nil {
			return nil, fmt.Errorf("invalid mssql connection settings")
		}
		if settings != nil && settings.SSLCert != "" {
			if parameters.TLSConfig == nil {
				parameters.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12}
			}
			certificate, err := tls.LoadX509KeyPair(settings.SSLCert, settings.SSLKey)
			if err != nil {
				return nil, fmt.Errorf("load database client certificate: %w", err)
			}
			parameters.TLSConfig.Certificates = []tls.Certificate{certificate}
		}
		connector := mssqlDriver.NewConnectorConfig(parameters)
		return sql.OpenDB(dialectConnector{base: connector, name: name}), nil
	}
	probe, err := sql.Open(name, dsn)
	if err != nil {
		return nil, err
	}
	backend := probe.Driver()
	if err := probe.Close(); err != nil {
		return nil, err
	}
	return sql.OpenDB(dialectConnector{backend: backend, name: name, dsn: dsn}), nil
}

func openLibSQLDatabase(rawURL, token string) (*sql.DB, error) {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("invalid libSQL database URL")
	}
	query := parsed.Query()
	for _, key := range []string{"authToken", "auth_token", "jwt"} {
		if token == "" && query.Get(key) != "" {
			token = query.Get(key)
		}
		query.Del(key)
	}
	if len(query) > 0 {
		return nil, fmt.Errorf("libSQL URL contains unsupported query options")
	}
	parsed.RawQuery = ""
	var options []libsqlDriver.Option
	if token != "" {
		options = append(options, libsqlDriver.WithAuthToken(token))
	}
	connector, err := libsqlDriver.NewConnector(parsed.String(), options...)
	if err != nil {
		return nil, fmt.Errorf("invalid libSQL connection settings")
	}
	return sql.OpenDB(connector), nil
}

type dialectConnector struct {
	backend driver.Driver
	base    driver.Connector
	name    string
	dsn     string
}

func (connector dialectConnector) Connect(ctx context.Context) (driver.Conn, error) {
	var connection driver.Conn
	var err error
	if connector.base != nil {
		connection, err = connector.base.Connect(ctx)
	} else {
		connection, err = connector.backend.Open(connector.dsn)
	}
	if err != nil {
		return nil, err
	}
	return dialectConnection{Conn: connection, name: connector.name}, nil
}

func (connector dialectConnector) Driver() driver.Driver {
	if connector.base != nil {
		return connector.base.Driver()
	}
	return connector.backend
}

type dialectConnection struct {
	driver.Conn
	name string
}

func (connection dialectConnection) Prepare(query string) (driver.Stmt, error) {
	return connection.Conn.Prepare(adaptDatabaseSQL(connection.name, query))
}

func (connection dialectConnection) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	query = adaptDatabaseSQL(connection.name, query)
	if preparer, ok := connection.Conn.(driver.ConnPrepareContext); ok {
		return preparer.PrepareContext(ctx, query)
	}
	return connection.Conn.Prepare(query)
}

func (connection dialectConnection) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	query = adaptDatabaseSQL(connection.name, query)
	executor, ok := connection.Conn.(driver.ExecerContext)
	if !ok {
		return nil, driver.ErrSkip
	}
	return executor.ExecContext(ctx, query, args)
}

func (connection dialectConnection) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	query = adaptDatabaseSQL(connection.name, query)
	queryer, ok := connection.Conn.(driver.QueryerContext)
	if !ok {
		return nil, driver.ErrSkip
	}
	return queryer.QueryContext(ctx, query, args)
}

func (connection dialectConnection) BeginTx(ctx context.Context, options driver.TxOptions) (driver.Tx, error) {
	beginner, ok := connection.Conn.(driver.ConnBeginTx)
	if !ok {
		return nil, fmt.Errorf("%s driver does not support transaction options", connection.name)
	}
	return beginner.BeginTx(ctx, options)
}

func (connection dialectConnection) Ping(ctx context.Context) error {
	if pinger, ok := connection.Conn.(driver.Pinger); ok {
		return pinger.Ping(ctx)
	}
	return nil
}

func (connection dialectConnection) CheckNamedValue(value *driver.NamedValue) error {
	if checker, ok := connection.Conn.(driver.NamedValueChecker); ok {
		return checker.CheckNamedValue(value)
	}
	return driver.ErrSkip
}

func (connection dialectConnection) ResetSession(ctx context.Context) error {
	if resetter, ok := connection.Conn.(driver.SessionResetter); ok {
		return resetter.ResetSession(ctx)
	}
	return nil
}

func (connection dialectConnection) IsValid() bool {
	if validator, ok := connection.Conn.(driver.Validator); ok {
		return validator.IsValid()
	}
	return true
}

var (
	_ driver.Connector          = dialectConnector{}
	_ driver.Conn               = dialectConnection{}
	_ driver.ConnPrepareContext = dialectConnection{}
	_ driver.ExecerContext      = dialectConnection{}
	_ driver.QueryerContext     = dialectConnection{}
	_ driver.ConnBeginTx        = dialectConnection{}
	_ driver.Pinger             = dialectConnection{}
	_ driver.NamedValueChecker  = dialectConnection{}
	_ driver.SessionResetter    = dialectConnection{}
	_ driver.Validator          = dialectConnection{}
)

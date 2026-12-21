package database

import (
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	mysqlDriver "github.com/go-sql-driver/mysql"
)

// BuildDatabaseDSN constructs a native connection string from the canonical
// separate db.* settings. The password and token are returned only to the
// caller and must remain in the secrets configuration.
func BuildDatabaseDSN(config *DatabaseConfig) (string, error) {
	if config == nil {
		return "", fmt.Errorf("database settings are required")
	}
	driver := normalizeDriver(config.Driver)
	mode := strings.ToLower(strings.TrimSpace(config.SSLMode))
	if mode == "" && config.SSLCA != "" {
		mode = "verify-full"
	} else if mode == "" && config.SSLCert != "" {
		mode = "require"
	}
	if (config.SSLCert == "") != (config.SSLKey == "") {
		return "", fmt.Errorf("db.ssl_cert and db.ssl_key must be configured together")
	}
	if mode == "disable" && config.SSLCA != "" {
		return "", fmt.Errorf("db.sslmode=disable cannot be combined with db.ssl_ca")
	}
	if config.DSN != "" {
		return mergeDatabaseTLSOptions(driver, config.DSN, config)
	}
	host := strings.TrimSpace(config.Host)
	port := strings.TrimSpace(config.Port)
	name := strings.TrimSpace(config.Name)
	switch driver {
	case "sqlite":
		if host == "" {
			return "", nil
		}
		return host, nil
	case "libsql":
		if host == "" {
			return "", fmt.Errorf("libsql requires db.host or db.url")
		}
		return "libsql://" + host, nil
	case "pgx":
		if host == "" {
			return "", fmt.Errorf("postgres requires db.host or db.url")
		}
		if port == "" {
			port = "5432"
		}
		if socket, ok := databaseSocketPath(host); ok {
			return buildPostgresSocketDSN(socket, port, name, config, mode)
		}
		connection := &url.URL{Scheme: "postgresql", Host: net.JoinHostPort(host, port), Path: "/" + name}
		if config.Username != "" {
			connection.User = url.UserPassword(config.Username, config.Password)
		}
		query := url.Values{"sslmode": []string{databaseSSLMode(mode)}}
		if config.SSLCA != "" {
			query.Set("sslrootcert", config.SSLCA)
		}
		if config.SSLCert != "" {
			query.Set("sslcert", config.SSLCert)
		}
		if config.SSLKey != "" {
			query.Set("sslkey", config.SSLKey)
		}
		connection.RawQuery = query.Encode()
		return connection.String(), nil
	case "mysql":
		if host == "" {
			return "", fmt.Errorf("mysql requires db.host or db.url")
		}
		if port == "" {
			port = "3306"
		}
		connection := mysqlDriver.NewConfig()
		connection.User = config.Username
		connection.Passwd = config.Password
		if socket, ok := databaseSocketPath(host); ok {
			if mode != "" && mode != "disable" {
				return "", fmt.Errorf("database TLS settings cannot be used with a MySQL Unix socket")
			}
			connection.Net = "unix"
			connection.Addr = socket
		} else {
			connection.Net = "tcp"
			connection.Addr = net.JoinHostPort(host, port)
		}
		connection.DBName = name
		switch mode {
		case "", "disable":
			connection.TLSConfig = "false"
		case "prefer":
			connection.TLSConfig = "preferred"
		case "require":
			connection.TLSConfig = "skip-verify"
		case "verify-full":
			name, err := registerMySQLTLSConfigForMode(host, config, mode)
			if err != nil {
				return "", err
			}
			connection.TLSConfig = name
		default:
			return "", fmt.Errorf("unsupported db.sslmode %q for mysql", mode)
		}
		return connection.FormatDSN(), nil
	case "sqlserver":
		if host == "" {
			return "", fmt.Errorf("mssql requires db.host or db.url")
		}
		if port == "" {
			port = "1433"
		}
		connection := &url.URL{Scheme: "sqlserver", Host: net.JoinHostPort(host, port)}
		if config.Username != "" {
			connection.User = url.UserPassword(config.Username, config.Password)
		}
		query := url.Values{}
		if name != "" {
			query.Set("database", name)
		}
		switch mode {
		case "", "disable":
			query.Set("encrypt", "disable")
		case "require":
			query.Set("encrypt", "true")
			query.Set("trustservercertificate", "true")
		case "verify-full":
			query.Set("encrypt", "true")
			query.Set("trustservercertificate", "false")
		default:
			return "", fmt.Errorf("unsupported db.sslmode %q for mssql", config.SSLMode)
		}
		connection.RawQuery = query.Encode()
		return connection.String(), nil
	default:
		return "", fmt.Errorf("unsupported database driver %q", config.Driver)
	}
}

func databaseSocketPath(host string) (string, bool) {
	if !strings.HasPrefix(strings.ToLower(host), "unix://") {
		return "", false
	}
	parsed, err := url.Parse(host)
	if err != nil || parsed.Path == "" {
		return "", false
	}
	path, err := url.PathUnescape(parsed.Path)
	return path, err == nil && filepath.IsAbs(path)
}

func buildPostgresSocketDSN(socket, port, name string, config *DatabaseConfig, mode string) (string, error) {
	quote := func(value string) string {
		return "'" + strings.ReplaceAll(strings.ReplaceAll(value, `\`, `\\`), `'`, `\'`) + "'"
	}
	parts := []string{"host=" + quote(socket), "port=" + quote(port), "dbname=" + quote(name)}
	if config.Username != "" {
		parts = append(parts, "user="+quote(config.Username))
	}
	if config.Password != "" {
		parts = append(parts, "password="+quote(config.Password))
	}
	if mode != "" {
		parts = append(parts, "sslmode="+quote(databaseSSLMode(mode)))
	}
	for _, option := range []struct{ key, value string }{{"sslrootcert", config.SSLCA}, {"sslcert", config.SSLCert}, {"sslkey", config.SSLKey}} {
		if option.value != "" {
			parts = append(parts, option.key+"="+quote(option.value))
		}
	}
	return strings.Join(parts, " "), nil
}

func mergeDatabaseTLSOptions(driver, dsn string, config *DatabaseConfig) (string, error) {
	if driver == "sqlite" {
		if config.SSLMode != "" || config.SSLCA != "" || config.SSLCert != "" || config.SSLKey != "" {
			return "", fmt.Errorf("database TLS settings do not apply to SQLite")
		}
		if strings.HasPrefix(strings.ToLower(dsn), "file:") {
			parsed, err := url.Parse(dsn)
			if err != nil {
				return "", fmt.Errorf("invalid SQLite database URL")
			}
			if parsed.RawQuery != "" || parsed.Fragment != "" {
				return "", fmt.Errorf("SQLite db.url must not include query options or a fragment")
			}
			path, err := url.PathUnescape(parsed.Path)
			if err != nil {
				return "", fmt.Errorf("invalid SQLite database file path")
			}
			if !filepath.IsAbs(path) && path != ":memory:" && config.DataDir != "" {
				path = filepath.Join(config.DataDir, path)
			}
			return path, nil
		}
		if dsn == ":memory:" {
			return dsn, nil
		}
		if strings.Contains(dsn, "?") || strings.Contains(dsn, "#") {
			return "", fmt.Errorf("SQLite db.url must not include query options or a fragment")
		}
		if !strings.HasPrefix(dsn, "/") && config.DataDir != "" {
			return filepath.Join(config.DataDir, dsn), nil
		}
		return dsn, nil
	}
	if driver == "libsql" {
		if config.SSLMode != "" || config.SSLCA != "" || config.SSLCert != "" || config.SSLKey != "" {
			return "", fmt.Errorf("libSQL uses system trust and does not accept database TLS file settings")
		}
		return dsn, nil
	}
	if config.SSLCA != "" && databaseDSNDisablesTLS(driver, dsn) {
		return "", fmt.Errorf("db.ssl_ca cannot be combined with a database connection string that disables TLS")
	}
	parsed, err := url.Parse(dsn)
	if err != nil {
		return "", fmt.Errorf("invalid database connection URL")
	}
	mode := strings.ToLower(strings.TrimSpace(config.SSLMode))
	if mode == "" && config.SSLCA != "" {
		mode = "verify-full"
	} else if mode == "" && config.SSLCert != "" {
		mode = "require"
	}
	if parsed.Scheme == "" {
		switch driver {
		case "pgx":
			if mode != "" && !strings.Contains(strings.ToLower(dsn), "sslmode=") {
				dsn += " sslmode=" + mode
			}
			for _, option := range []struct{ name, value string }{{"sslrootcert", config.SSLCA}, {"sslcert", config.SSLCert}, {"sslkey", config.SSLKey}} {
				if option.value != "" && !strings.Contains(strings.ToLower(dsn), option.name+"=") {
					dsn += " " + option.name + "='" + strings.ReplaceAll(option.value, "'", "\\'") + "'"
				}
			}
		case "sqlserver":
			return mergeMSSQLNativeTLS(dsn, mode, config)
		case "mysql":
			parsed, err := mysqlDriver.ParseDSN(dsn)
			if err != nil {
				return "", fmt.Errorf("invalid native mysql connection string")
			}
			if parsed.TLSConfig == "" {
				switch mode {
				case "", "disable":
					parsed.TLSConfig = "false"
				case "prefer":
					parsed.TLSConfig = "preferred"
				case "require":
					parsed.TLSConfig = "skip-verify"
				case "verify-full":
					host := parsed.Addr
					if hostname, _, splitErr := net.SplitHostPort(host); splitErr == nil {
						host = hostname
					}
					name, registerErr := registerMySQLTLSConfigForMode(host, config, mode)
					if registerErr != nil {
						return "", registerErr
					}
					parsed.TLSConfig = name
				default:
					return "", fmt.Errorf("unsupported db.sslmode %q for mysql", config.SSLMode)
				}
			}
			return parsed.FormatDSN(), nil
		}
		return dsn, nil
	}
	query := parsed.Query()
	switch driver {
	case "pgx":
		if mode != "" && query.Get("sslmode") == "" {
			query.Set("sslmode", databaseSSLMode(mode))
		}
		for _, option := range []struct{ key, value string }{{"sslrootcert", config.SSLCA}, {"sslcert", config.SSLCert}, {"sslkey", config.SSLKey}} {
			if option.value != "" && query.Get(option.key) == "" {
				query.Set(option.key, option.value)
			}
		}
	case "mysql":
		if query.Get("sslmode") == "" && query.Get("ssl") == "" && query.Get("tls") == "" && mode != "" {
			if config.SSLCA != "" || config.SSLCert != "" || config.SSLKey != "" {
				name, registerErr := registerMySQLTLSConfigForMode(parsed.Hostname(), config, mode)
				if registerErr != nil {
					return "", registerErr
				}
				query.Set("tls", name)
			} else {
				query.Set("sslmode", mode)
			}
		}
	case "sqlserver":
		if query.Get("encrypt") == "" && mode != "" {
			switch mode {
			case "disable":
				query.Set("encrypt", "disable")
			case "require":
				query.Set("encrypt", "true")
				query.Set("trustservercertificate", "true")
			case "verify-full":
				query.Set("encrypt", "true")
				query.Set("trustservercertificate", "false")
			default:
				return "", fmt.Errorf("unsupported db.sslmode %q for mssql", config.SSLMode)
			}
		}
		if config.SSLCA != "" && query.Get("certificate") == "" {
			query.Set("certificate", config.SSLCA)
		}
	}
	parsed.RawQuery = query.Encode()
	return parsed.String(), nil
}

func databaseDSNDisablesTLS(driver, dsn string) bool {
	if driver == "mysql" && strings.Contains(dsn, "@tcp(") {
		parsed, err := mysqlDriver.ParseDSN(dsn)
		return err == nil && strings.EqualFold(parsed.TLSConfig, "false")
	}
	parsed, err := url.Parse(dsn)
	if err == nil && parsed.Scheme != "" {
		query := parsed.Query()
		switch driver {
		case "pgx":
			return strings.EqualFold(query.Get("sslmode"), "disable")
		case "mysql":
			return strings.EqualFold(query.Get("tls"), "false") || strings.EqualFold(query.Get("sslmode"), "disable") || strings.EqualFold(query.Get("ssl"), "false") || strings.EqualFold(query.Get("ssl"), "disabled")
		case "sqlserver":
			return strings.EqualFold(query.Get("encrypt"), "disable") || strings.EqualFold(query.Get("encrypt"), "false")
		}
	}
	switch driver {
	case "pgx":
		return regexp.MustCompile(`(?i)(?:^|\s)sslmode\s*=\s*['"]?disable(?:['"]?(?:\s|$))`).MatchString(dsn)
	case "mysql":
		parsed, err := mysqlDriver.ParseDSN(dsn)
		return err == nil && strings.EqualFold(parsed.TLSConfig, "false")
	case "sqlserver":
		return regexp.MustCompile(`(?i)(?:^|;)\s*encrypt\s*=\s*(?:disable|false|no)\s*(?:;|$)`).MatchString(dsn)
	default:
		return false
	}
}

func mergeMSSQLNativeTLS(dsn, mode string, config *DatabaseConfig) (string, error) {
	if mode != "" && !strings.Contains(strings.ToLower(dsn), "encrypt=") {
		value := "False"
		switch mode {
		case "disable":
		case "require":
			value = "True"
			dsn += ";TrustServerCertificate=True"
		case "verify-full":
			value = "True"
			dsn += ";TrustServerCertificate=False"
		default:
			return "", fmt.Errorf("unsupported db.sslmode %q for mssql", config.SSLMode)
		}
		dsn += ";Encrypt=" + value
	}
	if config.SSLCA != "" && !strings.Contains(strings.ToLower(dsn), "certificate=") {
		dsn += ";Certificate=" + config.SSLCA
	}
	return dsn, nil
}

func databaseSSLMode(mode string) string {
	if strings.TrimSpace(mode) == "" {
		return "disable"
	}
	if strings.EqualFold(mode, "allow") {
		return "prefer"
	}
	return mode
}

func registerMySQLTLSConfig(host string, config *DatabaseConfig) (string, error) {
	material := strings.Join([]string{host, config.SSLMode, config.SSLCA, config.SSLCert, config.SSLKey}, "\x00")
	hash := sha256.Sum256([]byte(material))
	name := fmt.Sprintf("scourli-%x", hash[:8])
	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12, ServerName: host}
	if strings.EqualFold(config.SSLMode, "require") {
		// PART 10 defines require as encrypted transport without certificate verification.
		tlsConfig.InsecureSkipVerify = true
	} else if config.SSLCA != "" {
		certificatePEM, err := os.ReadFile(config.SSLCA)
		if err != nil {
			return "", fmt.Errorf("read database CA certificate: %w", err)
		}
		roots, err := x509.SystemCertPool()
		if err != nil || roots == nil {
			roots = x509.NewCertPool()
		}
		if !roots.AppendCertsFromPEM(certificatePEM) {
			return "", fmt.Errorf("database CA file contains no certificates")
		}
		tlsConfig.RootCAs = roots
	}
	if config.SSLCert != "" || config.SSLKey != "" {
		if config.SSLCert == "" || config.SSLKey == "" {
			return "", fmt.Errorf("db.ssl_cert and db.ssl_key must be configured together")
		}
		certificate, err := tls.LoadX509KeyPair(config.SSLCert, config.SSLKey)
		if err != nil {
			return "", fmt.Errorf("load database client certificate: %w", err)
		}
		tlsConfig.Certificates = []tls.Certificate{certificate}
	}
	if err := mysqlDriver.RegisterTLSConfig(name, tlsConfig); err != nil && !strings.Contains(strings.ToLower(err.Error()), "already exists") {
		return "", fmt.Errorf("register database TLS settings: %w", err)
	}
	return name, nil
}

func registerMySQLTLSConfigForMode(host string, config *DatabaseConfig, mode string) (string, error) {
	copy := *config
	copy.SSLMode = mode
	return registerMySQLTLSConfig(host, &copy)
}

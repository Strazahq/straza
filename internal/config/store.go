package config

// Store and Log sections: persistence driver/DSN and structured logging.
// Types, validation. The env faces stay in config.go's applyEnv.

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// Log configures structured logging.
type Log struct {
	Level  string `yaml:"level"`  // debug|info|warn|error
	Format string `yaml:"format"` // json|text
}

// Store configures persistence.
type Store struct {
	Driver string `yaml:"driver"` // sqlite|postgres
	// DSN is the postgres connection string, or the sqlite file path.
	// Empty with driver=sqlite derives "<dataDir>/straza.db".
	DSN string `yaml:"dsn"`
}

// validate holds the log section's checks.
func (l Log) validate() error {
	if !slices.Contains([]string{"debug", "info", "warn", "error"}, l.Level) {
		return fmt.Errorf("unknown log level %q: expected debug|info|warn|error", l.Level)
	}
	if l.Format != "json" && l.Format != "text" {
		return fmt.Errorf("unknown log format %q: expected json|text", l.Format)
	}
	return nil
}

// validateDriver is the store check Validate runs early (before the scim,
// governance and capture checks); validateDSN below is the one it runs
// after them. Two methods so the first-error order holds.
func (s Store) validateDriver() error {
	if s.Driver != DriverSQLite && s.Driver != DriverPostgres {
		return fmt.Errorf("unknown store driver %q: expected %q or %q", s.Driver, DriverSQLite, DriverPostgres)
	}
	return nil
}

// validateDSN: see validateDriver for why this is a separate method.
func (s Store) validateDSN() error {
	if s.Driver == DriverPostgres && s.DSN == "" {
		return fmt.Errorf("store driver %q requires store.dsn (postgres connection string)", DriverPostgres)
	}
	// The sqlite driver reads the DSN as a file path, so a Postgres address
	// would become folders named after it, password included. The sentence
	// quotes no part of the DSN for the same reason.
	if s.Driver == DriverSQLite && isPostgresDSN(s.DSN) {
		return errors.New("store.dsn is a Postgres address, but store.driver is not postgres, so strazad would create a SQLite file under that name. " + //nolint:staticcheck // ST1005: the operator-facing sentence is printed as it is
			"Set store.driver to postgres, or set store.dsn to a file path. " +
			"An earlier strazad that ran with these settings kept its data in such a file, and \"Upgrade from 2.4.0 to 2.5.0\" in the upgrade guide says how to keep it.")
	}
	return nil
}

// pgKeywords are the words that start a setting of a Postgres DSN in the
// keyword form, read by isPostgresDSN.
var pgKeywords = []string{"host=", "hostaddr=", "port=", "dbname=", "user=", "password=", "sslmode="}

// equalsSpaceRe finds an equals sign with the white space around it, which
// a Postgres DSN in the keyword form may hold.
var equalsSpaceRe = regexp.MustCompile(`\s*=\s*`)

// isPostgresDSN reports whether dsn, with the white space around it removed
// and in any letter case, is a Postgres URL or a Postgres DSN in the keyword
// form: a word of its own starts with an entry of pgKeywords, once the white
// space around each equals sign is taken out. A file path that holds those
// letters inside a word is not one. Only the check changes the text, so the
// store opens the DSN as it was set.
func isPostgresDSN(dsn string) bool {
	dsn = strings.ToLower(strings.TrimSpace(dsn))
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		return true
	}
	for _, word := range strings.Fields(equalsSpaceRe.ReplaceAllString(dsn, "=")) {
		for _, k := range pgKeywords {
			if strings.HasPrefix(word, k) {
				return true
			}
		}
	}
	return false
}

// applyEnvLog binds the log section's env faces; applyEnv
// (config.go) sequences the binders, and each face writes a field no other
// face writes.
func applyEnvLog(cfg *Config, getenv func(string) string) {
	set := envSet(getenv)
	set("STRAZA_LOG_LEVEL", func(v string) { cfg.Log.Level = v })
	set("STRAZA_LOG_FORMAT", func(v string) { cfg.Log.Format = v })
}

// applyEnvStore binds the store section's env faces; applyEnv
// (config.go) sequences the binders, and each face writes a field no other
// face writes.
func applyEnvStore(cfg *Config, getenv func(string) string) {
	set := envSet(getenv)
	set("STRAZA_STORE_DRIVER", func(v string) { cfg.Store.Driver = v })
	set("STRAZA_STORE_DSN", func(v string) { cfg.Store.DSN = v })
}

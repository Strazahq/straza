package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	_ "github.com/jackc/pgx/v5/stdlib" // database/sql driver "pgx" (pure Go)

	"github.com/strazahq/straza/internal/config"
)

// dbWait and dbRetryEvery bound the wait for the database at start. They are
// variables so tests can shorten them. The Warn line and the error of
// WaitForDatabase name both numbers in words, so a change here changes them.
// dbTryTimeout bounds one ping of the wait, so a database that takes the
// connection and never answers costs one try and not the whole wait.
var (
	dbWait       = 60 * time.Second
	dbRetryEvery = 2 * time.Second
	dbTryTimeout = 5 * time.Second
)

// WaitForDatabase waits at start until the Postgres database of cfg answers
// st's ping. While it does not answer yet, as during a restart, it pings
// again every dbRetryEvery for up to dbWait and logs one Warn line at the
// first miss. Each ping lasts at most dbTryTimeout. A refused sign-in fails
// at once with a sentence that names store.dsn, any other error fails at
// once as it is, and the wait ends at once with ctx. A SQLite store is not
// waited for, and a DSN that does not parse is left to Migrate, which
// reports it.
func WaitForDatabase(ctx context.Context, cfg config.Config, st Store, log *slog.Logger) error {
	if cfg.Store.Driver != config.DriverPostgres {
		return nil
	}
	pc, err := pgconn.ParseConfig(cfg.Store.DSN)
	if err != nil {
		return nil
	}
	// Host and port only: the DSN carries the password.
	addr := net.JoinHostPort(pc.Host, strconv.Itoa(int(pc.Port)))
	waitCtx, cancel := context.WithTimeout(ctx, dbWait)
	defer cancel()
	for missed := false; ; missed = true {
		tryCtx, cancelTry := context.WithTimeout(waitCtx, dbTryTimeout)
		err := st.Ping(tryCtx)
		cancelTry()
		if err == nil {
			return nil
		}
		// SQLSTATE class 28: the server refused the user or the password.
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && strings.HasPrefix(pgErr.Code, "28") {
			return fmt.Errorf("the database at %s refused strazad's sign-in (%w), so strazad stopped. Check the user and password in store.dsn, then start strazad again", addr, err)
		}
		if !canHeal(err) {
			return err
		}
		if !missed {
			log.Warn(fmt.Sprintf("strazad cannot reach its database at %s yet (%v). It tries again every 2 seconds for up to 60 seconds and then stops.", addr, err))
		}
		select {
		case <-waitCtx.Done():
			if ctx.Err() != nil {
				return fmt.Errorf("strazad was asked to stop while it waited for its database at %s", addr)
			}
			return fmt.Errorf("the database at %s did not answer for 60 seconds (%w), so strazad stopped. Check that Postgres runs and that store.dsn names it, then start strazad again", addr, err)
		case <-time.After(dbRetryEvery):
		}
	}
}

// canHeal reports whether err is a database that does not answer yet: the
// connection was refused, a name did not resolve, the dial or the ping timed
// out, a proxy in front of the database closed the connection, or the
// server answered 57P03, which a restarting Postgres sends until it is ready.
// Any other error the server sent, such as a wrong password, is not waited
// out, and neither is any other error.
func canHeal(err error) bool {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.Code == "57P03"
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) && (opErr.Op == "remote error" || opErr.Op == "local error") {
		return false // a TLS alert, such as a refused client certificate
	}
	var dnsErr *net.DNSError
	var netErr net.Error
	return errors.Is(err, context.DeadlineExceeded) || errors.As(err, &dnsErr) ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.As(err, &opErr) || (errors.As(err, &netErr) && netErr.Timeout())
}

// openPostgres connects to the enterprise-profile store.
func openPostgres(dsn string) (Store, error) {
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return nil, fmt.Errorf("store: open postgres: %w", err)
	}
	// Pool bounds: database/sql defaults are unlimited open
	// connections and 2 idle. Unlimited means a latency spike balloons into
	// Postgres max_connections exhaustion and 500s across the whole control
	// plane, including /v1/checkin, which fails closed; 2 idle means
	// constant dial/TLS churn at any concurrency. Bounded and recycled, a
	// burst queues inside the pool instead of taking the server down.
	maxConns := 4 * runtime.GOMAXPROCS(0)
	if maxConns < 16 {
		maxConns = 16
	}
	db.SetMaxOpenConns(maxConns)
	db.SetMaxIdleConns(maxConns)
	db.SetConnMaxLifetime(30 * time.Minute)
	db.SetConnMaxIdleTime(5 * time.Minute)
	return &sqlStore{
		db:            db,
		d:             dialectPostgres,
		migrations:    migrationsFS,
		migrationsDir: "migrations/postgres",
	}, nil
}

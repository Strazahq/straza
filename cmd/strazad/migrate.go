package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"

	"github.com/spf13/cobra"

	"github.com/strazahq/straza/internal/authn"
	"github.com/strazahq/straza/internal/config"
	"github.com/strazahq/straza/internal/logging"
	"github.com/strazahq/straza/internal/secrets"
	"github.com/strazahq/straza/internal/server"
	"github.com/strazahq/straza/internal/store"
)

// rawSeedSchema is at or above the newest migration of every strazad release
// that reads the session and snapshot signing seeds raw. A database moved to
// it or below is on its way to such a release, so the command opens the
// sealed seeds.
const rawSeedSchema = 46

// schemaMover is the one store method the migrate command needs, declared
// here so that the Store interface does not grow for one command.
type schemaMover interface {
	MigrateTo(ctx context.Context, version uint) (uint, error)
}

// migrateCmd moves the database schema to one migration version without
// serving. A rollback runs it with the newer binary, because only the newer
// binary carries the down steps of its own migrations.
func migrateCmd() *cobra.Command {
	var (
		flags configFlags
		to    uint
	)
	cmd := &cobra.Command{
		Use:   "migrate --to <version>",
		Short: "Move the database schema to one migration version",
		Long: `Move the database schema up or down to one migration version with the
migrations this strazad carries, then exit without serving. A move down goes
one migration per run, because each down step can drop tables and the rows
they hold. Each step down also stores a record of what it deleted, which
reaches the audit log when a strazad next starts on the database.

A rollback to an older strazad release runs this command with the newer
binary first, since only the newer binary has the steps that undo its own
migrations, and then starts the older binary on the same database. The step
to migration 46 also stores the signing keys the way the older releases read
them, unsealed, for which it needs the secret.key of this database.

Stop every strazad replica first. The command cannot see other replicas,
and a replica that keeps serving writes to the tables the move changes.
Give the command the same --config, --profile, --data-dir and --store-dsn
that strazad serve runs with, so that it finds the same database.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if !cmd.Flags().Changed("to") {
				return errors.New("the command needs --to <version>, the migration to move the database to. " +
					"The upgrade notes of each strazad release name its newest migration")
			}
			cfg, err := flags.load(cmd)
			if err != nil {
				return err
			}
			if cfg.Store.Driver == config.DriverSQLite {
				if err := sqliteExists(cfg.SQLitePath()); err != nil {
					return err
				}
				release, resolved, folder, err := lockDatabase(cfg, false)
				lockName := filepath.Base(resolved) + store.DatabaseLockSuffix
				switch {
				case errors.Is(err, store.ErrDatabaseLocked) && cfg.Store.DSN != "":
					return fmt.Errorf("strazad is running on the database %s, and this command moves the database only while strazad is stopped. "+
						"Stop strazad, then run the command again", resolved)
				case errors.Is(err, store.ErrDatabaseLocked):
					return fmt.Errorf("strazad is running on the data folder %s, and this command moves the database only while strazad is stopped. "+
						"Stop strazad, then run the command again", filepath.Dir(resolved))
				case err != nil:
					return fmt.Errorf("strazad cannot take the lock file %s in the %s (%v), so nothing changed. "+
						"Make sure that the user the command runs as can create and write the file %s in that folder and that the file system supports file locks, then run the command again",
						lockName, folder, err, lockName)
				}
				defer release()
			}
			st, err := store.Open(cfg)
			if err != nil {
				return err
			}
			defer func() { _ = st.Close() }()
			// The wait for another migration, each step and a settled mark
			// log to standard error as serve logs them. Standard output
			// keeps the command's own sentences.
			store.SetLogger(st, logging.New(cfg.Log, cmd.ErrOrStderr()))
			store.SetStepDownRecord(st, server.DatabaseStepDownEvent)
			mover, ok := st.(schemaMover)
			if !ok {
				return fmt.Errorf("this strazad build cannot move the schema of its %s store, so nothing changed. "+
					"Report it with the output of strazad version", cfg.Store.Driver)
			}
			n, err := mover.MigrateTo(cmd.Context(), to)
			unchanged := errors.Is(err, store.ErrSchemaUnchanged)
			if err != nil && !unchanged {
				return err
			}
			opened := 0
			if n <= rawSeedSchema {
				if opened, err = openSealedSeeds(cmd.Context(), cfg, st); err != nil {
					state := "now"
					if unchanged {
						state = "already"
					}
					return fmt.Errorf("the database is at migration %d %s, but its signing keys are still sealed, and a strazad for migration %d or below cannot read them: %w. "+
						"Put the secret.key of this database back where secrets.kekFile or the data directory points, then run the command again. "+
						"Start no older strazad on this database before that", n, state, rawSeedSchema, err)
				}
			}
			switch {
			case unchanged && opened == 0:
				fmt.Fprintf(cmd.OutOrStdout(), "The database is at migration %d already. Nothing changed.\n", n)
			case unchanged:
				fmt.Fprintf(cmd.OutOrStdout(), "The database is at migration %d already.\n", n)
			default:
				// Between two releases no release ends at n, so the line
				// names the next step back before the release to start.
				fmt.Fprintf(cmd.OutOrStdout(), "The database is at migration %d now. To go further back, run strazad migrate --to %d. "+
					"To stay here, start the strazad release whose newest migration is %d.\n", n, n-1, n)
			}
			if opened > 0 {
				fmt.Fprintf(cmd.OutOrStdout(), "Opened %d signing keys, because a strazad for migration %d or below cannot read sealed ones.\n", opened, rawSeedSchema)
			}
			return nil
		},
	}
	flags.bind(cmd)
	cmd.Flags().UintVar(&to, "to", 0, "the migration version to move the database to")
	// --to is the one number among the command's flags, so a value that
	// does not parse as one is its value. Every other flag error keeps the
	// wording the root gives it.
	cmd.SetFlagErrorFunc(func(c *cobra.Command, err error) error {
		var num *strconv.NumError
		if errors.As(err, &num) {
			return fmt.Errorf("the value %q of --to is not a migration number, so nothing changed. "+
				"Give --to the number of the migration to move the database to. The upgrade notes of each strazad release name its newest migration", num.Num)
		}
		return c.Parent().FlagErrorFunc()(c, err)
	})
	return cmd
}

// openSealedSeeds stores the session and snapshot signing seeds raw again and
// answers how many it changed. It reads the KEK only when the key file
// exists, so the command never creates one, and a database with no sealed
// seed needs none.
func openSealedSeeds(ctx context.Context, cfg config.Config, st store.Store) (int, error) {
	var sealer authn.KeySealer
	if _, err := os.Stat(cfg.KEKFile()); err == nil {
		kek, err := secrets.LoadOrCreateKEK(cfg.KEKFile())
		if err != nil {
			return 0, err
		}
		sealer = kek
	}
	return authn.UnsealSeeds(ctx, st.SigningKeys(), sealer)
}

// sqliteExists refuses a sqlite database file that is missing or that this
// process cannot open for reading and writing. The store would create a
// missing one, and its directories, under a path that may be a Postgres DSN
// read by the sqlite driver, so the command refuses first and never names
// the path, which can carry a password.
func sqliteExists(path string) error {
	const fix = "Give the command the same --config, --profile, --data-dir and --store-dsn that strazad serve runs with"
	_, err := os.Stat(path)
	switch {
	case err == nil:
		f, openErr := os.OpenFile(path, os.O_RDWR, 0) // #nosec G304 -- operator-configured database path
		if openErr == nil {
			return f.Close()
		}
		if errors.Is(openErr, fs.ErrPermission) {
			return errors.New("the store driver is sqlite, and this user may not open the database file where the store settings point for reading and writing, so nothing changed. " +
				"Run the command as the user strazad serve runs as, or give this user read and write access to that file")
		}
		err = openErr
	case errors.Is(err, fs.ErrNotExist):
		return errors.New("the store driver is sqlite, and no database file exists where the store settings point, so nothing changed. " + fix)
	}
	cause := err
	var pathErr *fs.PathError
	if errors.As(err, &pathErr) {
		cause = pathErr.Err
	}
	return fmt.Errorf("the store driver is sqlite, and the database file where the store settings point cannot be read (%v), so nothing changed. "+fix, cause)
}

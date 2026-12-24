package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/pressly/goose/v3"
)

// Migration 4 lets inputs play files from the media library (mode and protocol 'file') and adds
// their playlist settings. SQLite can't change a CHECK constraint in place, so the inputs table is
// rebuilt with SQLite's documented procedure: foreign keys paused on one connection, copy, swap,
// verify. A plain SQL migration can't do this: with foreign keys on, dropping the old table would
// cascade-delete every route, output and recording that points at it.
func inputsFileModeMigration() *goose.Migration {
	return goose.NewGoMigration(4,
		&goose.GoFunc{RunDB: rebuildInputsForFiles, Mode: goose.TransactionDisabled},
		&goose.GoFunc{RunDB: func(context.Context, *sql.DB) error { return nil }, Mode: goose.TransactionDisabled})
}

func rebuildInputsForFiles(ctx context.Context, db *sql.DB) (err error) {
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `PRAGMA foreign_keys=OFF`); err != nil {
		return err
	}
	defer func() {
		if _, e := conn.ExecContext(context.Background(), `PRAGMA foreign_keys=ON`); e != nil && err == nil {
			err = e
		}
	}()
	var ddl string
	if err := conn.QueryRowContext(ctx, `SELECT sql FROM sqlite_master WHERE type='table' AND name='inputs'`).Scan(&ddl); err != nil {
		return fmt.Errorf("read inputs schema: %w", err)
	}
	newDDL, err := inputsDDLWithFiles(ddl)
	if err != nil {
		return err
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()
	for _, q := range []string{
		`DROP TABLE IF EXISTS inputs_new`,
		newDDL,
		`INSERT INTO inputs_new SELECT * FROM inputs`,
		`DROP TABLE inputs`,
		`ALTER TABLE inputs_new RENAME TO inputs`,
		`ALTER TABLE inputs ADD COLUMN media_options TEXT`,
	} {
		if _, err = tx.ExecContext(ctx, q); err != nil {
			return fmt.Errorf("rebuild inputs: %w", err)
		}
	}
	rows, err := tx.QueryContext(ctx, `PRAGMA foreign_key_check`)
	if err != nil {
		return err
	}
	bad := rows.Next()
	rows.Close()
	if bad {
		err = fmt.Errorf("rebuild inputs: foreign key check failed")
		return err
	}
	return tx.Commit()
}

// inputsDDLWithFiles rewrites the inputs CREATE TABLE statement to allow mode and protocol 'file'.
func inputsDDLWithFiles(ddl string) (string, error) {
	out := ddl
	for _, r := range [][2]string{
		{"CREATE TABLE inputs (", "CREATE TABLE inputs_new ("},
		{"('push','pull','test')", "('push','pull','test','file')"},
		{"'whip','test')", "'whip','test','file')"},
	} {
		if strings.Count(out, r[0]) != 1 {
			return "", fmt.Errorf("rebuild inputs: unexpected schema (%q)", r[0])
		}
		out = strings.Replace(out, r[0], r[1], 1)
	}
	return out, nil
}

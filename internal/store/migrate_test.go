package store

import (
	"context"
	"io/fs"
	"path/filepath"
	"testing"

	"github.com/pressly/goose/v3"
)

// The inputs rebuild (migration 4) must keep every input and everything that points at one.
func TestInputsRebuildKeepsData(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	sub, _ := fs.Sub(migrations, "migrations")
	p, err := goose.NewProvider(goose.DialectSQLite3, s.DB, sub, goose.WithGoMigrations(inputsFileModeMigration()))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.UpTo(ctx, 3); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO inputs (id, name, slug, mode, protocol, created_at, updated_at) VALUES ('a','Cam','cam','push','rtmp',1,1)`,
		`INSERT INTO inputs (id, name, slug, mode, protocol, backup_input_id, created_at, updated_at, failover_enabled)
			VALUES ('b','Backup','backup','test','test','a',1,1,0)`,
		`INSERT INTO routes (id, input_id, name, created_at, updated_at) VALUES ('r','a','Passthrough',1,1)`,
		`INSERT INTO outputs (id, route_id, name, mode, protocol, created_at, updated_at) VALUES ('o','r','YT','push','rtmp',1,1)`,
	} {
		if _, err := s.DB.ExecContext(ctx, q); err != nil {
			t.Fatal(q, err)
		}
	}
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	ins, err := s.ListInputs(ctx)
	if err != nil || len(ins) != 2 {
		t.Fatalf("inputs after rebuild: %d %v", len(ins), err)
	}
	b, _ := s.GetInput(ctx, "b")
	if b.BackupInputID != "a" || b.FailoverEnabled {
		t.Fatalf("columns not kept: %+v", b)
	}
	if rts, _ := s.ListRoutes(ctx, "a"); len(rts) != 1 || rts[0].AudioMode != "replace" {
		t.Fatalf("routes after rebuild: %+v", rts)
	}
	if o, err := s.GetOutput(ctx, "o"); err != nil || o.Name != "YT" {
		t.Fatalf("output after rebuild: %v", err)
	}
	// File inputs are allowed now, and foreign keys are enforced again.
	f := &Input{ID: "f", Name: "Music", Slug: "music", Mode: "file", Protocol: "file", Enabled: true,
		MediaOptions: []byte(`{"items":["x"]}`), RecordFormat: "fmp4", RecordRotate: "session"}
	if err := s.SaveInput(ctx, f, true); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.GetInput(ctx, "f"); string(got.MediaOptions) != `{"items":["x"]}` {
		t.Fatalf("media_options not stored: %s", got.MediaOptions)
	}
	for i := 0; i < 6; i++ { // every pooled connection
		var on int
		if err := s.DB.QueryRowContext(ctx, `PRAGMA foreign_keys`).Scan(&on); err != nil || on != 1 {
			t.Fatalf("foreign keys off after migration: %d %v", on, err)
		}
	}
	if _, err := s.DB.ExecContext(ctx, `INSERT INTO routes (id, input_id, name, created_at, updated_at) VALUES ('x','nope','X',1,1)`); err == nil {
		t.Fatal("foreign key not enforced")
	}
	// Deleting an input still cascades to its routes and outputs.
	if err := s.DeleteInput(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetOutput(ctx, "o"); err == nil {
		t.Fatal("output survived its input's deletion")
	}
}

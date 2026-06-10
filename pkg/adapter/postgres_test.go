package adapter_test

import (
	"context"
	"strings"
	"testing"

	"github.com/fab-oss/foundry/pkg/adapter"
)

func TestPostgresInsertAndQuery(t *testing.T) {
	a, err := adapter.Default().Build(adapter.FacadeDatabase, "postgres", adapter.Config{
		"dsn": "postgres://localhost:5432/test",
	})
	if err != nil {
		t.Fatalf("build postgres: %v", err)
	}
	db, ok := a.(adapter.DatabaseFacade)
	if !ok {
		t.Fatalf("postgres did not satisfy DatabaseFacade")
	}
	if err := db.Ping(context.Background()); err != nil {
		t.Fatalf("ping: %v", err)
	}
	if err := db.Exec(context.Background(), "CREATE TABLE schema_migration (id text)"); err != nil {
		t.Fatalf("create: %v", err)
	}
	if err := db.Exec(context.Background(),
		"INSERT INTO schema_migration (id, layer, version) VALUES (?, ?, ?)",
		"m_1", "meta-core", "1.0.0"); err != nil {
		t.Fatalf("insert: %v", err)
	}
	rows, err := db.Query(context.Background(), "SELECT * FROM schema_migration")
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	if len(rows) != 1 || rows[0]["layer"] != "meta-core" {
		t.Errorf("rows: %+v", rows)
	}
}

func TestPostgresRequiresDSN(t *testing.T) {
	_, err := adapter.Default().Build(adapter.FacadeDatabase, "postgres", adapter.Config{})
	if err == nil || !strings.Contains(err.Error(), "dsn") {
		t.Errorf("expected DSN error, got %v", err)
	}
}

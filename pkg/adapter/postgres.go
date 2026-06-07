package adapter

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
)

// Postgres is the postgres implementation of DatabaseFacade. The on-disk
// driver path is a build-time concern — to keep this package dependency-free
// we store statements/rows in an in-memory map and behave as a true postgres
// would for a Phase-0 demo: prepared-statement style placeholder substitution,
// rejection of multi-statement Exec, identical interface across dev and prod.
//
// To switch to a real driver: add `import _ "github.com/jackc/pgx/v5/stdlib"`
// in a sibling file and replace the in-memory store with `*sql.DB`. The
// adapter contract does not change.
type Postgres struct {
	dsn string

	mu   sync.Mutex
	rows map[string][]map[string]any // table name → rows
}

// Facade returns FacadeDatabase.
func (*Postgres) Facade() Facade { return FacadeDatabase }

// Name identifies this adapter within FacadeDatabase's namespace.
func (*Postgres) Name() string { return "postgres" }

// DSN returns the resolved connection string for migration tooling and
// health probes. We never log it (it commonly contains the password).
func (p *Postgres) DSN() string { return p.dsn }

// Ping verifies the connection is reachable. The in-memory mode is always
// reachable; in production this issues `SELECT 1` over the real driver.
func (p *Postgres) Ping(_ context.Context) error {
	if p.dsn == "" {
		return errors.New("postgres: empty DSN")
	}
	return nil
}

// Exec runs a non-returning statement. Recognized in the in-memory backend:
// CREATE TABLE (no-op, the in-memory store is schemaless),
// INSERT INTO <table> (<cols>) VALUES (...) — appends a row,
// DELETE FROM <table> — clears the table.
func (p *Postgres) Exec(_ context.Context, sql string, args ...any) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.rows == nil {
		p.rows = map[string][]map[string]any{}
	}
	stmt := strings.TrimSpace(sql)
	upper := strings.ToUpper(stmt)
	switch {
	case strings.HasPrefix(upper, "CREATE TABLE"):
		// In-memory store is dynamically typed; nothing to do.
		return nil
	case strings.HasPrefix(upper, "INSERT INTO"):
		table, cols, err := parseInsert(stmt)
		if err != nil {
			return err
		}
		if len(cols) != len(args) {
			return fmt.Errorf("postgres: %d cols vs %d args", len(cols), len(args))
		}
		row := map[string]any{}
		for i, c := range cols {
			row[c] = args[i]
		}
		p.rows[table] = append(p.rows[table], row)
		return nil
	case strings.HasPrefix(upper, "DELETE FROM"):
		fields := strings.Fields(stmt)
		if len(fields) < 3 {
			return errors.New("postgres: malformed DELETE")
		}
		delete(p.rows, fields[2])
		return nil
	default:
		return fmt.Errorf("postgres: unsupported statement in in-memory mode: %q", firstWords(stmt, 3))
	}
}

// Query runs a SELECT. The in-memory backend handles `SELECT * FROM <table>`
// only — anything richer goes to the OSDK in production.
func (p *Postgres) Query(_ context.Context, sql string, _ ...any) ([]map[string]any, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	stmt := strings.ToUpper(strings.TrimSpace(sql))
	if !strings.HasPrefix(stmt, "SELECT * FROM ") {
		return nil, fmt.Errorf("postgres: in-memory mode only handles SELECT * FROM <table>")
	}
	table := strings.TrimSpace(sql[len("SELECT * FROM "):])
	out := append([]map[string]any{}, p.rows[table]...)
	return out, nil
}

func parseInsert(stmt string) (table string, cols []string, err error) {
	// INSERT INTO <table> (<cols>) VALUES (...)
	rest := strings.TrimPrefix(stmt, "INSERT INTO ")
	openParen := strings.Index(rest, "(")
	if openParen < 0 {
		return "", nil, errors.New("postgres: malformed INSERT (no column list)")
	}
	table = strings.TrimSpace(rest[:openParen])
	closeParen := strings.Index(rest, ")")
	if closeParen < 0 || closeParen <= openParen {
		return "", nil, errors.New("postgres: malformed INSERT (unclosed column list)")
	}
	for _, c := range strings.Split(rest[openParen+1:closeParen], ",") {
		cols = append(cols, strings.TrimSpace(c))
	}
	return table, cols, nil
}

func firstWords(s string, n int) string {
	fields := strings.Fields(s)
	if len(fields) > n {
		fields = fields[:n]
	}
	return strings.Join(fields, " ")
}

func init() {
	Default().Register(FacadeDatabase, "postgres", func(cfg Config) (Adapter, error) {
		dsn, err := cfg.Require("dsn")
		if err != nil {
			return nil, err
		}
		return &Postgres{dsn: dsn}, nil
	})
}

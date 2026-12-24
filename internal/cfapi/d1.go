package cfapi

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

const defaultMigrationsTable = "d1_migrations"

// D1Migration is one SQL file from a database's migrations_dir.
type D1Migration struct {
	Name string
	SQL  string
}

// LoadD1Migrations reads the .sql files in dir in Wrangler's order: by leading
// number, then by name, with unnumbered files last.
func LoadD1Migrations(dir string) ([]D1Migration, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("read D1 migrations: %w", err)
	}
	var migrations []D1Migration
	for _, entry := range entries {
		name := entry.Name()
		if !entry.Type().IsRegular() || strings.HasPrefix(name, ".") || filepath.Ext(name) != ".sql" {
			continue
		}
		sql, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return nil, fmt.Errorf("read D1 migration: %w", err)
		}
		migrations = append(migrations, D1Migration{Name: name, SQL: string(sql)})
	}
	slices.SortFunc(migrations, func(a, b D1Migration) int {
		return cmp.Or(cmp.Compare(migrationNumber(a.Name), migrationNumber(b.Name)), strings.Compare(a.Name, b.Name))
	})
	return migrations, nil
}

func migrationNumber(name string) int {
	end := strings.IndexFunc(name, func(r rune) bool { return r < '0' || r > '9' })
	if n, err := strconv.Atoi(name[:max(end, 0)]); err == nil {
		return n
	}
	return math.MaxInt
}

// ApplyD1Migrations runs the migrations the database has not recorded yet and
// returns their names. It uses Wrangler's bookkeeping table, so both tools agree
// on what has run. D1 rolls back every statement of a migration that fails.
func (c *Client) ApplyD1Migrations(ctx context.Context, databaseID, table string, migrations []D1Migration) ([]string, error) {
	if len(migrations) == 0 {
		return nil, nil
	}
	table = `"` + strings.ReplaceAll(cmp.Or(table, defaultMigrationsTable), `"`, `""`) + `"`
	if _, err := c.queryD1(ctx, databaseID, "CREATE TABLE IF NOT EXISTS "+table+`(
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	name       TEXT UNIQUE,
	applied_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP NOT NULL
);`); err != nil {
		return nil, fmt.Errorf("create D1 migrations table: %w", err)
	}
	recorded := func() ([]string, error) {
		return c.queryD1(ctx, databaseID, "SELECT name FROM "+table+" ORDER BY id")
	}
	done, err := recorded()
	if err != nil {
		return nil, fmt.Errorf("list applied D1 migrations: %w", err)
	}

	var applied []string
	for _, m := range migrations {
		if slices.Contains(done, m.Name) {
			continue
		}
		record := "\nINSERT INTO " + table + " (name) VALUES ('" + strings.ReplaceAll(m.Name, "'", "''") + "');"
		if _, err := c.queryD1(ctx, databaseID, m.SQL+record); err != nil {
			// A retry after a lost response fails because the first attempt succeeded.
			if now, listErr := recorded(); listErr != nil || !slices.Contains(now, m.Name) {
				return applied, fmt.Errorf("apply D1 migration %s: %w", m.Name, errors.Join(err, listErr))
			}
		}
		applied = append(applied, m.Name)
	}
	return applied, nil
}

// queryD1 runs sql as one transaction and returns the name column of the first result.
func (c *Client) queryD1(ctx context.Context, databaseID, sql string) ([]string, error) {
	accountID, err := c.ResolveAccountID(ctx)
	if err != nil {
		return nil, err
	}
	var out []struct {
		Results []struct {
			Name string `json:"name"`
		} `json:"results"`
	}
	apiPath := fmt.Sprintf("/accounts/%s/d1/database/%s/query", url.PathEscape(accountID), url.PathEscape(databaseID))
	if err := c.doJSON(ctx, http.MethodPost, apiPath, map[string]string{"sql": sql}, &out, nil); err != nil {
		return nil, err
	}
	var names []string
	if len(out) > 0 {
		for _, row := range out[0].Results {
			names = append(names, row.Name)
		}
	}
	return names, nil
}

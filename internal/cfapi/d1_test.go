package cfapi_test

import (
	"context"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/beint-no/sky/internal/cfapi"
)

func TestLoadD1MigrationsOrder(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"10_c.sql", "9_b.sql", "0001_a.sql", "zz.sql", ".hidden.sql", "notes.md"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("select 1;"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := cfapi.LoadD1Migrations(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, m := range got {
		names = append(names, m.Name)
	}
	if want := []string{"0001_a.sql", "9_b.sql", "10_c.sql", "zz.sql"}; !slices.Equal(names, want) {
		t.Fatalf("got %v, want %v", names, want)
	}
	if _, err := cfapi.LoadD1Migrations(filepath.Join(dir, "missing")); err == nil {
		t.Fatal("a missing migrations_dir must fail")
	}
}

func TestApplyD1Migrations(t *testing.T) {
	recorded := []string{"1_done.sql"}
	var ran []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			SQL string `json:"sql"`
		}
		_ = json.UnmarshalRead(r.Body, &body)
		fail := func() {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"success":false,"errors":[{"code":7500,"message":"SQLITE_ERROR"}]}`))
		}
		rows := []map[string]string{}
		switch {
		case strings.HasPrefix(body.SQL, "SELECT name"):
			for _, name := range recorded {
				rows = append(rows, map[string]string{"name": name})
			}
		case strings.HasPrefix(body.SQL, "broken"):
			fail()
			return
		case strings.HasPrefix(body.SQL, "lost"):
			// The first attempt went through, so the retry reports a conflict.
			recorded = append(recorded, "3_lost.sql")
			fail()
			return
		case !strings.HasPrefix(body.SQL, "CREATE TABLE IF NOT EXISTS"):
			ran = append(ran, body.SQL)
		}
		_ = json.MarshalWrite(w, map[string]any{"success": true, "result": []any{map[string]any{"results": rows}}})
	}))
	defer srv.Close()
	client := &cfapi.Client{BaseURL: srv.URL, AccountID: "a1", APIToken: "t"}

	applied, err := client.ApplyD1Migrations(context.Background(), "db", "", []cfapi.D1Migration{
		{Name: "1_done.sql", SQL: "never"}, {Name: "2_it's.sql", SQL: "new -- end"},
		{Name: "3_lost.sql", SQL: "lost"}, {Name: "4_bad.sql", SQL: "broken"}, {Name: "5_after.sql", SQL: "never"},
	})
	if err == nil || !strings.Contains(err.Error(), "4_bad.sql") {
		t.Fatalf("expected 4_bad.sql to stop the run, got %v", err)
	}
	if want := []string{"2_it's.sql", "3_lost.sql"}; !slices.Equal(applied, want) {
		t.Fatalf("applied %v, want %v", applied, want)
	}
	if len(ran) != 1 || !strings.HasSuffix(ran[0], "new -- end\nINSERT INTO \"d1_migrations\" (name) VALUES ('2_it''s.sql');") {
		t.Fatalf("unexpected statements %q", ran)
	}
}

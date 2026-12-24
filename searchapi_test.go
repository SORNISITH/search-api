package searchapi

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	dbconnector "github.com/SORNISITH/db-connector"
)

func TestSearch(t *testing.T) {
	eachDatabase(t, func(t *testing.T, db *sql.DB, dialect, table string) {
		ctx := context.Background()
		if _, err := db.Exec("CREATE TABLE " + table + " (id VARCHAR(20) PRIMARY KEY, name VARCHAR(200), brand VARCHAR(200), description TEXT, active INTEGER)"); err != nil {
			t.Fatal(err)
		}
		for _, row := range []string{
			"('a', 'Red Shoes', 'Nary', 'For running', 1)", "('b', 'Blue Shirt', 'Nary', 'Goes with red shoes', 1)",
			"('c', 'Samsung Galaxy S24', NULL, NULL, 1)", "('d', 'Red Hat', 'Old', '', 0)", "('e', 'អាវយឺតពណ៌ក្រហម', 'ខ្មែរ', '', 1)",
		} {
			if _, err := db.Exec("INSERT INTO " + table + " (id, name, brand, description, active) VALUES " + row); err != nil {
				t.Fatal(err)
			}
		}
		m := New(Config{DB: db, Dialect: dialect, Table: table, Fields: []string{"brand", "description"}, Where: "active = 1 OR active = 2"})
		for range 2 {
			if err := m.Init(); err != nil {
				t.Fatal(err)
			}
		}
		cases := map[string]string{
			"red shoes": "a b", "SHOES red": "a b", "sho": "a b", "nary": "a b", "galaxy s2": "c", "hat": "", "": "", "%": "", "' | !": "",
			"អាវយឺត": "e", "zzz": "", "alax": "c", "a'); DROP TABLE x": "", `red\' & !(`: "a b",
		}
		if dialect == "postgres" {
			cases["samsng"], cases["galxy"] = "c", "c"
		}
		for text, want := range cases {
			ids, err := m.Search(ctx, text, 10)
			if got := strings.Join(ids, " "); err != nil || got != want {
				t.Errorf("%q: %q %v, want %q", text, got, err, want)
			}
		}
		var long strings.Builder
		for i := range 90_000 {
			fmt.Fprintf(&long, "w%dក ", i)
		}
		if dialect != "mysql" { // TEXT is too small there
			if _, err := db.Exec("INSERT INTO " + table + " (id, name, brand, description, active) VALUES ('long', 'Long story', '', '" + long.String() + "', 1)"); err != nil {
				t.Fatal("a long text cannot be saved: ", err)
			}
			if ids, err := m.Search(ctx, "story w12ក", 5); err != nil || len(ids) != 1 {
				t.Error("long text: ", ids, err)
			}
		}
		if ids, _ := m.Search(ctx, "red", 1); len(ids) != 1 {
			t.Error("limit:", ids)
		}
	})
	if New(Config{DB: &sql.DB{}, Table: "a; DROP TABLE b"}).Init() == nil {
		t.Error("wrong table name accepted")
	}
}

// eachDatabase runs a test on SQLite, and on PostgreSQL and MySQL when they answer.
func eachDatabase(t *testing.T, test func(t *testing.T, db *sql.DB, dialect, table string)) {
	for name, dsn := range map[string]string{
		"sqlite":   filepath.Join(t.TempDir(), "test.db"),
		"postgres": env("DB_TEST_POSTGRES_DSN", "postgres://nzshare:nzshare@127.0.0.1:5432/nzshare?sslmode=disable"),
		"mysql":    env("DB_TEST_MYSQL_DSN", "nzshare:nzshare@tcp(127.0.0.1:3306)/nzshare?parseTime=true"),
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			db, err := dbconnector.Open(ctx, dbconnector.Config{Dialect: dbconnector.Dialect(name), DSN: dsn})
			if err != nil {
				if name == "sqlite" {
					t.Fatal(err)
				}
				t.Skip("no server: ", err)
			}
			table := fmt.Sprintf("nz_test_%d", time.Now().UnixNano()%1e10)
			t.Cleanup(func() {
				if _, err := db.DB.Exec("DROP TABLE IF EXISTS " + table); err != nil {
					t.Error(err)
				}
				db.Close()
			})
			test(t, db.DB, name, table)
		})
	}
}

func env(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

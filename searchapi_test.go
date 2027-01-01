package searchapi

import (
	"context"
	"database/sql"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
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

// The index gives the same rows as reading every row, also after changes.
func TestIndex(t *testing.T) {
	eachDatabase(t, func(t *testing.T, db *sql.DB, dialect, table string) {
		if dialect != "sqlite" {
			t.Skip("only for SQLite")
		}
		run := func(query string, args ...any) {
			t.Helper()
			if _, err := db.Exec(strings.ReplaceAll(query, "{t}", table), args...); err != nil {
				t.Fatal(query, err)
			}
		}
		run("CREATE TABLE {t} (id VARCHAR(20) PRIMARY KEY, name VARCHAR(200), brand VARCHAR(200), price INTEGER)")
		random := rand.New(rand.NewPCG(1, 2))
		word := func() string {
			words := []string{"red", "blue", "Shoes", "a", "is", "iPhone", "15", "Pro-Max", "អាវយឺត", "ក្រហម", "កាបូប", "the", "data", "Áo", "sơ", "mi", "x1", "100%", "it's", "galaxy"}
			return words[random.IntN(len(words))]
		}
		text := func() string { return word() + " " + word() + word() + " " + word() }
		for n := range 300 {
			run("INSERT INTO {t} (id, name, brand, price) VALUES (?, ?, ?, 1)", fmt.Sprint("p", n), text(), word())
		}
		fast, slow := New(Config{DB: db, Dialect: dialect, Table: table, Fields: []string{"brand"}}), New(Config{DB: db, Dialect: dialect, Table: table, Fields: []string{"brand"}})
		if err := fast.Init(); err != nil {
			t.Fatal(err)
		}
		if fast.index == "" {
			t.Fatal("no index")
		}
		same := func(when string) {
			t.Helper()
			for _, search := range []string{"red", "re", "e", "shoes blue", "hoes", "a", "is", "is red", "data", "the", "phone 15", "អាវ", "យឺត", "ក្រហម កាបូប", "15", "max", "áo", "sơ mi", "x1", "it's", "redblue", "galaxy s", "zzz", "moved", "green"} {
				want, err := slow.Search(t.Context(), search, 1000)
				if err != nil {
					t.Fatal(err)
				}
				got, err := fast.Search(t.Context(), search, 1000)
				if err != nil {
					t.Fatal(search, err)
				}
				if !slices.Equal(got, want) {
					t.Errorf("%s: %q: %d rows, want %d", when, search, len(got), len(want))
				}
			}
		}
		same("first")
		run("UPDATE {t} SET name = 'green shirt' WHERE id = 'p1'")
		run("UPDATE {t} SET brand = NULL WHERE id = 'p2'")
		run("UPDATE {t} SET id = 'moved', name = 'moved green' WHERE id = 'p3'")
		run("UPDATE {t} SET price = 2")
		run("DELETE FROM {t} WHERE id = 'p4' OR id = 'p5'")
		run("INSERT INTO {t} (id, name, brand, price) VALUES ('p4', 'green again', 'red', 1)")
		run("REPLACE INTO {t} (id, name, brand, price) VALUES ('p6', 'green replaced', 'blue', 1)")
		same("changed")
		run("DELETE FROM {t} WHERE id LIKE 'p1%'")
		run("VACUUM")
		same("vacuum")
		run("CREATE TABLE {t}_new AS SELECT * FROM {t}")
		run("DROP TABLE {t}")
		run("ALTER TABLE {t}_new RENAME TO {t}")
		run("UPDATE {t} SET name = 'green table' WHERE id = 'p20'")
		if err := fast.Init(); err != nil {
			t.Fatal(err)
		}

	})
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

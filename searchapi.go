// Package searchapi:
//
//	products := searchapi.New(searchapi.Config{DB: db.DB, Dialect: string(db.Dialect), Table: "products", Title: "name", Fields: []string{"brand", "description"}, Where: "active = 1"})
//	err := products.Init()
//	ids, err := products.Search(ctx, "red shoes", 20) // best first
//
// PostgreSQL: indexes for words, beginnings of words and typing mistakes. SQLite: index for parts of words. MySQL: LIKE.
package searchapi

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Config [Public]: settings and dependencies.
type Config struct {
	DB       *sql.DB  // required
	Dialect  string   // "sqlite" (default) | "postgres" | "mysql"
	Table    string   // required: "products"
	ID       string   // "id" (default)
	Title    string   // "name" (default), most important; typing mistakes are found here
	Fields   []string // []string{"brand", "description"}, less important
	Where    string   // "active = 1", SQL of your own code, never text of a user
	Language string   // "simple" (default, every language) | "english": "shoe" finds "shoes"; postgres only
	Fuzzy    float64  // 0.4 (default), 0 to 1: how close a word with a typing mistake must be; postgres only
}

// shortcut: a word in more than 2000 rows ranks only 2000 of them, raise it when the order matters more than speed.
const compared = 2000

// Module [Public]: searches one table.
type Module struct {
	config Config
	column string // tsvector column in PostgreSQL
	index  string // full text table in SQLite, "" = read every row
}

var (
	name     = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,50}$`)
	language = regexp.MustCompile(`^[a-z_]{1,40}$`)
)

// New [Public]: creates the module.
func New(config Config) *Module {
	if config.Dialect == "" {
		config.Dialect = "sqlite"
	}
	if config.ID == "" {
		config.ID = "id"
	}
	if config.Title == "" {
		config.Title = "name"
	}
	if config.Where == "" {
		config.Where = "1 = 1"
	}
	if config.Language == "" {
		config.Language = "simple"
	}
	if config.Fuzzy == 0 {
		config.Fuzzy = 0.4
	}
	return &Module{config: config}
}

// Init [Public]: checks the config and makes the index nz_search_..., slow only the first time.
func (m *Module) Init() error { return m.InitContext(context.Background()) }

// InitContext [Public]: Init with a time limit of your own.
func (m *Module) InitContext(ctx context.Context) error {
	c := m.config
	if c.DB == nil {
		return errors.New("search-api: DB is required")
	}
	for _, text := range append([]string{c.Table, c.ID, c.Title}, c.Fields...) {
		if !name.MatchString(text) {
			return fmt.Errorf("search-api: wrong table or column name %q", text)
		}
	}
	if !language.MatchString(c.Language) || !(c.Fuzzy > 0 && c.Fuzzy <= 1) {
		return errors.New("search-api: wrong Language or Fuzzy")
	}
	if c.Dialect != "postgres" {
		if c.Dialect == "mysql" {
			return nil // its ngram index was slower than LIKE with 200 000 rows
		}
		// Other settings give another name, so an old index is never used by mistake.
		name := fmt.Sprintf("nz_search_%x", sha256.Sum256([]byte(strings.Join(append([]string{c.Table, c.ID, c.Title}, c.Fields...), ","))))[:18]
		if err := m.indexSQLite(ctx, name); err != nil {
			if ctx.Err() != nil {
				return fmt.Errorf("search-api: %s: %w", c.Table, err)
			}
			slog.Warn("search-api: no index, every search reads all rows", "table", c.Table, "error", err)
			return nil
		}
		m.index = name
		return nil
	}
	// PostgreSQL refuses a row with too many words, so only the first letters of long texts are indexed.
	most := 150_000 / (len(c.Fields) + 1)
	vector := fmt.Sprintf("setweight(to_tsvector('%s'::regconfig, left(coalesce(%s, ''), %d)), 'A')", c.Language, c.Title, most)
	for _, field := range c.Fields {
		vector += fmt.Sprintf(" || setweight(to_tsvector('%s'::regconfig, left(coalesce(%s, ''), %d)), 'B')", c.Language, field, most)
	}
	// Other settings give another name, so an old column is never used by mistake.
	m.column = fmt.Sprintf("nz_search_%x", sha256.Sum256([]byte(vector)))[:18]
	for _, query := range []string{
		"CREATE EXTENSION IF NOT EXISTS pg_trgm",
		fmt.Sprintf("ALTER TABLE %s ADD COLUMN IF NOT EXISTS %s tsvector GENERATED ALWAYS AS (%s) STORED", c.Table, m.column, vector),
		fmt.Sprintf("CREATE INDEX IF NOT EXISTS %s_%s ON %s USING GIN (%s)", c.Table, m.column[10:], c.Table, m.column),
		fmt.Sprintf("CREATE INDEX IF NOT EXISTS %s_%s_trgm ON %s USING GIN (LOWER(%s) gin_trgm_ops)", c.Table, c.Title, c.Table, c.Title),
	} {
		if _, err := c.DB.ExecContext(ctx, query); err != nil {
			return fmt.Errorf("search-api: %s: %w", c.Table, err)
		}
	}
	return nil
}

// Search [Public]: returns the IDs of the best rows, best first; limit is 1 to 1000.
func (m *Module) Search(ctx context.Context, text string, limit int) ([]string, error) {
	words := split(text)
	if len(words) == 0 {
		return []string{}, nil
	}
	limit = max(1, min(limit, 1000))
	if m.config.Dialect != "postgres" {
		return m.like(ctx, words, limit)
	}
	c := m.config
	parts := make([]string, len(words))
	for i, word := range words {
		parts[i] = "'" + word + "':*"
	}
	ids, err := m.ids(ctx, c.DB, fmt.Sprintf("SELECT id FROM (SELECT %[1]s AS id, %[4]s AS words, q FROM %[2]s, to_tsquery('%[3]s', $1) q WHERE %[4]s @@ q AND (%[5]s) LIMIT %[7]d) found ORDER BY ts_rank(words, q) DESC, id LIMIT %[6]d", c.ID, c.Table, c.Language, m.column, c.Where, limit, compared), strings.Join(parts, " & "))
	if err != nil || len(ids) > 0 {
		return ids, err
	}
	return m.close(ctx, strings.Join(words, " "), limit)
}

// close [Private]: finds a part of a word, or a word with a typing mistake.
func (m *Module) close(ctx context.Context, text string, limit int) ([]string, error) {
	c := m.config
	tx, err := c.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	// true: only for this transaction.
	if _, err := tx.ExecContext(ctx, "SELECT set_config('pg_trgm.word_similarity_threshold', $1, true)", strconv.FormatFloat(c.Fuzzy, 'f', 3, 64)); err != nil {
		return nil, err
	}
	return m.ids(ctx, tx, fmt.Sprintf("SELECT id FROM (SELECT %[1]s AS id, LOWER(%[3]s) AS title FROM %[2]s WHERE ($1 <%% LOWER(%[3]s) OR LOWER(%[3]s) LIKE $2) AND (%[4]s) LIMIT %[6]d) found ORDER BY word_similarity($1, title) DESC, id LIMIT %[5]d", c.ID, c.Table, c.Title, c.Where, limit, compared), text, "%"+text+"%")
}

// indexSQLite [Private]: makes a full text table and three triggers that keep it right.
func (m *Module) indexSQLite(ctx context.Context, index string) error {
	c := m.config
	columns := append([]string{c.Title}, c.Fields...)
	names, news := strings.Join(columns, ", "), "new."+strings.Join(columns, ", new.")
	remove := func(row string) string {
		return fmt.Sprintf("DELETE FROM %[1]s WHERE rowid = (SELECT n FROM %[1]s_ids WHERE id = %[2]s.%[3]s);", index, row, c.ID)
	}
	// The place in the index is a number of its own: VACUUM changes the rowid of tables with text IDs.
	add := fmt.Sprintf("INSERT INTO %[1]s_ids (id) SELECT new.%[2]s WHERE NOT EXISTS (SELECT 1 FROM %[1]s_ids WHERE id = new.%[2]s); INSERT INTO %[1]s (rowid, %[3]s) SELECT n, %[4]s FROM %[1]s_ids WHERE id = new.%[2]s;", index, c.ID, names, news)
	forget := fmt.Sprintf("DELETE FROM %s_ids WHERE id = old.%s;", index, c.ID)
	tx, err := c.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// A table that was made again has no triggers, then the index starts again too.
	var triggers int
	if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM sqlite_master WHERE type = 'trigger' AND LOWER(tbl_name) = LOWER(?) AND name IN (?, ?, ?)", c.Table, index+"_i", index+"_u", index+"_d").Scan(&triggers); err != nil || triggers == 3 {
		return err
	}
	for _, query := range []string{
		"DROP TRIGGER IF EXISTS " + index + "_i", "DROP TRIGGER IF EXISTS " + index + "_u", "DROP TRIGGER IF EXISTS " + index + "_d",
		"DROP TABLE IF EXISTS " + index, "DROP TABLE IF EXISTS " + index + "_ids",
		"CREATE TABLE " + index + "_ids (n INTEGER PRIMARY KEY, id UNIQUE NOT NULL)",
		"CREATE VIRTUAL TABLE " + index + " USING fts5(" + names + ", tokenize = 'trigram')",
		fmt.Sprintf("INSERT INTO %s_ids (id) SELECT %s FROM %s", index, c.ID, c.Table),
		fmt.Sprintf("INSERT INTO %[1]s (rowid, %[2]s) SELECT i.n, t.%[3]s FROM %[1]s_ids i JOIN %[4]s t ON t.%[5]s = i.id", index, names, strings.Join(columns, ", t."), c.Table, c.ID),
		fmt.Sprintf("CREATE TRIGGER %s_i AFTER INSERT ON %s BEGIN %s %s END", index, c.Table, remove("new"), add),
		fmt.Sprintf("CREATE TRIGGER %s_u AFTER UPDATE OF %s, %s ON %s BEGIN %s %s %s %s END", index, c.ID, names, c.Table, remove("old"), forget, remove("new"), add),
		fmt.Sprintf("CREATE TRIGGER %s_d AFTER DELETE ON %s BEGIN %s %s END", index, c.Table, remove("old"), forget),
	} {
		if _, err := tx.ExecContext(ctx, query); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// like [Private]: finds rows that have every word, the title first; reads every row without an index or a word of 3 letters.
func (m *Module) like(ctx context.Context, words []string, limit int) ([]string, error) {
	c := m.config
	where, args := []string{"(" + c.Where + ")"}, []any{}
	short, long := words, []string{}
	if m.index != "" {
		short = nil
		for _, word := range words {
			if utf8.RuneCountInString(word) < 3 { // the index has parts of 3 letters
				short = append(short, word)
			} else {
				long = append(long, `"`+word+`"`)
			}
		}
	}
	if len(long) > 0 {
		where, args = append(where, fmt.Sprintf("%[1]s IN (SELECT id FROM %[2]s_ids WHERE n IN (SELECT rowid FROM %[2]s WHERE %[2]s MATCH ?))", c.ID, m.index)), append(args, strings.Join(long, " "))
	}
	for _, word := range short {
		fields := []string{}
		for _, field := range append([]string{c.Title}, c.Fields...) {
			fields, args = append(fields, "LOWER("+field+") LIKE ?"), append(args, "%"+word+"%")
		}
		where = append(where, "("+strings.Join(fields, " OR ")+")")
	}
	args = append(args, words[0]+"%", "%"+words[0]+"%")
	return m.ids(ctx, c.DB, fmt.Sprintf("SELECT %[1]s FROM %[2]s WHERE %[3]s ORDER BY CASE WHEN LOWER(%[4]s) LIKE ? THEN 0 WHEN LOWER(%[4]s) LIKE ? THEN 1 ELSE 2 END, %[1]s LIMIT %[5]d", c.ID, c.Table, strings.Join(where, " AND "), c.Title, limit), args...)
}

// ids [Private]: reads one column.
func (m *Module) ids(ctx context.Context, db interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}, query string, args ...any) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// split [Private]: returns at most 8 words in small letters, without signs that mean something in SQL searches.
func split(text string) []string {
	if letters := []rune(text); len(letters) > 200 {
		text = string(letters[:200])
	}
	words := strings.FieldsFunc(strings.ToLower(strings.ToValidUTF8(text, "")), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsMark(r) && !unicode.IsDigit(r)
	})
	return words[:min(len(words), 8)]
}

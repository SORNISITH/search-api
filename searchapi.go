// Package searchapi:
//
//	products := searchapi.New(searchapi.Config{DB: db.DB, Dialect: string(db.Dialect), Table: "products", Title: "name", Fields: []string{"brand", "description"}, Where: "active = 1"})
//	err := products.Init()
//	ids, err := products.Search(ctx, "red shoes", 20) // best first
//
// PostgreSQL: indexes for words, beginnings of words and typing mistakes. SQLite, MySQL: LIKE.
package searchapi

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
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

// Init [Public]: checks the config; PostgreSQL gets a column nz_search_... and two indexes, slow only the first time.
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

// like [Private]: finds rows that have every word, the title first.
// shortcut: reads every row, use PostgreSQL over about 50 000 rows.
func (m *Module) like(ctx context.Context, words []string, limit int) ([]string, error) {
	c := m.config
	where, args := []string{"(" + c.Where + ")"}, []any{}
	for _, word := range words {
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

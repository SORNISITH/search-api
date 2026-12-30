# search-api: Fast search in your own table

**[Example](https://sornisith.github.io/example/search-api)**

Finds rows by words, beginnings of words and words with a typing mistake, best first. It uses the search of PostgreSQL, so no other server is needed. SQLite and MySQL use a simple search.

## Configuration

```go
products := searchapi.New(searchapi.Config{
	DB: db.DB, Dialect: string(db.Dialect),
	Table: "products", Title: "name", Fields: []string{"brand", "description"}, Where: "active = 1",
})
err := products.Init() // after the table exists
ids, err := products.Search(ctx, "red shoes", 20)
```

### Config

| Field | Type | Default |
| --- | --- | --- |
| `DB` | `*sql.DB` | required |
| `Table` | `string` | required |
| `Dialect` | `string` | `"sqlite"`, `"postgres"`, `"mysql"` |
| `ID` | `string` | `"id"` |
| `Title` | `string` | `"name"`, most important column |
| `Fields` | `[]string` | none; less important columns |
| `Where` | `string` | none; SQL from your code, never text of a user |
| `Language` | `string` | `"simple"` for every language; `"english"`: `shoe` finds `shoes` |
| `Fuzzy` | `float64` | `0.4`; `1` = no typing mistakes |

## Custom

In `ecommerce`:

```go
search := searchapi.New(searchapi.Config{DB: db.DB, Dialect: string(db.Dialect), Table: "nz_shop_products", Fields: []string{"brand", "description"}})
shop := ecommerce.New(ecommerce.Config{Search: search.Search /* ... */})
err := errors.Join(shop.Init(), search.Init())
```

## API

- `searchapi.New(config Config) *Module`, `(m *Module) Init() error`, `InitContext(ctx) error`
- `Search(ctx, text string, limit int) (ids []string, err error)`: best first, 1000 at most

## Speed

200 000 products, PostgreSQL 17 on a laptop:

| Search | search-api | `LIKE` |
| --- | --- | --- |
| three words | 9 ms | 188 ms |
| typing mistake | 41 ms | 656 ms, nothing found |
| part of a code | 0.4 ms | 689 ms |
| one very common word | 9 ms | 1 ms |

## Limits

- PostgreSQL: `Init` adds a column `nz_search_...`, two indexes and the extension `pg_trgm`; the first time locks a big table for some seconds.
- Other `Fields` make a new column, delete the old one yourself.
- PostgreSQL: only the first 150 000 letters of a row are searched, shared by all `Fields`.
- Khmer has no spaces between words: the search finds the beginning of a text part, or any part of the title.
- SQLite and MySQL read every row and find no typing mistakes.

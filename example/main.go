// Demo of search-api: go run ./example, then open http://127.0.0.1:8156
package main

import (
	"database/sql"
	_ "embed"
	"html/template"
	"log"
	"net/http"

	searchapi "github.com/SORNISITH/search-api"
	themeui "github.com/SORNISITH/theme-ui"
	"github.com/gin-gonic/gin"
	_ "modernc.org/sqlite"
)

//go:embed index.html
var pageText string

var page = template.Must(template.New("page").Parse(pageText))

// check [Private]: stops the demo on a setup error.
func check(err error) {
	if err != nil {
		log.Fatal(err)
	}
}

func main() {
	db, err := sql.Open("sqlite", ":memory:")
	check(err)
	db.SetMaxOpenConns(1)
	_, err = db.Exec(`CREATE TABLE products (id TEXT PRIMARY KEY, name TEXT, brand TEXT, description TEXT, active INTEGER);
INSERT INTO products VALUES
 ('p1','Red Running Shoes','Speed','Light shoes for the road',1),
 ('p2','Blue Canvas Shoes','Comfort','Everyday shoes',1),
 ('p3','Leather Boots','Speed','Black boots',1),
 ('p4','Kids Sneakers','Comfort','Small sports shoes',1),
 ('p5','Old Shoes','Old','Not for sale',0);`)
	check(err)
	search := searchapi.New(searchapi.Config{DB: db, Dialect: "sqlite", Table: "products", Fields: []string{"brand", "description"}, Where: "active = 1"})
	check(search.Init())
	r := gin.New()
	check(themeui.New(themeui.Config{Router: r, Pick: func(c *gin.Context) themeui.Theme {
		name, _ := c.Cookie("theme")
		theme, _ := themeui.Find(name)
		return theme
	}}).Init())
	r.GET("/", func(c *gin.Context) {
		if name, set := c.GetQuery("theme"); set {
			if theme, ok := themeui.Find(name); ok {
				c.SetCookie("theme", theme.Name, 0, "/", "", false, true)
			} else {
				c.SetCookie("theme", "", -1, "/", "", false, true)
			}
			c.Redirect(http.StatusSeeOther, "/")
			return
		}
		name, _ := c.Cookie("theme")
		theme, _ := themeui.Find(name)
		c.Header("Content-Type", "text/html; charset=utf-8")
		if err := page.Execute(c.Writer, gin.H{"Themes": themeui.Themes, "Theme": theme}); err != nil {
			log.Print(err)
		}
	})
	r.GET("/api/search", func(c *gin.Context) {
		query := c.Query("q")
		ids, err := search.Search(c.Request.Context(), query, 20)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		type product struct {
			ID          string `json:"id"`
			Name        string `json:"name"`
			Brand       string `json:"brand"`
			Description string `json:"description"`
		}
		out := make([]product, 0, len(ids))
		for _, id := range ids {
			var p product
			if err := db.QueryRowContext(c.Request.Context(), `SELECT id, name, brand, description FROM products WHERE id = ?`, id).Scan(&p.ID, &p.Name, &p.Brand, &p.Description); err != nil {
				c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
				return
			}
			out = append(out, p)
		}
		c.JSON(http.StatusOK, out)
	})
	check(r.Run("127.0.0.1:8156"))
}

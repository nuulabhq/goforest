package main

import (
	"log"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/nuulabhq/goforest"
)

type input struct {
	Title string `json:"title" validate:"required"`
}
type book struct {
	ID    int    `json:"id"`
	Title string `json:"title"`
}

func newRouter() http.Handler {
	app := forest.New(nil)
	var mu sync.RWMutex
	var books []book
	r := app.Router()
	r.POST("/books", forest.StrictJSON(func(_ *forest.Ctx, in input) (book, error) {
		mu.Lock()
		defer mu.Unlock()
		b := book{len(books) + 1, in.Title}
		books = append(books, b)
		return b, nil
	})).Pipes(forest.TrimStringsPipe())
	forest.Resource(r, "/books", forest.ResourceHandlers{
		Get: func(c *forest.Ctx) error {
			id, err := strconv.Atoi(c.Param("id"))
			mu.RLock()
			defer mu.RUnlock()
			if err != nil || id <= 0 || id > len(books) {
				return forest.NotFound("book not found")
			}
			return c.OK(books[id-1])
		},
		List: forest.HandleNoBody(func(c *forest.Ctx) (forest.Page[book], error) {
			mu.RLock()
			defer mu.RUnlock()
			return forest.Paginate(c, books)
		}),
	})
	return app
}

func main() {
	s := http.Server{Addr: "127.0.0.1:8080", Handler: newRouter(), ReadHeaderTimeout: 5 * time.Second}
	log.Fatal(s.ListenAndServe())
}

package main

import (
	"crypto/subtle"
	"log"
	"os"

	"github.com/nuulabhq/goforest"
)

type PrintJob struct {
	Pages int `json:"pages" validate:"required,min=1,max=500"`
}

type Quote struct {
	Cents int `json:"cents"`
}

func newApp(key string) *forest.App {
	app := forest.New(nil)
	checkKey := forest.HeaderGuard("X-Print-Key", func(value string) bool {
		return subtle.ConstantTimeCompare([]byte(value), []byte(key)) == 1
	})
	app.Router().POST("/quotes", forest.HandleJSON(func(_ *forest.Ctx, job PrintJob) (Quote, error) {
		return Quote{Cents: 8 * job.Pages}, nil
	})).Guards(checkKey)
	return app
}

func main() {
	key := os.Getenv("PRINT_KEY")
	if key == "" {
		log.Fatal("set PRINT_KEY before starting the server")
	}
	if err := newApp(key).Listen("127.0.0.1:8080"); err != nil {
		log.Fatal(err)
	}
}

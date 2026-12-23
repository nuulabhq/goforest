package main

import (
	"context"
	"log"
	"os"
)

func main() {
	app, err := NewGroveAuthApp(context.Background(), GroveAuthConfig{
		SQLiteDSN: "file:groveauth.db?_pragma=busy_timeout(5000)",
	})
	if err != nil {
		log.Fatalf("GroveAuth init failed: %v", err)
	}
	defer app.Close(context.Background())

	addr := os.Getenv("PORT")
	if addr == "" {
		addr = ":8089"
	}
	log.Printf("GroveAuth Identity & Social OAuth2 Hub listening on %s (Docs: /docs)", addr)
	if err := app.App.Listen(addr); err != nil {
		log.Fatal(err)
	}
}

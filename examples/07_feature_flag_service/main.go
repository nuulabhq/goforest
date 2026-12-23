package main

import (
	"context"
	"log"
	"os"
)

func main() {
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		dsn = "file:canopyflags.db?_pragma=busy_timeout(5000)"
	}
	cf, err := NewCanopyFlagsApp(context.Background(), AppConfig{
		SQLiteDSN: dsn,
	})
	if err != nil {
		log.Fatalf("CanopyFlags init failed: %v", err)
	}
	defer cf.Close(context.Background())

	addr := os.Getenv("PORT")
	if addr == "" {
		addr = ":8087"
	}
	log.Printf("CanopyFlags listening on %s (Docs: /docs, Observe: /observe)", addr)
	if err := cf.App.Listen(addr); err != nil {
		log.Fatal(err)
	}
}

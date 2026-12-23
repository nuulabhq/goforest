package main

import (
	"context"
	"log"
	"os"
)

func main() {
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		dsn = "file:barkhook.db?_pragma=busy_timeout(5000)"
	}
	bh, err := NewBarkHookApp(context.Background(), AppConfig{
		SQLiteDSN: dsn,
	})
	if err != nil {
		log.Fatalf("BarkHook init failed: %v", err)
	}
	defer bh.Close(context.Background())

	addr := os.Getenv("PORT")
	if addr == "" {
		addr = ":8088"
	}
	log.Printf("BarkHook listening on %s (Ingest: POST /ingest, Docs: /docs, Observe: /observe)", addr)
	if err := bh.App.Listen(addr); err != nil {
		log.Fatal(err)
	}
}

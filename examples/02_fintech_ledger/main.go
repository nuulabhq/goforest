package main

import (
	"context"
	"log"
	"os"
)

func main() {
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		dsn = "file:oakledger.db?_pragma=busy_timeout(5000)"
	}
	ol, err := NewOakLedgerApp(context.Background(), AppConfig{
		SQLiteDSN: dsn,
	})
	if err != nil {
		log.Fatalf("OakLedger init failed: %v", err)
	}
	defer ol.Close(context.Background())

	addr := os.Getenv("PORT")
	if addr == "" {
		addr = ":8082"
	}
	log.Printf("OakLedger listening on %s (Docs: /docs)", addr)
	if err := ol.App.Listen(addr); err != nil {
		log.Fatal(err)
	}
}

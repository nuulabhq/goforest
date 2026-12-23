package main

import (
	"context"
	"log"
	"os"
)

func main() {
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		dsn = "file:timberdesk.db?_pragma=busy_timeout(5000)"
	}
	td, err := NewTimberDeskApp(context.Background(), AppConfig{
		SQLiteDSN:  dsn,
		StorageDir: "./data/storage",
	})
	if err != nil {
		log.Fatalf("TimberDesk init failed: %v", err)
	}
	defer td.Close(context.Background())

	addr := os.Getenv("PORT")
	if addr == "" {
		addr = ":8080"
	}
	log.Printf("🌲 TimberDesk listening on %s (Docs: /docs, GraphQL: /graphql, Observe: /observe)", addr)
	if err := td.App.Listen(addr); err != nil {
		log.Fatal(err)
	}
}

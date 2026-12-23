package main

import (
	"context"
	"log"
	"os"
)

func main() {
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		dsn = "file:mosscms.db?_pragma=busy_timeout(5000)"
	}
	cms, err := NewMossCMSApp(context.Background(), AppConfig{
		SQLiteDSN: dsn,
	})
	if err != nil {
		log.Fatalf("MossCMS init failed: %v", err)
	}
	defer cms.Close(context.Background())

	addr := os.Getenv("PORT")
	if addr == "" {
		addr = ":8081"
	}
	log.Printf("🌿 MossCMS listening on %s (SSR: /, RSS: /rss.xml, GraphQL: /graphql)", addr)
	if err := cms.App.Listen(addr); err != nil {
		log.Fatal(err)
	}
}

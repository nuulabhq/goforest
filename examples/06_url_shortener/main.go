package main

import (
	"context"
	"log"
	"os"
)

func main() {
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		dsn = "file:twiglink.db?_pragma=busy_timeout(5000)"
	}
	tl, err := NewTwigLinkApp(context.Background(), AppConfig{
		SQLiteDSN: dsn,
	})
	if err != nil {
		log.Fatalf("TwigLink init failed: %v", err)
	}
	defer tl.Close(context.Background())

	addr := os.Getenv("PORT")
	if addr == "" {
		addr = ":8086"
	}
	log.Printf("TwigLink listening on %s (Docs: /docs, Metrics: /metrics, Observe: /observe)", addr)
	if err := tl.App.Listen(addr); err != nil {
		log.Fatal(err)
	}
}

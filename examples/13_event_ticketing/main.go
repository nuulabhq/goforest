package main

import (
	"context"
	"log"
	"os"
)

func main() {
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		dsn = "file:sprucetix.db?_pragma=busy_timeout(5000)"
	}
	tix, err := NewSpruceTixApp(context.Background(), AppConfig{
		SQLiteDSN: dsn,
	})
	if err != nil {
		log.Fatalf("SpruceTix init failed: %v", err)
	}
	defer tix.Close(context.Background())

	addr := os.Getenv("PORT")
	if addr == "" {
		addr = ":8083"
	}
	log.Printf("🎟️  SpruceTix listening on %s", addr)
	if err := tix.App.Listen(addr); err != nil {
		log.Fatal(err)
	}
}

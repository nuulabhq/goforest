package main

import (
	"context"
	"log"
	"os"
)

func main() {
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		dsn = "file:birchboard.db?_pragma=busy_timeout(5000)"
	}
	bb, err := NewBirchBoardApp(context.Background(), AppConfig{
		SQLiteDSN: dsn,
	})
	if err != nil {
		log.Fatalf("BirchBoard init failed: %v", err)
	}
	defer bb.Close(context.Background())

	addr := os.Getenv("PORT")
	if addr == "" {
		addr = ":8084"
	}
	log.Printf("BirchBoard listening on %s (Docs: /docs, WS: /ws)", addr)
	if err := bb.App.Listen(addr); err != nil {
		log.Fatal(err)
	}
}

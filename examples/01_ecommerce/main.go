package main

import (
	"context"
	"log"
	"os"
)

func main() {
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		dsn = "file:timbercart.db?_pragma=busy_timeout(5000)"
	}
	tc, err := NewTimberCartApp(context.Background(), AppConfig{
		SQLiteDSN: dsn,
	})
	if err != nil {
		log.Fatalf("TimberCart init failed: %v", err)
	}
	defer tc.Close(context.Background())

	addr := os.Getenv("PORT")
	if addr == "" {
		addr = ":8081"
	}
	log.Printf("TimberCart listening on %s (Docs: /docs)", addr)
	if err := tc.App.Listen(addr); err != nil {
		log.Fatal(err)
	}
}

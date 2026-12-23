package main

import (
	"context"
	"log"
	"os"
)

func main() {
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		dsn = "file:cedarstay.db?_pragma=busy_timeout(5000)"
	}
	cs, err := NewCedarStayApp(context.Background(), AppConfig{
		SQLiteDSN:  dsn,
		StorageDir: "./data/cedarstay_storage",
	})
	if err != nil {
		log.Fatalf("CedarStay init failed: %v", err)
	}
	defer cs.Close(context.Background())

	addr := os.Getenv("PORT")
	if addr == "" {
		addr = ":8085"
	}
	log.Printf("CedarStay listening on %s (Docs: /docs)", addr)
	if err := cs.App.Listen(addr); err != nil {
		log.Fatal(err)
	}
}

package main

import (
	"context"
	"log"
	"os"
)

func main() {
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		dsn = "file:willowcare.db?_pragma=busy_timeout(5000)"
	}
	wc, err := NewWillowCareApp(context.Background(), AppConfig{
		SQLiteDSN: dsn,
	})
	if err != nil {
		log.Fatalf("WillowCare init failed: %v", err)
	}
	defer wc.Close(context.Background())

	addr := os.Getenv("PORT")
	if addr == "" {
		addr = ":8085"
	}
	log.Printf("🏥 WillowCare Clinic Portal listening on %s", addr)
	if err := wc.App.Listen(addr); err != nil {
		log.Fatal(err)
	}
}

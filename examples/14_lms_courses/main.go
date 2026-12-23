package main

import (
	"context"
	"log"
	"os"
)

func main() {
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		dsn = "file:alderlearn.db?_pragma=busy_timeout(5000)"
	}
	lms, err := NewAlderLearnApp(context.Background(), AppConfig{
		SQLiteDSN: dsn,
	})
	if err != nil {
		log.Fatalf("AlderLearn init failed: %v", err)
	}
	defer lms.Close(context.Background())

	addr := os.Getenv("PORT")
	if addr == "" {
		addr = ":8084"
	}
	log.Printf("🎓 AlderLearn LMS listening on %s", addr)
	if err := lms.App.Listen(addr); err != nil {
		log.Fatal(err)
	}
}

package main

import (
	"context"
	"log"
	"os"
)

func main() {
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		dsn = "file:pinecrm.db?_pragma=busy_timeout(5000)"
	}
	crm, err := NewPineCRMApp(context.Background(), AppConfig{
		SQLiteDSN: dsn,
	})
	if err != nil {
		log.Fatalf("PineCRM init failed: %v", err)
	}
	defer crm.Close(context.Background())

	addr := os.Getenv("PORT")
	if addr == "" {
		addr = ":8083"
	}
	log.Printf("PineCRM listening on %s (Docs: /docs, GraphQL: /graphql)", addr)
	if err := crm.App.Listen(addr); err != nil {
		log.Fatal(err)
	}
}

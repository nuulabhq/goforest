package main

import (
	"context"
	"log"
	"os"
)

func main() {
	app, err := NewTimberETLApp(context.Background(), "file:timberetl.db?_pragma=busy_timeout(5000)")
	if err != nil {
		log.Fatalf("TimberETL init failed: %v", err)
	}
	defer app.Close(context.Background())

	addr := os.Getenv("PORT")
	if addr == "" {
		addr = ":8088"
	}
	log.Printf("TimberETL Streaming Pipeline listening on %s (Metrics: /metrics, Docs: /docs)", addr)
	if err := app.App.Listen(addr); err != nil {
		log.Fatal(err)
	}
}

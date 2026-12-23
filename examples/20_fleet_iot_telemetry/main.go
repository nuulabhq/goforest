package main

import (
	"context"
	"log"
	"os"
)

func main() {
	app, err := NewEvergreenIoTApp(context.Background(), "file:evergreeniot.db?_pragma=busy_timeout(5000)")
	if err != nil {
		log.Fatalf("EvergreenIoT init failed: %v", err)
	}
	defer app.Close(context.Background())

	addr := os.Getenv("PORT")
	if addr == "" {
		addr = ":8090"
	}
	log.Printf("EvergreenIoT Fleet Telemetry Platform listening on %s (WS: /ws, SSE: /api/v1/alerts/stream, Docs: /docs)", addr)
	if err := app.App.Listen(addr); err != nil {
		log.Fatal(err)
	}
}

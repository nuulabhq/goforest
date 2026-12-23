package main

import (
	"context"
	"log"
	"os"
)

func main() {
	app, err := NewLumberBotApp(context.Background(), "file:lumberbot.db?_pragma=busy_timeout(5000)")
	if err != nil {
		log.Fatalf("LumberBot init failed: %v", err)
	}
	defer app.Close(context.Background())

	addr := os.Getenv("PORT")
	if addr == "" {
		addr = ":8086"
	}
	log.Printf("LumberBot AI Support Agent listening on %s (Docs: /docs, Observe: /observe)", addr)
	if err := app.App.Listen(addr); err != nil {
		log.Fatal(err)
	}
}

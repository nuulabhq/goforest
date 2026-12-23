package main

import (
	"context"
	"log"
	"os"
)

func main() {
	app, err := NewTimberOpsApp(context.Background(), "file:timberops.db?_pragma=busy_timeout(5000)", "./data")
	if err != nil {
		log.Fatalf("TimberOps init failed: %v", err)
	}
	defer app.Close(context.Background())

	addr := os.Getenv("PORT")
	if addr == "" {
		addr = ":8081"
	}
	log.Printf("🌲 TimberOps listening on %s (MCP: /mcp, Docs: /docs, Observe: /observe, TCP Microservice: %s)",
		addr, app.QuotaSvc.Transport.Addr())
	if err := app.App.Listen(addr); err != nil {
		log.Fatal(err)
	}
}

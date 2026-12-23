package main

import (
	"context"
	"log"
	"os"
)

func main() {
	app, err := NewSequoiaRAGApp(context.Background(), "file:sequoiarag.db?_pragma=busy_timeout(5000)")
	if err != nil {
		log.Fatalf("SequoiaRAG init failed: %v", err)
	}
	defer app.Close(context.Background())

	addr := os.Getenv("PORT")
	if addr == "" {
		addr = ":8087"
	}
	log.Printf("SequoiaRAG Document Intelligence Hub listening on %s (MCP: /mcp, Docs: /docs)", addr)
	if err := app.App.Listen(addr); err != nil {
		log.Fatal(err)
	}
}

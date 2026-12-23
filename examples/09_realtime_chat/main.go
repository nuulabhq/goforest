package main

import (
	"context"
	"log"
	"os"
)

func main() {
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		dsn = "file:hollowchat.db?_pragma=busy_timeout(5000)"
	}
	hc, err := NewHollowChatApp(context.Background(), AppConfig{
		SQLiteDSN: dsn,
	})
	if err != nil {
		log.Fatalf("HollowChat init failed: %v", err)
	}
	defer hc.Close(context.Background())

	addr := os.Getenv("PORT")
	if addr == "" {
		addr = ":8089"
	}
	log.Printf("HollowChat listening on %s (WS: /ws, Docs: /docs, Observe: /observe)", addr)
	if err := hc.App.Listen(addr); err != nil {
		log.Fatal(err)
	}
}

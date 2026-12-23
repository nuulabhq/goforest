package main

import (
	"context"
	"log"
	"os"
)

func main() {
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		dsn = "file:redwoodvault.db?_pragma=busy_timeout(5000)"
	}
	vault, err := NewRedwoodVaultApp(context.Background(), AppConfig{
		SQLiteDSN: dsn,
		LocalDir:  "./data/redwood_vault",
	})
	if err != nil {
		log.Fatalf("RedwoodVault init failed: %v", err)
	}
	defer vault.Close(context.Background())

	addr := os.Getenv("PORT")
	if addr == "" {
		addr = ":8082"
	}
	log.Printf("🔐 RedwoodVault listening on %s", addr)
	if err := vault.App.Listen(addr); err != nil {
		log.Fatal(err)
	}
}

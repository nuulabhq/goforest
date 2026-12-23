package main

import (
	"context"
	"log"
	"os"
)

func main() {
	fe, err := NewForestEdgeApp(context.Background(), AppConfig{
		PricingBaseURL: os.Getenv("PRICING_BASE_URL"),
	})
	if err != nil {
		log.Fatalf("ForestEdge init failed: %v", err)
	}
	defer fe.Close(context.Background())

	addr := os.Getenv("PORT")
	if addr == "" {
		addr = ":8090"
	}
	log.Printf("ForestEdge Gateway listening on %s (Users TCP: %s, Orders gRPC: %s)", addr, fe.UsersSvc.Transport.Addr(), fe.OrdersSvc.Transport.Addr())
	if err := fe.App.Listen(addr); err != nil {
		log.Fatal(err)
	}
}

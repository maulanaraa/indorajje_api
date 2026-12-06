package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"time"

	"indoraajje-api/internal/config"
	"indoraajje-api/internal/database"
)

func main() {
	dir := flag.String("dir", "migrations", "path to SQL migrations directory")
	baseline := flag.Bool("baseline", false, "mark pending migrations as applied without executing SQL")
	flag.Parse()

	cfg := config.Load()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	pool, err := database.NewPostgresPool(ctx, cfg.DatabaseURL, 2)
	if err != nil {
		log.Fatalf("connect postgres: %v", err)
	}
	defer pool.Close()

	applied, err := database.RunMigrations(ctx, pool, *dir, *baseline)
	if err != nil {
		log.Fatalf("migration failed: %v", err)
	}

	if len(applied) == 0 {
		fmt.Println("schema_migrations: up to date (0 pending)")
		return
	}

	mode := "applied"
	if *baseline {
		mode = "baselined"
	}
	for _, v := range applied {
		fmt.Printf("schema_migrations %s: %s\n", mode, v)
	}
}

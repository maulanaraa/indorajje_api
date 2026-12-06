package handler

import (
	"context"
	"net/http"
	"sync"

	"indoraajje-api/internal/config"
	"indoraajje-api/internal/database"
	"indoraajje-api/internal/server"

	"github.com/gin-gonic/gin"
)

var (
	initOnce sync.Once
	router   *gin.Engine
	initErr  error
)

func getRouter() (*gin.Engine, error) {
	initOnce.Do(func() {
		cfg := config.Load()
		if cfg.DBMaxConns > 5 {
			cfg.DBMaxConns = 5
		}
		pool, err := database.NewPostgresPool(context.Background(), cfg.DatabaseURL, cfg.DBMaxConns)
		if err != nil {
			initErr = err
			return
		}
		// Skip EnsureSuperAdmin/EnsureTariffs on serverless cold starts to avoid DB connection spikes;
		// cmd/api/main.go and cmd/migrate handle seeding and schema migrations.
		router = server.SetupRouter(cfg, pool)
	})
	return router, initErr
}

// Handler is the Vercel Go Serverless Function entrypoint.
func Handler(w http.ResponseWriter, r *http.Request) {
	rtr, err := getRouter()
	if err != nil {
		http.Error(w, "database connection failed", http.StatusServiceUnavailable)
		return
	}
	rtr.ServeHTTP(w, r)
}

package handler

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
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
		database.EnsureSuperAdmin(context.Background(), pool, cfg.SeedSuperAdminEmail, cfg.SeedSuperAdminPassword)
		database.EnsureTariffs(context.Background(), pool)
		router = server.SetupRouter(cfg, pool)
	})
	return router, initErr
}

// Handler is the Vercel Go Serverless Function entrypoint.
func Handler(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("__debug") == "1" {
		fmt.Fprintf(w, "Path=%q RawPath=%q RawQuery=%q RequestURI=%q", r.URL.Path, r.URL.RawPath, r.URL.RawQuery, r.RequestURI)
		return
	}
	if p := r.URL.Query().Get("__path"); p != "" {
		if !strings.HasPrefix(p, "/") {
			p = "/" + p
		}
		q := r.URL.Query()
		q.Del("__path")
		r.URL.Path = p
		r.URL.RawPath = ""
		r.URL.RawQuery = q.Encode()
	} else if r.RequestURI != "" && !strings.HasPrefix(r.RequestURI, "/api/index") {
		if u, err := url.ParseRequestURI(r.RequestURI); err == nil {
			r.URL.Path = u.Path
			r.URL.RawPath = ""
		}
	}
	rtr, err := getRouter()
	if err != nil {
		http.Error(w, "database connection failed", http.StatusServiceUnavailable)
		return
	}
	rtr.ServeHTTP(w, r)
}

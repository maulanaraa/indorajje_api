package config

import (
	"log"
	"os"
	"strconv"
	"strings"

	"github.com/joho/godotenv"
)

type Config struct {
	AppEnv                 string
	AppBaseURL             string
	Port                   string
	DatabaseURL            string
	DBMaxConns             int32
	RedisURL               string
	JWTAccessSecret        string
	JWTRefreshSecret       string
	CORSAllowedOrigins     []string
	BrevoAPIKey            string
	BrevoSenderEmail       string
	BrevoSenderName        string
	GoogleClientID         string
	SeedSuperAdminEmail    string
	SeedSuperAdminPassword string
	R2AccountID            string
	R2AccessKeyID          string
	R2SecretAccessKey      string
	R2BucketName           string
	SupabaseURL            string
	SupabaseSecretKey      string
	SupabaseBucket         string
	DHLAPIKey              string
	Track17APIKey          string
}

func Load() Config {
	_ = godotenv.Load()

	maxConns := int32(25)
	if raw := os.Getenv("DB_MAX_CONNS"); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed > 0 {
			maxConns = int32(parsed)
		}
	}

	originsRaw := getEnv("CORS_ALLOWED_ORIGINS", "http://localhost:3000")
	var origins []string
	for _, o := range strings.Split(originsRaw, ",") {
		trimmed := strings.TrimSpace(o)
		if trimmed != "" {
			origins = append(origins, trimmed)
		}
	}

	cfg := Config{
		AppEnv:                 getEnv("APP_ENV", "development"),
		AppBaseURL:             strings.TrimRight(getEnv("APP_BASE_URL", "http://localhost:3000"), "/"),
		Port:                   getEnv("PORT", "8080"),
		DatabaseURL:            getEnv("DATABASE_URL", "postgres://indoraajje:indoraajje_secret@localhost:5432/indoraajje?sslmode=disable"),
		DBMaxConns:             maxConns,
		RedisURL:               getEnv("REDIS_URL", "redis://localhost:6379/0"),
		JWTAccessSecret:        getEnv("JWT_ACCESS_SECRET", "dev-access-secret-change-in-prod"),
		JWTRefreshSecret:       getEnv("JWT_REFRESH_SECRET", "dev-refresh-secret-change-in-prod"),
		CORSAllowedOrigins:     origins,
		BrevoAPIKey:            os.Getenv("BREVO_API_KEY"),
		BrevoSenderEmail:       getEnv("BREVO_SENDER_EMAIL", "info@indoraajje.id"),
		BrevoSenderName:        getEnv("BREVO_SENDER_NAME", "IndoRaajje"),
		GoogleClientID:         os.Getenv("GOOGLE_CLIENT_ID"),
		SeedSuperAdminEmail:    os.Getenv("SEED_SUPERADMIN_EMAIL"),
		SeedSuperAdminPassword: os.Getenv("SEED_SUPERADMIN_PASSWORD"),
		R2AccountID:            os.Getenv("R2_ACCOUNT_ID"),
		R2AccessKeyID:          os.Getenv("R2_ACCESS_KEY_ID"),
		R2SecretAccessKey:      os.Getenv("R2_SECRET_ACCESS_KEY"),
		R2BucketName:           getEnv("R2_BUCKET_NAME", "indoraajje-private"),
		SupabaseURL:            strings.TrimRight(os.Getenv("SUPABASE_URL"), "/"),
		SupabaseSecretKey:      os.Getenv("SUPABASE_SECRET_KEY"),
		SupabaseBucket:         getEnv("SUPABASE_STORAGE_BUCKET", "indoraajje-private"),
		DHLAPIKey:              os.Getenv("DHL_API_KEY"),
		Track17APIKey:          os.Getenv("TRACK17_API_KEY"),
	}

	if strings.EqualFold(cfg.AppEnv, "production") {
		if strings.TrimSpace(cfg.JWTAccessSecret) == "" || cfg.JWTAccessSecret == "dev-access-secret-change-in-prod" {
			log.Fatalf("JWT_ACCESS_SECRET must be set to a non-default secret in production")
		}
	}

	return cfg
}

func getEnv(key, fallback string) string {
	if val := os.Getenv(key); val != "" {
		return val
	}
	return fallback
}

package database

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/crypto/bcrypt"
)

//go:embed official-pricelist.json
var officialPricelistJSON []byte

// EnsureSuperAdmin creates the initial SUPER_ADMIN account from env if none exists yet.
func EnsureSuperAdmin(ctx context.Context, db *pgxpool.Pool, email, password string) {
	email = strings.ToLower(strings.TrimSpace(email))
	if email == "" || len(password) < 8 {
		return
	}

	qCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	var count int
	if err := db.QueryRow(qCtx, `SELECT COUNT(*) FROM users WHERE role = 'SUPER_ADMIN' AND deleted_at IS NULL`).Scan(&count); err != nil {
		log.Printf("warn: failed checking SUPER_ADMIN: %v", err)
		return
	}
	if count > 0 {
		return
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		log.Printf("warn: failed hashing SUPER_ADMIN password: %v", err)
		return
	}

	_, err = db.Exec(qCtx, `
		INSERT INTO users (suite_no, name, email, phone, password_hash, auth_provider, role, verified, active)
		VALUES ('STAFF-001', 'Super Admin', $1, '', $2, 'LOCAL', 'SUPER_ADMIN', TRUE, TRUE)
		ON CONFLICT (email) DO NOTHING
	`, email, string(hash))
	if err != nil {
		log.Printf("warn: failed seeding SUPER_ADMIN: %v", err)
		return
	}
	log.Printf("seeded initial SUPER_ADMIN account: %s", email)
}

// EnsureTariffs seeds official DHL, EMS, and Redbox tariffs from official-pricelist.json if tariffs table is empty.
func EnsureTariffs(ctx context.Context, db *pgxpool.Pool) {
	qCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	var count int
	if err := db.QueryRow(qCtx, `SELECT COUNT(*) FROM tariffs`).Scan(&count); err != nil {
		log.Printf("warn: failed checking tariffs: %v", err)
		return
	}
	if count > 0 {
		return
	}

	var pl struct {
		Countries []struct {
			Code string `json:"code"`
			Name string `json:"name"`
		} `json:"countries"`
		ExpressZones    map[string]int       `json:"expressZones"`
		ExpressDocument map[string][]float64 `json:"expressDocument"`
		ExpressPackage  map[string][]float64 `json:"expressPackage"`
		EmsRates        map[string]struct {
			FirstKgIdr     float64 `json:"firstKgIdr"`
			AddOnHalfKgIdr float64 `json:"addOnHalfKgIdr"`
		} `json:"emsRates"`
		GoosendRates map[string]struct {
			Brackets map[string]float64 `json:"brackets"`
		} `json:"goosendRates"`
	}
	if err := json.Unmarshal(officialPricelistJSON, &pl); err != nil {
		log.Printf("warn: failed parsing official-pricelist.json: %v", err)
		return
	}

	countryNames := make(map[string]string, len(pl.Countries))
	for _, c := range pl.Countries {
		countryNames[c.Code] = c.Name
	}

	batch := &pgx.Batch{}
	const insertSQL = `
		INSERT INTO tariffs (country_code, country_name, zone, courier, package_type, weight_kg, price_idr, addon_half_kg_idr, eta_days, active)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, TRUE)
	`

	for code, zone := range pl.ExpressZones {
		name := countryNames[code]
		if name == "" {
			name = code
		}
		zKey := fmt.Sprintf("%d", zone)
		for i, price := range pl.ExpressDocument[zKey] {
			batch.Queue(insertSQL, code, name, zone, "DHL", "DOCUMENT", float64(i+1)*0.5, price, nil, "1-6 days")
		}
		for i, price := range pl.ExpressPackage[zKey] {
			batch.Queue(insertSQL, code, name, zone, "DHL", "PACKAGE", float64(i+1)*0.5, price, nil, "1-6 days")
		}
	}

	for code, ems := range pl.EmsRates {
		name := countryNames[code]
		if name == "" {
			name = code
		}
		batch.Queue(insertSQL, code, name, nil, "EMS", "PACKAGE", 1.0, ems.FirstKgIdr, ems.AddOnHalfKgIdr, "5-10 days")
	}

	// Goorita Send difokuskan khusus untuk tujuan Australia (AU)
	if auEntry, ok := pl.GoosendRates["AUSTRALIA"]; ok {
		for wKey, price := range auEntry.Brackets {
			var kg float64
			if _, err := fmt.Sscanf(wKey, "%f", &kg); err == nil && kg > 0 {
				batch.Queue(insertSQL, "AU", "Australia", nil, "GOORITA", "PACKAGE", kg, price, nil, "5-10 days")
			}
		}
	}

	// Redbox batch rates for Maldives (10, 20, 30 kg tiers)
	for _, rb := range []struct {
		kg  float64
		idr float64
	}{
		{10, 1750000},
		{20, 3300000},
		{30, 4650000},
	} {
		batch.Queue(insertSQL, "MV", "Maldives", nil, "REDBOX", "PACKAGE", rb.kg, rb.idr, nil, "Redbox")
	}

	br := db.SendBatch(qCtx, batch)
	defer br.Close()
	for i := 0; i < batch.Len(); i++ {
		if _, err := br.Exec(); err != nil {
			log.Printf("warn: failed seeding tariff row %d: %v", i, err)
			return
		}
	}
	log.Printf("seeded %d official tariff rows into tariffs table", batch.Len())
}

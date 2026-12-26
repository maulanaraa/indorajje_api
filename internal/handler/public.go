package handler

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"indoraajje-api/internal/service"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type PublicHandler struct {
	db       *pgxpool.Pool
	tracking *service.TrackingService
}

func NewPublicHandler(db *pgxpool.Pool, tracking *service.TrackingService) *PublicHandler {
	return &PublicHandler{db: db, tracking: tracking}
}

func (h *PublicHandler) ListRates(c *gin.Context) {
	country := strings.ToUpper(strings.TrimSpace(c.Query("countryCode")))
	courier := strings.ToUpper(strings.TrimSpace(c.Query("courier")))

	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	rows, err := h.db.Query(ctx, `
		SELECT id::text, country_code, country_name, zone, courier, package_type,
		       weight_kg::float8, band_start_kg::float8, band_end_kg::float8,
		       price_idr::float8, is_flat, addon_half_kg_idr::float8, eta_days
		FROM tariffs
		WHERE active = TRUE
		  AND ($1 = '' OR country_code = $1)
		  AND ($2 = '' OR courier = $2)
		ORDER BY country_name ASC, courier ASC, COALESCE(band_start_kg, weight_kg) ASC, weight_kg ASC
		LIMIT 3000
	`, country, courier)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}
	defer rows.Close()

	type rateDTO struct {
		ID             string   `json:"id"`
		CountryCode    string   `json:"countryCode"`
		CountryName    string   `json:"countryName"`
		Zone           *int     `json:"zone,omitempty"`
		Courier        string   `json:"courier"`
		PackageType    string   `json:"packageType"`
		WeightKg       float64  `json:"weightKg"`
		BandStartKg    *float64 `json:"bandStartKg,omitempty"`
		BandEndKg      *float64 `json:"bandEndKg,omitempty"`
		PriceIdr       float64  `json:"priceIdr"`
		IsFlat         bool     `json:"isFlat"`
		AddOnHalfKgIdr *float64 `json:"addOnHalfKgIdr,omitempty"`
		EtaDays        string   `json:"etaDays"`
	}
	items := []rateDTO{}
	for rows.Next() {
		var r rateDTO
		if err := rows.Scan(&r.ID, &r.CountryCode, &r.CountryName, &r.Zone, &r.Courier,
			&r.PackageType, &r.WeightKg, &r.BandStartKg, &r.BandEndKg, &r.PriceIdr, &r.IsFlat, &r.AddOnHalfKgIdr, &r.EtaDays); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "scan error"})
			return
		}
		items = append(items, r)
	}

	c.Header("Cache-Control", "public, s-maxage=300, stale-while-revalidate=600")
	c.JSON(http.StatusOK, gin.H{"rates": items})
}

// TrackShipment returns PII-masked tracking status + cached checkpoints (never exposes full address/phone/email/invoice).
func (h *PublicHandler) TrackShipment(c *gin.Context) {
	code := strings.TrimSpace(c.Param("code"))
	if code == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "tracking code is required"})
		return
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 8*time.Second)
	defer cancel()

	var shipmentID, trackingCode, courier, courierAwb, toCountry, destCity, recipientName string
	var totalWeightKg float64
	var pieces int
	err := h.db.QueryRow(ctx, `
		SELECT s.id::text, s.tracking_code, s.courier, s.courier_awb, s.to_country,
		       a.city, u.name, s.total_weight_kg, COUNT(sp.package_id)::int
		FROM shipments s
		JOIN users u ON u.id = s.user_id
		JOIN customer_addresses a ON a.id = s.address_id
		LEFT JOIN shipment_packages sp ON sp.shipment_id = s.id
		WHERE (LOWER(s.tracking_code) = LOWER($1) OR LOWER(s.courier_awb) = LOWER($1))
		  AND s.deleted_at IS NULL
		GROUP BY s.id, a.city, u.name
		LIMIT 1
	`, code).Scan(&shipmentID, &trackingCode, &courier, &courierAwb, &toCountry, &destCity, &recipientName, &totalWeightKg, &pieces)
	if errors.Is(err, pgx.ErrNoRows) {
		c.JSON(http.StatusNotFound, gin.H{"error": "tracking code not found"})
		return
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}

	type checkpointDTO struct {
		ID           string    `json:"id"`
		TimestampUtc time.Time `json:"timestampUtc"`
		Location     string    `json:"location"`
		Status       string    `json:"status"`
		Description  string    `json:"description"`
	}

	loadEvents := func() ([]checkpointDTO, time.Time, error) {
		rows, qErr := h.db.Query(ctx, `
			SELECT id::text, timestamp_utc, location, status, description
			FROM tracking_events
			WHERE shipment_id = $1
			ORDER BY timestamp_utc DESC
		`, shipmentID)
		if qErr != nil {
			return nil, time.Time{}, qErr
		}
		defer rows.Close()

		var list []checkpointDTO
		var latest time.Time
		for rows.Next() {
			var ev checkpointDTO
			if sErr := rows.Scan(&ev.ID, &ev.TimestampUtc, &ev.Location, &ev.Status, &ev.Description); sErr == nil {
				if latest.IsZero() {
					latest = ev.TimestampUtc
				}
				list = append(list, ev)
			}
		}
		return list, latest, nil
	}

	checkpoints, latestSync, err := loadEvents()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed loading tracking events"})
		return
	}

	currentStatus := "WAREHOUSE_RECEIVED"
	if len(checkpoints) > 0 {
		currentStatus = checkpoints[0].Status
	}

	// Refresh from external DHL / 17TRACK API only if cache > 15m and not DELIVERED
	if currentStatus != "DELIVERED" && courierAwb != "" && (latestSync.IsZero() || time.Since(latestSync) > 15*time.Minute) {
		var fresh []service.CourierCheckpoint
		switch courier {
		case "DHL":
			fresh, _ = h.tracking.FetchDHL(ctx, courierAwb)
		case "EMS":
			fresh, _ = h.tracking.Fetch17Track(ctx, courierAwb)
		}
		if len(fresh) > 0 {
			timestamps := make([]time.Time, len(fresh))
			locations := make([]string, len(fresh))
			statuses := make([]string, len(fresh))
			descriptions := make([]string, len(fresh))
			sources := make([]string, len(fresh))
			for i, f := range fresh {
				timestamps[i] = f.Timestamp
				locations[i] = f.Location
				statuses[i] = f.Status
				descriptions[i] = f.Description
				sources[i] = f.Source
			}
			_, _ = h.db.Exec(ctx, `
				INSERT INTO tracking_events (shipment_id, timestamp_utc, location, status, description, source)
				SELECT $1::uuid, t.ts, t.loc, t.st, t.descr, t.src
				FROM UNNEST($2::timestamptz[], $3::text[], $4::text[], $5::text[], $6::text[])
				     AS t(ts, loc, st, descr, src)
				WHERE NOT EXISTS (
					SELECT 1 FROM tracking_events te
					WHERE te.shipment_id = $1::uuid AND te.timestamp_utc = t.ts AND te.description = t.descr
				)
			`, shipmentID, timestamps, locations, statuses, descriptions, sources)
			checkpoints, latestSync, _ = loadEvents()
			if len(checkpoints) > 0 {
				currentStatus = checkpoints[0].Status
			}
		}
	}

	if checkpoints == nil {
		checkpoints = []checkpointDTO{}
	}
	if latestSync.IsZero() {
		latestSync = time.Now().UTC()
	}

	c.JSON(http.StatusOK, gin.H{
		"trackingCode":       trackingCode,
		"courier":            courier,
		"courierAwb":         courierAwb,
		"originCountry":      "Indonesia",
		"destinationCountry": toCountry,
		"destinationCity":    destCity,
		"recipientMasked":    service.MaskRecipientName(recipientName),
		"weightKg":           totalWeightKg,
		"pieces":             pieces,
		"currentStatus":      currentStatus,
		"lastSyncedAt":       latestSync,
		"checkpoints":        checkpoints,
	})
}

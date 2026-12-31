package handler

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"
)

type AdminWiringHandler struct {
	db *pgxpool.Pool
}

func NewAdminWiringHandler(db *pgxpool.Pool) *AdminWiringHandler {
	return &AdminWiringHandler{db: db}
}

// ==================== PACKAGE CHARGES & LOGS ====================

func (h *AdminWiringHandler) GetPackageExtras(c *gin.Context) {
	pkgID := c.Param("id")
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	type chargeDTO struct {
		ID     string  `json:"id"`
		Label  string  `json:"label"`
		Amount float64 `json:"amount"`
	}
	charges := []chargeDTO{}
	if rows, err := h.db.Query(ctx, `
		SELECT id::text, label, amount_usd
		FROM package_charges
		WHERE package_id = $1::uuid
		ORDER BY created_at DESC
	`, pkgID); err == nil {
		defer rows.Close()
		for rows.Next() {
			var ch chargeDTO
			if rows.Scan(&ch.ID, &ch.Label, &ch.Amount) == nil {
				charges = append(charges, ch)
			}
		}
	}

	logs := h.queryEntityLogs(ctx, "PACKAGE", pkgID)
	c.JSON(http.StatusOK, gin.H{"charges": charges, "logs": logs})
}

func (h *AdminWiringHandler) AddPackageCharge(c *gin.Context) {
	pkgID := c.Param("id")
	var req struct {
		Label  string  `json:"label" binding:"required,min=2,max=120"`
		Amount float64 `json:"amount" binding:"gt=0"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid charge payload"})
		return
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	var id string
	if err := h.db.QueryRow(ctx, `
		INSERT INTO package_charges (package_id, label, amount_usd)
		VALUES ($1::uuid, $2, $3)
		RETURNING id::text
	`, pkgID, strings.TrimSpace(req.Label), req.Amount).Scan(&id); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed adding charge"})
		return
	}
	c.JSON(http.StatusCreated, gin.H{"id": id, "label": strings.TrimSpace(req.Label), "amount": req.Amount})
}

func (h *AdminWiringHandler) AddPackageLog(c *gin.Context) {
	h.insertEntityLog(c, "PACKAGE", c.Param("id"))
}

// ==================== SHIPMENT LOGS ====================

func (h *AdminWiringHandler) GetShipmentLogs(c *gin.Context) {
	shipmentID := c.Param("id")
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	logs := h.queryEntityLogs(ctx, "SHIPMENT", shipmentID)
	c.JSON(http.StatusOK, gin.H{"logs": logs})
}

func (h *AdminWiringHandler) AddShipmentLog(c *gin.Context) {
	h.insertEntityLog(c, "SHIPMENT", c.Param("id"))
}

type entityLogDTO struct {
	ID       string    `json:"id"`
	Title    string    `json:"title"`
	Message  string    `json:"message"`
	User     string    `json:"user"`
	At       time.Time `json:"at"`
	Resolved bool      `json:"resolved"`
}

func (h *AdminWiringHandler) queryEntityLogs(ctx context.Context, entityType, entityID string) []entityLogDTO {
	logs := []entityLogDTO{}
	rows, err := h.db.Query(ctx, `
		SELECT a.id::text, a.action, COALESCE(a.after_data->>'message', ''),
		       COALESCE(u.name, 'Admin'), a.created_at
		FROM audit_logs a
		LEFT JOIN users u ON u.id = a.actor_user_id
		WHERE a.entity_type = $1 AND a.entity_id::text = $2
		ORDER BY a.created_at DESC
		LIMIT 50
	`, entityType, entityID)
	if err != nil {
		return logs
	}
	defer rows.Close()
	for rows.Next() {
		var l entityLogDTO
		if rows.Scan(&l.ID, &l.Title, &l.Message, &l.User, &l.At) == nil {
			logs = append(logs, l)
		}
	}
	return logs
}

func (h *AdminWiringHandler) insertEntityLog(c *gin.Context, entityType, entityID string) {
	actorID := c.GetString("userID")
	var req struct {
		Title   string `json:"title" binding:"required,min=2,max=120"`
		Message string `json:"message" binding:"max=500"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid log payload"})
		return
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	afterJSON, _ := json.Marshal(map[string]string{"message": strings.TrimSpace(req.Message)})
	var id string
	var createdAt time.Time
	if err := h.db.QueryRow(ctx, `
		INSERT INTO audit_logs (actor_user_id, action, entity_type, entity_id, after_data)
		VALUES ($1::uuid, $2, $3, $4::uuid, $5::jsonb)
		RETURNING id::text, created_at
	`, actorID, strings.TrimSpace(req.Title), entityType, entityID, string(afterJSON)).Scan(&id, &createdAt); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed saving log"})
		return
	}

	c.JSON(http.StatusCreated, gin.H{
		"id":      id,
		"title":   strings.TrimSpace(req.Title),
		"message": strings.TrimSpace(req.Message),
		"at":      createdAt,
	})
}

// ==================== MASTER TARIFFS & EXTRA CHARGES ====================

func (h *AdminWiringHandler) ListTariffs(c *gin.Context) {
	q := strings.TrimSpace(c.Query("q"))
	courier := strings.ToUpper(strings.TrimSpace(c.Query("courier")))

	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	rows, err := h.db.Query(ctx, `
		SELECT id::text, country_code, country_name, courier, package_type,
		       weight_kg::float8, band_start_kg::float8, band_end_kg::float8,
		       price_idr::float8, is_flat, eta_days, active
		FROM tariffs
		WHERE ($1 = '' OR country_name ILIKE '%' || $1 || '%' OR country_code ILIKE $1 || '%')
		  AND ($2 = '' OR courier = $2)
		ORDER BY country_name ASC, courier ASC, package_type ASC, COALESCE(band_start_kg, weight_kg) ASC, weight_kg ASC
		LIMIT 3000
	`, q, courier)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}
	defer rows.Close()

	type rowDTO struct {
		ID          string   `json:"id"`
		CountryCode string   `json:"countryCode"`
		Country     string   `json:"country"`
		Courier     string   `json:"courier"`
		PackageType string   `json:"packageType"`
		WeightKg    float64  `json:"weightKg"`
		BandStartKg *float64 `json:"bandStartKg"`
		BandEndKg   *float64 `json:"bandEndKg"`
		RateIdr     float64  `json:"rateIdr"`
		IsFlat      bool     `json:"isFlat"`
		EtaDays     string   `json:"etaDays"`
		Active      bool     `json:"active"`
	}
	items := []rowDTO{}
	for rows.Next() {
		var r rowDTO
		if rows.Scan(&r.ID, &r.CountryCode, &r.Country, &r.Courier, &r.PackageType,
			&r.WeightKg, &r.BandStartKg, &r.BandEndKg, &r.RateIdr, &r.IsFlat, &r.EtaDays, &r.Active) == nil {
			items = append(items, r)
		}
	}
	c.JSON(http.StatusOK, gin.H{"tariffs": items})
}

func (h *AdminWiringHandler) CreateTariff(c *gin.Context) {
	var req struct {
		CountryCode string  `json:"countryCode" binding:"required,min=2,max=4"`
		CountryName string  `json:"countryName" binding:"required,min=2,max=80"`
		Courier     string  `json:"courier" binding:"required,min=2,max=40"`
		PackageType string  `json:"packageType"`
		WeightKg    float64 `json:"weightKg" binding:"gt=0"`
		PriceIdr    float64 `json:"priceIdr" binding:"gt=0"`
		EtaDays     string  `json:"etaDays" binding:"required,min=1,max=40"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid tariff payload"})
		return
	}

	courier := strings.ToUpper(strings.TrimSpace(req.Courier))
	pkgType := strings.ToUpper(strings.TrimSpace(req.PackageType))
	if pkgType != "DOCUMENT" {
		pkgType = "PACKAGE"
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	var id string
	if err := h.db.QueryRow(ctx, `
		INSERT INTO tariffs (country_code, country_name, courier, package_type, weight_kg, price_idr, eta_days, active)
		VALUES ($1, $2, $3, $4, $5, $6, $7, TRUE)
		RETURNING id::text
	`, strings.ToUpper(strings.TrimSpace(req.CountryCode)), strings.TrimSpace(req.CountryName),
		courier, pkgType, req.WeightKg, req.PriceIdr, strings.TrimSpace(req.EtaDays)).Scan(&id); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed creating tariff"})
		return
	}
	c.JSON(http.StatusCreated, gin.H{"id": id})
}

func (h *AdminWiringHandler) UpdateTariff(c *gin.Context) {
	id := c.Param("id")
	var req struct {
		PriceIdr     *float64 `json:"priceIdr"`
		Active       *bool    `json:"active"`
		BandStartKg  *float64 `json:"bandStartKg"`
		BandEndKg    *float64 `json:"bandEndKg"`
		ClearBandEnd bool     `json:"clearBandEnd"`
		IsFlat       *bool    `json:"isFlat"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid update payload"})
		return
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	if _, err := h.db.Exec(ctx, `
		UPDATE tariffs
		SET price_idr = COALESCE($2, price_idr),
		    active = COALESCE($3, active),
		    band_start_kg = COALESCE($4, band_start_kg),
		    band_end_kg = CASE WHEN $6 THEN NULL ELSE COALESCE($5, band_end_kg) END,
		    weight_kg = CASE WHEN $5 IS NOT NULL THEN $5 WHEN $4 IS NOT NULL AND $6 THEN $4 ELSE weight_kg END,
		    is_flat = COALESCE($7, is_flat)
		WHERE id = $1::uuid
	`, id, req.PriceIdr, req.Active, req.BandStartKg, req.BandEndKg, req.ClearBandEnd, req.IsFlat); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed updating tariff"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

func (h *AdminWiringHandler) DeleteTariff(c *gin.Context) {
	id := c.Param("id")
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	if _, err := h.db.Exec(ctx, `DELETE FROM tariffs WHERE id = $1::uuid`, id); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed deleting tariff"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

func (h *AdminWiringHandler) ListExtraCharges(c *gin.Context) {
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	rows, err := h.db.Query(ctx, `
		SELECT id::text, name, amount_usd, charge_type
		FROM extra_charges
		WHERE active = TRUE
		ORDER BY name ASC
	`)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}
	defer rows.Close()

	type rowDTO struct {
		ID         string  `json:"id"`
		Name       string  `json:"name"`
		AmountUsd  float64 `json:"amountUsd"`
		ChargeType string  `json:"chargeType"`
	}
	items := []rowDTO{}
	for rows.Next() {
		var r rowDTO
		if rows.Scan(&r.ID, &r.Name, &r.AmountUsd, &r.ChargeType) == nil {
			items = append(items, r)
		}
	}
	c.JSON(http.StatusOK, gin.H{"charges": items})
}

func (h *AdminWiringHandler) CreateExtraCharge(c *gin.Context) {
	var req struct {
		Name       string  `json:"name" binding:"required,min=2,max=100"`
		AmountUsd  float64 `json:"amountUsd" binding:"gte=0"`
		ChargeType string  `json:"chargeType" binding:"required,min=2,max=30"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid charge payload"})
		return
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	var id string
	if err := h.db.QueryRow(ctx, `
		INSERT INTO extra_charges (name, amount_usd, charge_type, active)
		VALUES ($1, $2, $3, TRUE)
		RETURNING id::text
	`, strings.TrimSpace(req.Name), req.AmountUsd, strings.ToUpper(strings.TrimSpace(req.ChargeType))).Scan(&id); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed creating extra charge"})
		return
	}
	c.JSON(http.StatusCreated, gin.H{"id": id})
}

// ==================== PRE-ARRIVALS & VENDORS ====================

func (h *AdminWiringHandler) ListPreArrivals(c *gin.Context) {
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	rows, err := h.db.Query(ctx, `
		SELECT id::text, suite_no, tracking_no, vendor, courier, eta_date, status
		FROM pre_arrivals
		ORDER BY created_at DESC
		LIMIT 100
	`)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}
	defer rows.Close()

	type rowDTO struct {
		ID         string `json:"id"`
		SuiteNo    string `json:"suiteNo"`
		TrackingNo string `json:"trackingNo"`
		Vendor     string `json:"vendor"`
		Courier    string `json:"courier"`
		Eta        string `json:"eta"`
		Status     string `json:"status"`
	}
	items := []rowDTO{}
	for rows.Next() {
		var r rowDTO
		if rows.Scan(&r.ID, &r.SuiteNo, &r.TrackingNo, &r.Vendor, &r.Courier, &r.Eta, &r.Status) == nil {
			items = append(items, r)
		}
	}
	c.JSON(http.StatusOK, gin.H{"preArrivals": items})
}

func (h *AdminWiringHandler) CreatePreArrival(c *gin.Context) {
	var req struct {
		SuiteNo    string `json:"suiteNo" binding:"required,min=2,max=40"`
		TrackingNo string `json:"trackingNo" binding:"required,min=3,max=80"`
		Vendor     string `json:"vendor"`
		Courier    string `json:"courier"`
		Eta        string `json:"eta"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid pre-arrival payload"})
		return
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	var id string
	if err := h.db.QueryRow(ctx, `
		INSERT INTO pre_arrivals (suite_no, tracking_no, vendor, courier, eta_date, status)
		VALUES ($1, $2, $3, $4, $5, 'EXPECTED')
		RETURNING id::text
	`, strings.TrimSpace(req.SuiteNo), strings.TrimSpace(req.TrackingNo),
		strings.TrimSpace(req.Vendor), strings.TrimSpace(req.Courier), strings.TrimSpace(req.Eta)).Scan(&id); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed creating pre-arrival"})
		return
	}
	c.JSON(http.StatusCreated, gin.H{"id": id})
}

func (h *AdminWiringHandler) ListVendors(c *gin.Context) {
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	rows, err := h.db.Query(ctx, `SELECT name FROM vendors ORDER BY name ASC`)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}
	defer rows.Close()

	vendors := []string{}
	for rows.Next() {
		var name string
		if rows.Scan(&name) == nil {
			vendors = append(vendors, name)
		}
	}
	c.JSON(http.StatusOK, gin.H{"vendors": vendors})
}

func (h *AdminWiringHandler) CreateVendor(c *gin.Context) {
	var req struct {
		Name string `json:"name" binding:"required,min=2,max=60"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "vendor name is required"})
		return
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	name := strings.TrimSpace(req.Name)
	if _, err := h.db.Exec(ctx, `INSERT INTO vendors (name) VALUES ($1) ON CONFLICT (name) DO NOTHING`, name); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed creating vendor"})
		return
	}
	c.JSON(http.StatusCreated, gin.H{"name": name})
}

// ==================== PACKAGE CATEGORIES ====================

type PackageCategoryRow struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

func (h *AdminWiringHandler) ListCategories(c *gin.Context) {
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	rows, err := h.db.Query(ctx, `SELECT id::text, name FROM package_categories ORDER BY name ASC`)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}
	defer rows.Close()

	categories := []PackageCategoryRow{}
	for rows.Next() {
		var row PackageCategoryRow
		if rows.Scan(&row.ID, &row.Name) == nil {
			categories = append(categories, row)
		}
	}
	c.JSON(http.StatusOK, gin.H{"categories": categories})
}

func (h *AdminWiringHandler) CreateCategory(c *gin.Context) {
	var req struct {
		Name string `json:"name" binding:"required,min=2,max=80"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "category name is required"})
		return
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	name := strings.ToUpper(strings.TrimSpace(req.Name))
	var id string
	err := h.db.QueryRow(ctx, `
		INSERT INTO package_categories (name)
		VALUES ($1)
		ON CONFLICT (name) DO UPDATE SET name = EXCLUDED.name
		RETURNING id::text
	`, name).Scan(&id)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed creating category"})
		return
	}
	c.JSON(http.StatusCreated, gin.H{"id": id, "name": name})
}

func (h *AdminWiringHandler) DeleteCategory(c *gin.Context) {
	catID := c.Param("id")
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	tag, err := h.db.Exec(ctx, `DELETE FROM package_categories WHERE id = $1::uuid`, catID)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid category id"})
		return
	}
	if tag.RowsAffected() == 0 {
		c.JSON(http.StatusNotFound, gin.H{"error": "category not found"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

// ==================== SHIPMENT EXPORTS (BATCH MAWB) ====================

func (h *AdminWiringHandler) ListExports(c *gin.Context) {
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	rows, err := h.db.Query(ctx, `
		SELECT id::text, serial, mawb, dispatch_date, to_country, status, boxes
		FROM shipment_exports
		ORDER BY created_at DESC
		LIMIT 100
	`)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}
	defer rows.Close()

	type rowDTO struct {
		ID           string          `json:"id"`
		Serial       string          `json:"serial"`
		Mawb         string          `json:"mawb"`
		DispatchDate string          `json:"dispatchDate"`
		ToCountry    string          `json:"toCountry"`
		Status       string          `json:"status"`
		Boxes        json.RawMessage `json:"boxes"`
	}
	items := []rowDTO{}
	for rows.Next() {
		var r rowDTO
		if rows.Scan(&r.ID, &r.Serial, &r.Mawb, &r.DispatchDate, &r.ToCountry, &r.Status, &r.Boxes) == nil {
			items = append(items, r)
		}
	}
	c.JSON(http.StatusOK, gin.H{"exports": items})
}

func (h *AdminWiringHandler) CreateExport(c *gin.Context) {
	var req struct {
		Mawb         string          `json:"mawb" binding:"required,min=3,max=80"`
		DispatchDate string          `json:"dispatchDate" binding:"required"`
		ToCountry    string          `json:"toCountry" binding:"required"`
		Boxes        json.RawMessage `json:"boxes"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid export payload"})
		return
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	serial := fmt.Sprintf("EXP-%s-%03d", time.Now().UTC().Format("0601"), time.Now().UTC().Unix()%1000)
	boxes := string(req.Boxes)
	if boxes == "" {
		boxes = "[]"
	}

	var id string
	if err := h.db.QueryRow(ctx, `
		INSERT INTO shipment_exports (serial, mawb, dispatch_date, to_country, status, boxes)
		VALUES ($1, $2, $3, $4, 'EXPORT GENERATED', $5::jsonb)
		RETURNING id::text
	`, serial, strings.TrimSpace(req.Mawb), req.DispatchDate, req.ToCountry, boxes).Scan(&id); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed creating export"})
		return
	}
	c.JSON(http.StatusCreated, gin.H{"id": id, "serial": serial, "status": "EXPORT GENERATED"})
}

func (h *AdminWiringHandler) MarkExportDeparted(c *gin.Context) {
	id := c.Param("id")
	ctx, cancel := context.WithTimeout(c.Request.Context(), 8*time.Second)
	defer cancel()

	tx, err := h.db.Begin(ctx)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}
	defer tx.Rollback(ctx)

	var boxesRaw []byte
	if err := tx.QueryRow(ctx, `
		UPDATE shipment_exports
		SET status = 'SHIPMENTS DEPARTED'
		WHERE id = $1::uuid
		RETURNING COALESCE(boxes, '[]'::jsonb)
	`, id).Scan(&boxesRaw); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed updating export"})
		return
	}

	var boxes []struct {
		Shipments []struct {
			ID         string `json:"id"`
			ShipmentNo string `json:"shipmentNo"`
		} `json:"shipments"`
	}
	if err := json.Unmarshal(boxesRaw, &boxes); err == nil {
		var shpIDs []string
		var shpNos []string
		for _, b := range boxes {
			for _, s := range b.Shipments {
				if strings.TrimSpace(s.ID) != "" {
					shpIDs = append(shpIDs, strings.TrimSpace(s.ID))
				}
				if strings.TrimSpace(s.ShipmentNo) != "" {
					shpNos = append(shpNos, strings.TrimSpace(s.ShipmentNo))
				}
			}
		}
		if len(shpIDs) > 0 || len(shpNos) > 0 {
			rows, err := tx.Query(ctx, `
				UPDATE shipments
				SET status = 'SHIPPED'
				WHERE payment_status = 'PAID'
				  AND status NOT IN ('CANCELLED', 'DELIVERED')
				  AND deleted_at IS NULL
				  AND (id::text = ANY($1::text[]) OR shipment_no = ANY($2::text[]))
				RETURNING id
			`, shpIDs, shpNos)
			if err == nil {
				var updatedIDs []string
				for rows.Next() {
					var sid string
					if rows.Scan(&sid) == nil {
						updatedIDs = append(updatedIDs, sid)
					}
				}
				rows.Close()
				if len(updatedIDs) > 0 {
					_, _ = tx.Exec(ctx, `
						UPDATE packages p
						SET status = 'SHIPPED'
						FROM shipment_packages sp
						WHERE sp.package_id = p.id
						  AND sp.shipment_id::text = ANY($1::text[])
						  AND p.status != 'DELIVERED'
					`, updatedIDs)
				}
			}
		}
	}

	if err := tx.Commit(ctx); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"status": "SHIPMENTS DEPARTED"})
}

func (h *AdminWiringHandler) GetExportDetail(c *gin.Context) {
	id := c.Param("id")
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	var r struct {
		ID           string          `json:"id"`
		Serial       string          `json:"serial"`
		Mawb         string          `json:"mawb"`
		DispatchDate string          `json:"dispatchDate"`
		ToCountry    string          `json:"toCountry"`
		Status       string          `json:"status"`
		Boxes        json.RawMessage `json:"boxes"`
	}
	if err := h.db.QueryRow(ctx, `
		SELECT id::text, serial, mawb, dispatch_date, to_country, status, boxes
		FROM shipment_exports
		WHERE id = $1::uuid
		LIMIT 1
	`, id).Scan(&r.ID, &r.Serial, &r.Mawb, &r.DispatchDate, &r.ToCountry, &r.Status, &r.Boxes); err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "export not found"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"export": r})
}

func (h *AdminWiringHandler) UpdateExport(c *gin.Context) {
	id := c.Param("id")
	var req struct {
		Mawb  *string         `json:"mawb"`
		Boxes json.RawMessage `json:"boxes"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid export update payload"})
		return
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	var boxesPtr *string
	if len(req.Boxes) > 0 {
		s := string(req.Boxes)
		boxesPtr = &s
	}

	if _, err := h.db.Exec(ctx, `
		UPDATE shipment_exports
		SET mawb = COALESCE($2, mawb),
		    boxes = COALESCE($3::jsonb, boxes)
		WHERE id = $1::uuid
	`, id, req.Mawb, boxesPtr); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed updating export"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"status": "updated"})
}

// ==================== SHOPPING PICKUPS ====================

func (h *AdminWiringHandler) ListPickups(c *gin.Context) {
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	rows, err := h.db.Query(ctx, `
		SELECT sp.id::text, sp.order_no, sp.customer_name, COALESCE(u.suite_no, ''),
		       COALESCE(u.email, ''), COALESCE(u.phone, ''),
		       sp.vendor, sp.location, sp.status, sp.created_at
		FROM shopping_pickups sp
		LEFT JOIN LATERAL (
			SELECT suite_no, email, phone FROM users
			WHERE (sp.user_id IS NOT NULL AND id = sp.user_id)
			   OR (sp.user_id IS NULL AND LOWER(name) = LOWER(sp.customer_name) AND deleted_at IS NULL)
			ORDER BY created_at DESC
			LIMIT 1
		) u ON TRUE
		ORDER BY sp.created_at DESC
		LIMIT 100
	`)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}
	defer rows.Close()

	type rowDTO struct {
		ID            string    `json:"id"`
		OrderNo       string    `json:"orderNo"`
		CustomerName  string    `json:"customerName"`
		SuiteNo       string    `json:"suiteNo"`
		CustomerEmail string    `json:"customerEmail"`
		CustomerPhone string    `json:"customerPhone"`
		Vendor        string    `json:"vendor"`
		Location      string    `json:"location"`
		Status        string    `json:"status"`
		CreatedAt     time.Time `json:"createdAt"`
	}
	items := []rowDTO{}
	for rows.Next() {
		var r rowDTO
		if rows.Scan(&r.ID, &r.OrderNo, &r.CustomerName, &r.SuiteNo, &r.CustomerEmail, &r.CustomerPhone,
			&r.Vendor, &r.Location, &r.Status, &r.CreatedAt) == nil {
			items = append(items, r)
		}
	}
	c.JSON(http.StatusOK, gin.H{"pickups": items})
}

func (h *AdminWiringHandler) CreatePickup(c *gin.Context) {
	var req struct {
		OrderNo      string `json:"orderNo" binding:"required,min=2,max=60"`
		CustomerName string `json:"customerName" binding:"required,min=2,max=100"`
		UserID       string `json:"userId"`
		SuiteNo      string `json:"suiteNo"`
		Vendor       string `json:"vendor"`
		Location     string `json:"location"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid pickup payload"})
		return
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	var resolvedUserID *string
	if strings.TrimSpace(req.UserID) != "" {
		uid := strings.TrimSpace(req.UserID)
		resolvedUserID = &uid
	} else if strings.TrimSpace(req.SuiteNo) != "" {
		var uid string
		if h.db.QueryRow(ctx, `SELECT id::text FROM users WHERE suite_no = $1 AND deleted_at IS NULL LIMIT 1`, strings.TrimSpace(req.SuiteNo)).Scan(&uid) == nil {
			resolvedUserID = &uid
		}
	}

	var id string
	if err := h.db.QueryRow(ctx, `
		INSERT INTO shopping_pickups (order_no, customer_name, user_id, vendor, location, status)
		VALUES ($1, $2, $3::uuid, $4, $5, 'SCHEDULED')
		RETURNING id::text
	`, strings.TrimSpace(req.OrderNo), strings.TrimSpace(req.CustomerName), resolvedUserID,
		strings.TrimSpace(req.Vendor), strings.TrimSpace(req.Location)).Scan(&id); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed creating pickup"})
		return
	}
	c.JSON(http.StatusCreated, gin.H{"id": id, "status": "SCHEDULED"})
}

func (h *AdminWiringHandler) CompletePickup(c *gin.Context) {
	id := c.Param("id")
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	if _, err := h.db.Exec(ctx, `
		UPDATE shopping_pickups SET status = 'PICKED UP' WHERE id = $1::uuid
	`, id); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed updating pickup"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"status": "PICKED UP"})
}

func (h *AdminWiringHandler) GetPickupDetail(c *gin.Context) {
	id := c.Param("id")
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	var r struct {
		ID            string    `json:"id"`
		OrderNo       string    `json:"orderNo"`
		CustomerName  string    `json:"customerName"`
		SuiteNo       string    `json:"suiteNo"`
		CustomerEmail string    `json:"customerEmail"`
		CustomerPhone string    `json:"customerPhone"`
		Vendor        string    `json:"vendor"`
		Location      string    `json:"location"`
		Status        string    `json:"status"`
		CreatedAt     time.Time `json:"createdAt"`
	}
	err := h.db.QueryRow(ctx, `
		SELECT sp.id::text, sp.order_no, sp.customer_name, COALESCE(u.suite_no, ''),
		       COALESCE(u.email, ''), COALESCE(u.phone, ''),
		       sp.vendor, sp.location, sp.status, sp.created_at
		FROM shopping_pickups sp
		LEFT JOIN LATERAL (
			SELECT suite_no, email, phone FROM users
			WHERE (sp.user_id IS NOT NULL AND id = sp.user_id)
			   OR (sp.user_id IS NULL AND LOWER(name) = LOWER(sp.customer_name) AND deleted_at IS NULL)
			ORDER BY created_at DESC
			LIMIT 1
		) u ON TRUE
		WHERE sp.id = $1::uuid
	`, id).Scan(&r.ID, &r.OrderNo, &r.CustomerName, &r.SuiteNo, &r.CustomerEmail, &r.CustomerPhone,
		&r.Vendor, &r.Location, &r.Status, &r.CreatedAt)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "pickup request not found"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"pickup": r})
}

func (h *AdminWiringHandler) QuotePickup(c *gin.Context) {
	id := c.Param("id")
	var req struct {
		EstimatedAmountUsd float64 `json:"estimatedAmountUsd" binding:"required,gt=0"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "estimatedAmountUsd must be > 0"})
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	if _, err := h.db.Exec(ctx, `
		UPDATE shopping_pickups SET status = 'CONFIRMED' WHERE id = $1::uuid
	`, id); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed updating pickup"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"status": "CONFIRMED", "estimatedAmountUsd": req.EstimatedAmountUsd})
}

func (h *AdminWiringHandler) RejectPickup(c *gin.Context) {
	id := c.Param("id")
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	if _, err := h.db.Exec(ctx, `
		UPDATE shopping_pickups SET status = 'CANCELLED' WHERE id = $1::uuid
	`, id); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed rejecting pickup"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"status": "CANCELLED"})
}

// ==================== CURRENCY CONVERSION RATES ====================

func loadActiveCurrencyRates(ctx context.Context, db *pgxpool.Pool) (idrRate, mvrRate float64) {
	idrRate = idrPerUsd
	mvrRate = mvrPerUsd
	if db == nil {
		return idrRate, mvrRate
	}
	rows, err := db.Query(ctx, `SELECT code, rate_per_usd::float8 FROM currency_rates`)
	if err != nil {
		return idrRate, mvrRate
	}
	defer rows.Close()
	for rows.Next() {
		var code string
		var rate float64
		if rows.Scan(&code, &rate) == nil && rate > 0 {
			switch code {
			case "IDR":
				idrRate = rate
			case "MVR":
				mvrRate = rate
			}
		}
	}
	return idrRate, mvrRate
}

func (h *AdminWiringHandler) GetCurrencies(c *gin.Context) {
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	idrRate, mvrRate := loadActiveCurrencyRates(ctx, h.db)
	c.Header("Cache-Control", "public, s-maxage=60, stale-while-revalidate=120")
	c.JSON(http.StatusOK, gin.H{
		"idrPerUsd": idrRate,
		"mvrPerUsd": mvrRate,
	})
}

func (h *AdminWiringHandler) UpdateCurrencyRates(c *gin.Context) {
	var req struct {
		IdrPerUsd float64 `json:"idrPerUsd" binding:"required,gt=0"`
		MvrPerUsd float64 `json:"mvrPerUsd" binding:"required,gt=0"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "idrPerUsd and mvrPerUsd must be greater than 0"})
		return
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	if _, err := h.db.Exec(ctx, `
		INSERT INTO currency_rates (code, rate_per_usd, updated_at)
		VALUES ('IDR', $1, NOW()), ('MVR', $2, NOW())
		ON CONFLICT (code) DO UPDATE
		SET rate_per_usd = EXCLUDED.rate_per_usd, updated_at = NOW()
	`, req.IdrPerUsd, req.MvrPerUsd); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed updating currency rates"})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"idrPerUsd": req.IdrPerUsd,
		"mvrPerUsd": req.MvrPerUsd,
	})
}

func (h *AdminWiringHandler) ExportRedboxManifestCSV(c *gin.Context) {
	courier := strings.ToUpper(strings.TrimSpace(c.Query("courier")))
	status := strings.ToUpper(strings.TrimSpace(c.Query("status")))

	ctx, cancel := context.WithTimeout(c.Request.Context(), 10*time.Second)
	defer cancel()

	rows, err := h.db.Query(ctx, `
		SELECT
			COALESCE(NULLIF(s.courier_awb, ''), s.tracking_code) AS reference_no,
			'Air' AS medium,
			COALESCE(
				NULLIF(UPPER(STRING_AGG(DISTINCT NULLIF(pi_agg.content, ''), ', ')), ''),
				NULLIF(UPPER(STRING_AGG(DISTINCT NULLIF(p.description, ''), ', ')), ''),
				'GENERAL GOODS'
			) AS content,
			GREATEST(COALESCE(NULLIF(SUM(pi_agg.qty), 0), COUNT(sp.package_id), 1), 1)::int AS quantity,
			COALESCE(NULLIF(SUM(pi_agg.amount), 0), SUM(p.declared_value_usd), 0)::float8 AS amount,
			'Usd' AS currency_id,
			COALESCE(MAX(p.length_cm), 0)::float8 AS length_cm,
			COALESCE(MAX(p.width_cm), 0)::float8 AS width_cm,
			COALESCE(MAX(p.height_cm), 0)::float8 AS height_cm,
			s.total_weight_kg::float8 AS weight_kg,
			CASE WHEN UPPER(s.courier) = 'REDBOX' THEN 'Redbox Indonesia' ELSE s.courier END AS partner,
			u.suite_no AS receiver_identifier,
			'Individual' AS receiver_type,
			u.name AS receiver_full_name,
			CASE
				WHEN LOWER(a.country) LIKE '%maldives%' THEN 'mv'
				WHEN LOWER(a.country) LIKE '%indonesia%' THEN 'id'
				ELSE LOWER(LEFT(a.country, 2))
			END AS receiver_contact_country_code,
			u.phone AS receiver_contact_number,
			a.city AS receiver_location,
			a.address_line AS receiver_address_name,
			a.postal_code AS receiver_postal_code
		FROM shipments s
		JOIN users u ON u.id = s.user_id
		JOIN customer_addresses a ON a.id = s.address_id
		LEFT JOIN shipment_packages sp ON sp.shipment_id = s.id
		LEFT JOIN packages p ON p.id = sp.package_id AND p.deleted_at IS NULL
		LEFT JOIN LATERAL (
			SELECT
				STRING_AGG(DISTINCT NULLIF(pi.name, ''), ', ') AS content,
				COALESCE(SUM(pi.qty), 0) AS qty,
				COALESCE(SUM(pi.qty * pi.unit_price_usd), 0) AS amount
			FROM package_items pi
			WHERE pi.package_id = p.id
		) pi_agg ON TRUE
		WHERE s.deleted_at IS NULL
		  AND ($1 = '' OR UPPER(s.courier) = $1)
		  AND ($2 = '' OR UPPER(s.status) = $2)
		GROUP BY s.id, u.suite_no, u.name, u.phone, a.country, a.city, a.address_line, a.postal_code
		ORDER BY s.created_at DESC
		LIMIT 500
	`, courier, status)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed generating manifest"})
		return
	}
	defer rows.Close()

	var buf bytes.Buffer
	w := csv.NewWriter(&buf)
	_ = w.Write([]string{
		"reference_no",
		"medium",
		"content",
		"quantity",
		"amount",
		"currency_id",
		"length",
		"width",
		"height",
		"weight",
		"partner",
		"receiver_identifier",
		"receiver_type",
		"receiver_full_name",
		"receiver_contact_country_code",
		"receiver_contact_number",
		"receiver_location",
		"receiver_address_name",
		"receiver_postal_code",
	})

	for rows.Next() {
		var (
			refNo, medium, content, currencyID, partner string
			recvID, recvType, recvName, recvCC, recvPhone, recvLoc, recvAddr, recvPost string
			qty int
			amount, lengthCm, widthCm, heightCm, weightKg float64
		)
		if err := rows.Scan(
			&refNo, &medium, &content, &qty, &amount, &currencyID,
			&lengthCm, &widthCm, &heightCm, &weightKg, &partner,
			&recvID, &recvType, &recvName, &recvCC, &recvPhone, &recvLoc, &recvAddr, &recvPost,
		); err != nil {
			continue
		}
		_ = w.Write(sanitizeCSVRow([]string{
			refNo,
			medium,
			content,
			fmt.Sprintf("%d", qty),
			fmt.Sprintf("%.2f", amount),
			currencyID,
			fmt.Sprintf("%.2f", lengthCm),
			fmt.Sprintf("%.2f", widthCm),
			fmt.Sprintf("%.2f", heightCm),
			fmt.Sprintf("%.2f", weightKg),
			partner,
			recvID,
			recvType,
			recvName,
			recvCC,
			recvPhone,
			recvLoc,
			recvAddr,
			recvPost,
		}))
	}
	w.Flush()

	c.Header("Content-Type", "text/csv; charset=utf-8")
	c.Header("Content-Disposition", `attachment; filename="redbox-manifest.csv"`)
	c.Data(http.StatusOK, "text/csv; charset=utf-8", buf.Bytes())
}

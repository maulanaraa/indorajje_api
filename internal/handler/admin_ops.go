package handler

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"indoraajje-api/internal/service"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/crypto/bcrypt"
)

type AdminOpsHandler struct {
	db    *pgxpool.Pool
	email *service.EmailService
}

func NewAdminOpsHandler(db *pgxpool.Pool, email *service.EmailService) *AdminOpsHandler {
	return &AdminOpsHandler{db: db, email: email}
}

// ==================== DASHBOARD METRICS ====================

func (h *AdminOpsHandler) DashboardMetrics(c *gin.Context) {
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	var customers, pkgDraft, pkgAction, shpReq, shpPayPending, freightApproval, assistApproval, shpReady, shpShipped, pickupReq, shopReq, shopQuoted int
	err := h.db.QueryRow(ctx, `
		SELECT
			(SELECT COUNT(*) FROM users WHERE role = 'CUSTOMER' AND deleted_at IS NULL),
			(SELECT COUNT(*) FROM packages WHERE status = 'DRAFT' AND deleted_at IS NULL),
			(SELECT COUNT(*) FROM packages WHERE status = 'ACTION_REQUIRED' AND deleted_at IS NULL),
			(SELECT COUNT(*) FROM shipments WHERE status IN ('SHIP_REQUEST', 'PENDING_PAYMENT') AND deleted_at IS NULL),
			(SELECT COUNT(*) FROM shipments WHERE status = 'PENDING_PAYMENT' AND payment_status = 'UNPAID' AND deleted_at IS NULL),
			(SELECT COUNT(*) FROM invoices WHERE type = 'SHIPPING_FREIGHT' AND status = 'PENDING_APPROVAL'),
			(SELECT COUNT(*) FROM invoices WHERE type = 'ASSISTED_PURCHASE' AND status = 'PENDING_APPROVAL'),
			(SELECT COUNT(*) FROM shipments WHERE status = 'READY_TO_SHIP' AND deleted_at IS NULL),
			(SELECT COUNT(*) FROM shipments WHERE status = 'SHIPPED' AND deleted_at IS NULL),
			(SELECT COUNT(*) FROM shopping_pickups WHERE status IN ('SCHEDULED', 'CONFIRMED', 'REQUESTED', 'QUOTED')),
			(SELECT COUNT(*) FROM shopping_requests WHERE status = 'PENDING_QUOTE' AND deleted_at IS NULL),
			(SELECT COUNT(*) FROM shopping_requests WHERE status = 'QUOTED' AND deleted_at IS NULL)
	`).Scan(&customers, &pkgDraft, &pkgAction, &shpReq, &shpPayPending, &freightApproval, &assistApproval, &shpReady, &shpShipped, &pickupReq, &shopReq, &shopQuoted)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}

	year := time.Now().UTC().Year()
	pkgReceived := make([]int, 12)
	pkgShipped := make([]int, 12)
	if rows, err := h.db.Query(ctx, `
		SELECT EXTRACT(MONTH FROM received_at)::int AS m,
		       COUNT(*)::int AS received_cnt,
		       COUNT(*) FILTER (WHERE status = 'SHIPPED')::int AS shipped_cnt
		FROM packages
		WHERE deleted_at IS NULL AND EXTRACT(YEAR FROM received_at)::int = $1
		GROUP BY 1
	`, year); err == nil {
		for rows.Next() {
			var m, rec, shp int
			if rows.Scan(&m, &rec, &shp) == nil && m >= 1 && m <= 12 {
				pkgReceived[m-1] = rec
				pkgShipped[m-1] = shp
			}
		}
		rows.Close()
	}

	shpReceived := make([]int, 12)
	shpShippedSeries := make([]int, 12)
	if rows, err := h.db.Query(ctx, `
		SELECT EXTRACT(MONTH FROM created_at)::int AS m,
		       COUNT(*)::int AS total_cnt,
		       COUNT(*) FILTER (WHERE status = 'SHIPPED')::int AS shipped_cnt
		FROM shipments
		WHERE deleted_at IS NULL AND EXTRACT(YEAR FROM created_at)::int = $1
		GROUP BY 1
	`, year); err == nil {
		for rows.Next() {
			var m, tot, shp int
			if rows.Scan(&m, &tot, &shp) == nil && m >= 1 && m <= 12 {
				shpReceived[m-1] = tot
				shpShippedSeries[m-1] = shp
			}
		}
		rows.Close()
	}

	c.JSON(http.StatusOK, gin.H{
		"metrics": gin.H{
			"customers":          customers,
			"packagesDraft":      pkgDraft,
			"packagesActionReq":  pkgAction,
			"shipmentsRequest":   shpReq,
			"shipmentsPayUnpaid": shpPayPending,
			"invoicesApproval":   freightApproval,
			"assistPayApproval":  assistApproval,
			"shipmentsReady":     shpReady,
			"shipmentsShipped":   shpShipped,
			"pickupRequested":    pickupReq,
			"shoppingRequested":  shopReq,
			"shoppingQuoted":     shopQuoted,
		},
		"charts": gin.H{
			"year": year,
			"packages": gin.H{
				"shipped":  pkgShipped,
				"received": pkgReceived,
			},
			"shipments": gin.H{
				"shipped":  shpShippedSeries,
				"received": shpReceived,
			},
		},
	})
}

// ==================== PACKAGES ====================

func (h *AdminOpsHandler) ListPackages(c *gin.Context) {
	limit, offset := parsePagination(c, 20, 100)
	statusFilter := strings.TrimSpace(c.Query("status"))

	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	rows, err := h.db.Query(ctx, `
		SELECT p.id::text, p.package_no, COALESCE(r.code, '-') AS rack_code, p.local_tracking_no,
		       p.courier_local, u.name, u.suite_no, p.received_at, p.actual_weight_kg, p.vol_weight_kg,
		       p.invoice_verify_status, COALESCE(p.invoice_file_key, ''), p.status,
		       COALESCE(NULLIF(p.categories, ''), 'GENERAL CARGO'),
		       COALESCE(NULLIF(p.created_by_name, ''), 'Admin Indo'), p.missing_docs_resolved
		FROM packages p
		JOIN users u ON u.id = p.user_id
		LEFT JOIN racks r ON r.id = p.rack_id
		WHERE p.deleted_at IS NULL AND ($1 = '' OR p.status = $1)
		ORDER BY p.received_at DESC
		LIMIT $2 OFFSET $3
	`, statusFilter, limit, offset)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}
	defer rows.Close()

	type rowDTO struct {
		ID                  string    `json:"id"`
		PackageNo           string    `json:"packageNo"`
		Rack                string    `json:"rack"`
		TrackingNo          string    `json:"trackingNo"`
		CourierLocal        string    `json:"courierLocal"`
		CustomerName        string    `json:"customerName"`
		SuiteNo             string    `json:"suiteNo"`
		ReceivedAt          time.Time `json:"receivedAt"`
		WeightKg            float64   `json:"weightKg"`
		VolWeightKg         float64   `json:"volWeightKg"`
		InvoiceVerifyStatus string    `json:"invoiceVerifyStatus"`
		InvoiceFileKey      string    `json:"invoiceFileKey"`
		Status              string    `json:"status"`
		Categories          string    `json:"categories"`
		CreatedByName       string    `json:"createdByName"`
		MissingDocsResolved bool      `json:"missingDocsResolved"`
	}
	items := []rowDTO{}
	for rows.Next() {
		var r rowDTO
		if err := rows.Scan(&r.ID, &r.PackageNo, &r.Rack, &r.TrackingNo, &r.CourierLocal,
			&r.CustomerName, &r.SuiteNo, &r.ReceivedAt, &r.WeightKg, &r.VolWeightKg, &r.InvoiceVerifyStatus,
			&r.InvoiceFileKey, &r.Status, &r.Categories, &r.CreatedByName, &r.MissingDocsResolved); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "scan error"})
			return
		}
		items = append(items, r)
	}

	c.JSON(http.StatusOK, gin.H{"packages": items, "items": items})
}

func (h *AdminOpsHandler) CreatePackage(c *gin.Context) {
	actorID := c.GetString("userID")
	var req struct {
		SuiteNo         string  `json:"suiteNo" binding:"required"`
		RackCode        string  `json:"rackCode"`
		LocalTrackingNo string  `json:"localTrackingNo"`
		CourierLocal    string  `json:"courierLocal"`
		Description     string  `json:"description" binding:"required"`
		Categories      string  `json:"categories"`
		ActualWeightKg  float64 `json:"actualWeightKg" binding:"required,gt=0"`
		LengthCm        float64 `json:"lengthCm"`
		WidthCm         float64 `json:"widthCm"`
		HeightCm        float64 `json:"heightCm"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid package payload"})
		return
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	createdByName := "Admin Indo"
	if actorID != "" {
		_ = h.db.QueryRow(ctx, `SELECT name FROM users WHERE id = $1::uuid`, actorID).Scan(&createdByName)
	}
	categories := strings.TrimSpace(req.Categories)
	if categories == "" {
		categories = "GENERAL CARGO"
	}

	var userID, userEmail, userName string
	if err := h.db.QueryRow(ctx, `
		SELECT id::text, email, name FROM users WHERE suite_no = $1 AND deleted_at IS NULL
	`, strings.TrimSpace(req.SuiteNo)).Scan(&userID, &userEmail, &userName); err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "suiteNo not found"})
		return
	}

	var rackID *string
	if strings.TrimSpace(req.RackCode) != "" {
		var rID string
		if err := h.db.QueryRow(ctx, `SELECT id::text FROM racks WHERE code = $1`, strings.TrimSpace(req.RackCode)).Scan(&rID); err == nil {
			rackID = &rID
		}
	}

	var seq int64
	if err := h.db.QueryRow(ctx, `SELECT nextval('package_no_seq')`).Scan(&seq); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "sequence error"})
		return
	}
	pkgNo := fmt.Sprintf("PKG-%s-%03d", time.Now().UTC().Format("0601"), seq)
	volWeight := math.Round(((req.LengthCm*req.WidthCm*req.HeightCm)/6000)*100) / 100

	var id string
	err := h.db.QueryRow(ctx, `
		INSERT INTO packages (
			package_no, user_id, rack_id, source, local_tracking_no, courier_local,
			description, categories, created_by_name, actual_weight_kg, length_cm, width_cm, height_cm, vol_weight_kg,
			invoice_verify_status, status
		)
		VALUES ($1, $2, $3, 'SELF', $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, 'PENDING_REVIEW', 'ACTION_REQUIRED')
		RETURNING id::text
	`, pkgNo, userID, rackID, strings.TrimSpace(req.LocalTrackingNo), strings.TrimSpace(req.CourierLocal),
		strings.TrimSpace(req.Description), categories, createdByName, req.ActualWeightKg, req.LengthCm, req.WidthCm, req.HeightCm, volWeight).Scan(&id)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to register package"})
		return
	}

	notifyCustomer(ctx, h.db, h.email, userID, "Package Arrived at Warehouse", fmt.Sprintf("Package %s (%s) arrived at Tangerang Hub.", pkgNo, req.Description), "/dashboard/warehouse")

	c.JSON(http.StatusCreated, gin.H{"id": id, "packageNo": pkgNo, "status": "ACTION_REQUIRED"})
}

func (h *AdminOpsHandler) VerifyPackageInvoice(c *gin.Context) {
	pkgID := c.Param("id")
	actorID := c.GetString("userID")
	var req struct {
		Action       string `json:"action" binding:"required,oneof=APPROVE REJECT"`
		RejectReason string `json:"rejectReason"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "action must be APPROVE or REJECT"})
		return
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	newInvStatus := "APPROVED"
	newPkgStatus := "READY_TO_SEND"
	if req.Action == "REJECT" {
		newInvStatus = "REJECTED"
		newPkgStatus = "ACTION_REQUIRED"
	}

	var userID, pkgNo string
	err := h.db.QueryRow(ctx, `
		UPDATE packages
		SET invoice_verify_status = $1, reject_reason = $2, status = $3
		WHERE id = $4 AND deleted_at IS NULL
		RETURNING user_id::text, package_no
	`, newInvStatus, strings.TrimSpace(req.RejectReason), newPkgStatus, pkgID).Scan(&userID, &pkgNo)
	if errors.Is(err, pgx.ErrNoRows) {
		c.JSON(http.StatusNotFound, gin.H{"error": "package not found"})
		return
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}

	_, _ = h.db.Exec(ctx, `
		INSERT INTO audit_logs (actor_user_id, action, entity_type, entity_id)
		VALUES ($1, $2, 'package', $3)
	`, actorID, "VERIFY_INVOICE_"+req.Action, pkgID)

	notifBody := strings.TrimSpace(req.RejectReason)
	if notifBody == "" {
		notifBody = fmt.Sprintf("Your package %s invoice has been %s by admin.", pkgNo, strings.ToLower(newInvStatus))
	} else {
		notifBody = "Reason: " + notifBody
	}
	notifEmail := h.email
	if req.Action != "REJECT" {
		notifEmail = nil
	}
	notifyCustomer(ctx, h.db, notifEmail, userID, fmt.Sprintf("Invoice %s for %s", newInvStatus, pkgNo), notifBody, "/dashboard/warehouse")

	c.JSON(http.StatusOK, gin.H{"packageNo": pkgNo, "invoiceVerifyStatus": newInvStatus, "status": newPkgStatus})
}

func (h *AdminOpsHandler) DeletePackage(c *gin.Context) {
	pkgID := c.Param("id")
	actorID := c.GetString("userID")
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	tag, err := h.db.Exec(ctx, `UPDATE packages SET deleted_at = NOW(), status = 'DISCARDED' WHERE id = $1 AND deleted_at IS NULL`, pkgID)
	if err != nil || tag.RowsAffected() == 0 {
		c.JSON(http.StatusNotFound, gin.H{"error": "package not found"})
		return
	}
	_, _ = h.db.Exec(ctx, `INSERT INTO audit_logs (actor_user_id, action, entity_type, entity_id) VALUES ($1, 'DELETE_PACKAGE', 'package', $2)`, actorID, pkgID)
	c.JSON(http.StatusOK, gin.H{"message": "package discarded"})
}

// ==================== SHOPPING REQUESTS (QUOTATION & PURCHASED) ====================

func (h *AdminOpsHandler) ListShopping(c *gin.Context) {
	limit, offset := parsePagination(c, 20, 100)
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	rows, err := h.db.Query(ctx, `
		SELECT sr.id::text, sr.order_no, sr.created_at, u.name, u.suite_no, u.email, u.phone,
		       sr.product_name, sr.product_url, sr.qty, sr.notes, sr.brand, sr.color, sr.size,
		       sr.reject_reason, sr.quoted_at, sr.status,
		       sr.item_price_usd, sr.margin_usd, sr.total_quote_usd,
		       sr.mapped_package_id::text, p.package_no, sr.item_status, COALESCE(sr.order_status, '')
		FROM shopping_requests sr
		JOIN users u ON u.id = sr.user_id
		LEFT JOIN packages p ON p.id = sr.mapped_package_id
		WHERE sr.deleted_at IS NULL
		ORDER BY sr.created_at DESC
		LIMIT $1 OFFSET $2
	`, limit, offset)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}
	defer rows.Close()

	type rowDTO struct {
		ID              string     `json:"id"`
		OrderNo         string     `json:"orderNo"`
		RequestedAt     time.Time  `json:"requestedAt"`
		CustomerName    string     `json:"customerName"`
		SuiteNo         string     `json:"suiteNo"`
		CustomerEmail   string     `json:"customerEmail"`
		CustomerPhone   string     `json:"customerPhone"`
		ProductName     string     `json:"productName"`
		ProductUrl      string     `json:"productUrl"`
		Qty             int        `json:"qty"`
		Notes           string     `json:"notes"`
		Brand           string     `json:"brand"`
		Color           string     `json:"color"`
		Size            string     `json:"size"`
		RejectReason    string     `json:"rejectReason"`
		QuotedAt        *time.Time `json:"quotedAt,omitempty"`
		Status          string     `json:"status"`
		ItemPriceUsd    *float64   `json:"itemPriceUsd,omitempty"`
		MarginUsd       *float64   `json:"marginUsd,omitempty"`
		TotalQuoteUsd   *float64   `json:"totalQuoteUsd,omitempty"`
		MappedPackageId *string    `json:"mappedPackageId,omitempty"`
		MappedPackageNo *string    `json:"mappedPackageNo,omitempty"`
		ItemStatus      string            `json:"itemStatus"`
		OrderStatus     string            `json:"orderStatus"`
		Items           []assistedItemDTO `json:"items"`
	}
	items := []rowDTO{}
	reqIDs := []string{}
	for rows.Next() {
		var r rowDTO
		if err := rows.Scan(&r.ID, &r.OrderNo, &r.RequestedAt, &r.CustomerName, &r.SuiteNo,
			&r.CustomerEmail, &r.CustomerPhone, &r.ProductName, &r.ProductUrl, &r.Qty, &r.Notes,
			&r.Brand, &r.Color, &r.Size, &r.RejectReason, &r.QuotedAt,
			&r.Status, &r.ItemPriceUsd, &r.MarginUsd, &r.TotalQuoteUsd,
			&r.MappedPackageId, &r.MappedPackageNo, &r.ItemStatus, &r.OrderStatus); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "scan error"})
			return
		}
		items = append(items, r)
		reqIDs = append(reqIDs, r.ID)
	}

	itemsByReq := map[string][]assistedItemDTO{}
	if len(reqIDs) > 0 {
		itemRows, qErr := h.db.Query(ctx, `
			SELECT request_id::text, id::text, product_name, product_url, qty, notes,
			       brand, color, size, unit_price_usd::float8, available
			FROM shopping_request_items
			WHERE request_id = ANY($1::uuid[])
			ORDER BY created_at ASC
		`, reqIDs)
		if qErr == nil {
			for itemRows.Next() {
				var reqID string
				var it assistedItemDTO
				if itemRows.Scan(&reqID, &it.ID, &it.ProductName, &it.ProductURL, &it.Qty, &it.Notes,
					&it.Brand, &it.Color, &it.Size, &it.UnitPriceUsd, &it.Available) == nil {
					itemsByReq[reqID] = append(itemsByReq[reqID], it)
				}
			}
			itemRows.Close()
		}
	}
	for i := range items {
		if sub, ok := itemsByReq[items[i].ID]; ok && len(sub) > 0 {
			items[i].Items = sub
		} else {
			items[i].Items = []assistedItemDTO{{
				ID:          items[i].ID,
				ProductName: items[i].ProductName,
				ProductURL:  items[i].ProductUrl,
				Qty:         items[i].Qty,
				Notes:       items[i].Notes,
				Brand:       items[i].Brand,
				Color:       items[i].Color,
				Size:        items[i].Size,
				Available:   true,
			}}
		}
	}

	c.JSON(http.StatusOK, gin.H{"requests": items, "items": items})
}

// SendQuotation allows both ADMIN (POST) and SUPER_ADMIN to quote an Assisted Shopping request.
func (h *AdminOpsHandler) SendQuotation(c *gin.Context) {
	reqID := c.Param("id")
	var req struct {
		ItemPriceUsd float64 `json:"itemPriceUsd" binding:"required,gt=0"`
		MarginUsd    float64 `json:"marginUsd" binding:"gte=0"`
		ProductName  string  `json:"productName"`
		Brand        string  `json:"brand"`
		Color        string  `json:"color"`
		Size         string  `json:"size"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid quotation values"})
		return
	}

	total := math.Round((req.ItemPriceUsd+req.MarginUsd)*100) / 100
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	var userID, orderNo string
	err := h.db.QueryRow(ctx, `
		UPDATE shopping_requests
		SET item_price_usd = $1,
		    margin_usd = $2,
		    total_quote_usd = $3,
		    product_name = COALESCE(NULLIF($4, ''), product_name),
		    brand = COALESCE(NULLIF($5, ''), brand),
		    color = COALESCE(NULLIF($6, ''), color),
		    size = COALESCE(NULLIF($7, ''), size),
		    quoted_at = COALESCE(quoted_at, NOW()),
		    status = CASE WHEN status IN ('PENDING_QUOTE', 'QUOTED') THEN 'QUOTED' ELSE status END
		WHERE id = $8 AND deleted_at IS NULL
		RETURNING user_id::text, order_no
	`, req.ItemPriceUsd, req.MarginUsd, total,
		strings.TrimSpace(req.ProductName), strings.TrimSpace(req.Brand),
		strings.TrimSpace(req.Color), strings.TrimSpace(req.Size), reqID).Scan(&userID, &orderNo)
	if errors.Is(err, pgx.ErrNoRows) {
		c.JSON(http.StatusNotFound, gin.H{"error": "shopping request not found"})
		return
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}

	notifyCustomer(ctx, h.db, h.email, userID, "Quotation Ready — "+orderNo, fmt.Sprintf("Total quote is $%.2f USD. Please review and approve.", total), "/dashboard/assisted-shopping")

	c.JSON(http.StatusOK, gin.H{"orderNo": orderNo, "totalQuoteUsd": total, "status": "QUOTED"})
}

func (h *AdminOpsHandler) GetShoppingDetail(c *gin.Context) {
	reqID := c.Param("id")
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	var r struct {
		ID              string     `json:"id"`
		OrderNo         string     `json:"orderNo"`
		RequestedAt     time.Time  `json:"requestedAt"`
		CustomerName    string     `json:"customerName"`
		SuiteNo         string     `json:"suiteNo"`
		CustomerEmail   string     `json:"customerEmail"`
		CustomerPhone   string     `json:"customerPhone"`
		ProductName     string     `json:"productName"`
		ProductUrl      string     `json:"productUrl"`
		Qty             int        `json:"qty"`
		Notes           string     `json:"notes"`
		Brand           string     `json:"brand"`
		Color           string     `json:"color"`
		Size            string     `json:"size"`
		RejectReason    string     `json:"rejectReason"`
		QuotedAt        *time.Time `json:"quotedAt,omitempty"`
		Status          string     `json:"status"`
		ItemPriceUsd    *float64   `json:"itemPriceUsd,omitempty"`
		MarginUsd       *float64   `json:"marginUsd,omitempty"`
		TotalQuoteUsd   *float64   `json:"totalQuoteUsd,omitempty"`
		MappedPackageId *string    `json:"mappedPackageId,omitempty"`
		MappedPackageNo *string    `json:"mappedPackageNo,omitempty"`
		ItemStatus      string            `json:"itemStatus"`
		OrderStatus     string            `json:"orderStatus"`
		Items           []assistedItemDTO `json:"items"`
	}

	_, _ = h.db.Exec(ctx, `
		UPDATE shopping_requests
		SET status = 'REJECTED',
		    reject_reason = 'Cancelled: Payment not received within 5 days'
		WHERE id = $1::uuid
		  AND status = 'QUOTED'
		  AND quoted_at IS NOT NULL
		  AND quoted_at < NOW() - INTERVAL '5 days'
		  AND deleted_at IS NULL
	`, reqID)

	err := h.db.QueryRow(ctx, `
		SELECT sr.id::text, sr.order_no, sr.created_at, u.name, u.suite_no, u.email, u.phone,
		       sr.product_name, sr.product_url, sr.qty, sr.notes, sr.brand, sr.color, sr.size,
		       sr.reject_reason, sr.quoted_at, sr.status,
		       sr.item_price_usd, sr.margin_usd, sr.total_quote_usd,
		       sr.mapped_package_id::text, p.package_no, sr.item_status, COALESCE(sr.order_status, '')
		FROM shopping_requests sr
		JOIN users u ON u.id = sr.user_id
		LEFT JOIN packages p ON p.id = sr.mapped_package_id
		WHERE sr.id = $1::uuid AND sr.deleted_at IS NULL
	`, reqID).Scan(&r.ID, &r.OrderNo, &r.RequestedAt, &r.CustomerName, &r.SuiteNo,
		&r.CustomerEmail, &r.CustomerPhone, &r.ProductName, &r.ProductUrl, &r.Qty, &r.Notes,
		&r.Brand, &r.Color, &r.Size, &r.RejectReason, &r.QuotedAt,
		&r.Status, &r.ItemPriceUsd, &r.MarginUsd, &r.TotalQuoteUsd,
		&r.MappedPackageId, &r.MappedPackageNo, &r.ItemStatus, &r.OrderStatus)
	if errors.Is(err, pgx.ErrNoRows) {
		c.JSON(http.StatusNotFound, gin.H{"error": "shopping request not found"})
		return
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}

	if itemRows, qErr := h.db.Query(ctx, `
		SELECT id::text, product_name, product_url, qty, notes,
		       brand, color, size, unit_price_usd::float8, available
		FROM shopping_request_items
		WHERE request_id = $1::uuid
		ORDER BY created_at ASC
	`, reqID); qErr == nil {
		for itemRows.Next() {
			var it assistedItemDTO
			if itemRows.Scan(&it.ID, &it.ProductName, &it.ProductURL, &it.Qty, &it.Notes,
				&it.Brand, &it.Color, &it.Size, &it.UnitPriceUsd, &it.Available) == nil {
				r.Items = append(r.Items, it)
			}
		}
		itemRows.Close()
	}
	if len(r.Items) == 0 {
		unitP := 0.0
		if r.ItemPriceUsd != nil && r.Qty > 0 {
			unitP = math.Round((*r.ItemPriceUsd/float64(r.Qty))*100) / 100
		}
		r.Items = []assistedItemDTO{{
			ID:           r.ID,
			ProductName:  r.ProductName,
			ProductURL:   r.ProductUrl,
			Qty:          r.Qty,
			Notes:        r.Notes,
			Brand:        r.Brand,
			Color:        r.Color,
			Size:         r.Size,
			UnitPriceUsd: unitP,
			Available:    true,
		}}
	}

	type invDTO struct {
		ID           string  `json:"id"`
		InvoiceNo    string  `json:"invoiceNo"`
		AmountUsd    float64 `json:"amountUsd"`
		Status       string  `json:"status"`
		ProofFileKey string  `json:"proofFileKey"`
	}
	var inv invDTO
	var hasInv bool
	if err := h.db.QueryRow(ctx, `
		SELECT id::text, invoice_no, amount_usd, status, COALESCE(proof_file_key, '')
		FROM invoices
		WHERE reference_id = $1::uuid AND type IN ('ASSISTED_PURCHASE', 'ASSISTED_SHOPPING')
		ORDER BY created_at DESC
		LIMIT 1
	`, reqID).Scan(&inv.ID, &inv.InvoiceNo, &inv.AmountUsd, &inv.Status, &inv.ProofFileKey); err == nil {
		hasInv = true
	}

	if hasInv {
		c.JSON(http.StatusOK, gin.H{"request": r, "invoice": inv})
		return
	}
	c.JSON(http.StatusOK, gin.H{"request": r})
}

func (h *AdminOpsHandler) UpdateShoppingOrderStatus(c *gin.Context) {
	reqID := c.Param("id")
	var req struct {
		OrderStatus string `json:"orderStatus"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid payload"})
		return
	}
	osVal := strings.ToUpper(strings.TrimSpace(req.OrderStatus))
	if osVal != "" && osVal != "ORDERED" && osVal != "RECEIVED" && osVal != "REFUNDED" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "orderStatus must be empty, ORDERED, RECEIVED, or REFUNDED"})
		return
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	ct, err := h.db.Exec(ctx, `
		UPDATE shopping_requests SET order_status = $2 WHERE id = $1::uuid AND deleted_at IS NULL
	`, reqID, osVal)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed updating order status"})
		return
	}
	if ct.RowsAffected() == 0 {
		c.JSON(http.StatusNotFound, gin.H{"error": "shopping request not found"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "orderStatus": osVal})
}

func (h *AdminOpsHandler) RejectShopping(c *gin.Context) {
	reqID := c.Param("id")
	var req struct {
		Reason string `json:"reason"`
	}
	_ = c.ShouldBindJSON(&req)
	reason := strings.TrimSpace(req.Reason)
	if reason == "" {
		reason = "Rejected by admin"
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	var userID, orderNo string
	err := h.db.QueryRow(ctx, `
		UPDATE shopping_requests
		SET status = 'REJECTED', reject_reason = $2
		WHERE id = $1::uuid AND status IN ('PENDING_QUOTE', 'QUOTED') AND deleted_at IS NULL
		RETURNING user_id::text, order_no
	`, reqID, reason).Scan(&userID, &orderNo)
	if errors.Is(err, pgx.ErrNoRows) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "shopping request not found or already paid/processed"})
		return
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}

	notifyCustomer(ctx, h.db, h.email, userID, "Request Rejected — "+orderNo, "Reason: "+reason, "/dashboard/assisted-shopping")

	c.JSON(http.StatusOK, gin.H{"orderNo": orderNo, "status": "REJECTED", "rejectReason": reason})
}

func (h *AdminOpsHandler) CompleteShopping(c *gin.Context) {
	reqID := c.Param("id")
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	var userID, orderNo string
	err := h.db.QueryRow(ctx, `
		UPDATE shopping_requests
		SET status = 'IN_WAREHOUSE'
		WHERE id = $1::uuid AND deleted_at IS NULL
		RETURNING user_id::text, order_no
	`, reqID).Scan(&userID, &orderNo)
	if errors.Is(err, pgx.ErrNoRows) {
		c.JSON(http.StatusNotFound, gin.H{"error": "shopping request not found"})
		return
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}
	notifyCustomer(ctx, h.db, nil, userID, "Shopping Completed — "+orderNo, "Your assisted shopping items have been purchased and are on the way to our warehouse.", "/dashboard/assisted-shopping")
	c.JSON(http.StatusOK, gin.H{"orderNo": orderNo, "status": "IN_WAREHOUSE"})
}

// ==================== INVOICES APPROVAL ====================

func (h *AdminOpsHandler) ApproveInvoicePayment(c *gin.Context) {
	invID := c.Param("id")
	actorID := c.GetString("userID")
	var req struct {
		Action string `json:"action" binding:"required,oneof=APPROVE REJECT"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "action must be APPROVE or REJECT"})
		return
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	tx, err := h.db.Begin(ctx)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}
	defer tx.Rollback(ctx)

	var invType, refID, userID, invNo string
	newStatus := "PAID"
	allowedFrom := `('PENDING_APPROVAL', 'UNPAID')`
	if req.Action == "REJECT" {
		newStatus = "REJECTED"
		allowedFrom = `('PENDING_APPROVAL')`
	}

	err = tx.QueryRow(ctx, fmt.Sprintf(`
		UPDATE invoices SET status = $1
		WHERE id = $2 AND status IN %s
		RETURNING type, reference_id::text, user_id::text, invoice_no
	`, allowedFrom), newStatus, invID).Scan(&invType, &refID, &userID, &invNo)
	if errors.Is(err, pgx.ErrNoRows) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invoice not found or invalid current status for this action"})
		return
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}

	if newStatus == "PAID" {
		if invType == "ASSISTED_PURCHASE" {
			_, _ = tx.Exec(ctx, `UPDATE shopping_requests SET status = 'PAID' WHERE id = $1`, refID)
		} else if invType == "SHIPPING_FREIGHT" {
			_, _ = tx.Exec(ctx, `UPDATE shipments SET payment_status = 'PAID', status = 'READY_TO_SHIP' WHERE id = $1`, refID)
		}
	}

	_, _ = tx.Exec(ctx, `
		INSERT INTO audit_logs (actor_user_id, action, entity_type, entity_id)
		VALUES ($1, $2, 'invoice', $3)
	`, actorID, "PAYMENT_"+req.Action, invID)

	if err := tx.Commit(ctx); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}
	notifyCustomer(ctx, h.db, h.email, userID, fmt.Sprintf("Invoice %s — %s", invNo, newStatus), "Payment review completed by admin.", "/dashboard/invoices")

	c.JSON(http.StatusOK, gin.H{"invoiceNo": invNo, "status": newStatus})
}

// ==================== SHIPMENTS & MANUAL CHECKPOINT ====================

func (h *AdminOpsHandler) ListShipments(c *gin.Context) {
	limit, offset := parsePagination(c, 20, 100)
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	rows, err := h.db.Query(ctx, `
		SELECT s.id::text, s.shipment_no, s.tracking_code, s.courier, s.courier_awb,
		       u.name, u.suite_no, s.to_country, s.created_at, s.status,
		       COUNT(sp.package_id)::int AS packages_count, s.payment_status, s.locked
		FROM shipments s
		JOIN users u ON u.id = s.user_id
		LEFT JOIN shipment_packages sp ON sp.shipment_id = s.id
		WHERE s.deleted_at IS NULL
		GROUP BY s.id, u.name, u.suite_no
		ORDER BY s.created_at DESC
		LIMIT $1 OFFSET $2
	`, limit, offset)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}
	defer rows.Close()

	type rowDTO struct {
		ID            string    `json:"id"`
		ShipmentNo    string    `json:"shipmentNo"`
		TrackingCode  string    `json:"trackingCode"`
		Courier       string    `json:"courier"`
		CourierAwb    string    `json:"courierAwb"`
		CustomerName  string    `json:"customerName"`
		SuiteNo       string    `json:"suiteNo"`
		ToCountry     string    `json:"toCountry"`
		CreatedAt     time.Time `json:"createdAt"`
		Status        string    `json:"status"`
		PackagesCount int       `json:"packagesCount"`
		Payment       string    `json:"payment"`
		Locked        bool      `json:"locked"`
	}
	items := []rowDTO{}
	for rows.Next() {
		var r rowDTO
		if err := rows.Scan(&r.ID, &r.ShipmentNo, &r.TrackingCode, &r.Courier, &r.CourierAwb,
			&r.CustomerName, &r.SuiteNo, &r.ToCountry, &r.CreatedAt, &r.Status,
			&r.PackagesCount, &r.Payment, &r.Locked); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "scan error"})
			return
		}
		items = append(items, r)
	}

	c.JSON(http.StatusOK, gin.H{"shipments": items})
}

func (h *AdminOpsHandler) AddTrackingEvent(c *gin.Context) {
	shipmentID := c.Param("id")
	var req struct {
		Location    string `json:"location" binding:"required"`
		Status      string `json:"status" binding:"required,oneof=WAREHOUSE_RECEIVED IN_TRANSIT CUSTOMS_CLEARANCE OUT_FOR_DELIVERY DELIVERED EXCEPTION_HOLD"`
		Description string `json:"description" binding:"required"`
		CourierAwb  string `json:"courierAwb"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid tracking event payload"})
		return
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	tx, err := h.db.Begin(ctx)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}
	defer tx.Rollback(ctx)

	var userID, shipmentNo, currentStatus, paymentStatus string
	err = tx.QueryRow(ctx, `
		SELECT user_id::text, shipment_no, status, payment_status FROM shipments WHERE id = $1::uuid AND deleted_at IS NULL FOR UPDATE
	`, shipmentID).Scan(&userID, &shipmentNo, &currentStatus, &paymentStatus)
	if errors.Is(err, pgx.ErrNoRows) {
		c.JSON(http.StatusNotFound, gin.H{"error": "shipment not found"})
		return
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}

	awb := strings.TrimSpace(req.CourierAwb)
	if (awb != "" || req.Status == "DELIVERED") && paymentStatus != "PAID" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "shipment payment must be PAID before assigning carrier AWB or marking delivered"})
		return
	}

	if awb != "" {
		nextStatus := "SHIPPED"
		if req.Status == "DELIVERED" || currentStatus == "DELIVERED" {
			nextStatus = "DELIVERED"
		}
		if _, err := tx.Exec(ctx, `
			UPDATE shipments SET courier_awb = $1, status = $2 WHERE id = $3::uuid
		`, awb, nextStatus, shipmentID); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "failed updating shipment AWB"})
			return
		}
		if _, err := tx.Exec(ctx, `
			UPDATE packages p
			SET status = 'SHIPPED'
			FROM shipment_packages sp
			WHERE sp.package_id = p.id AND sp.shipment_id = $1::uuid AND p.status != 'DELIVERED'
		`, shipmentID); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "failed updating linked packages"})
			return
		}
	} else if req.Status == "DELIVERED" {
		if _, err := tx.Exec(ctx, `
			UPDATE shipments SET status = 'DELIVERED' WHERE id = $1::uuid
		`, shipmentID); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "failed updating shipment status"})
			return
		}
		if _, err := tx.Exec(ctx, `
			UPDATE packages p
			SET status = 'DELIVERED'
			FROM shipment_packages sp
			WHERE sp.package_id = p.id AND sp.shipment_id = $1::uuid
		`, shipmentID); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "failed updating linked packages"})
			return
		}
	}

	var id string
	err = tx.QueryRow(ctx, `
		INSERT INTO tracking_events (shipment_id, timestamp_utc, location, status, description, source)
		VALUES ($1, NOW(), $2, $3, $4, 'MANUAL_ADMIN')
		RETURNING id::text
	`, shipmentID, strings.TrimSpace(req.Location), req.Status, strings.TrimSpace(req.Description)).Scan(&id)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "shipment not found or invalid data"})
		return
	}
	if err := tx.Commit(ctx); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}

	var trackingEmail *service.EmailService
	if req.Status == "DELIVERED" || req.Status == "EXCEPTION_HOLD" {
		trackingEmail = h.email
	}
	notifyCustomer(ctx, h.db, trackingEmail, userID, fmt.Sprintf("Shipment Update — %s", shipmentNo), fmt.Sprintf("[%s] %s — %s", req.Status, strings.TrimSpace(req.Location), strings.TrimSpace(req.Description)), "/dashboard/shipments")
	c.JSON(http.StatusCreated, gin.H{"id": id, "status": req.Status})
}

func (h *AdminOpsHandler) MarkShipmentReady(c *gin.Context) {
	shipmentID := c.Param("id")
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	var currentStatus string
	err := h.db.QueryRow(ctx, `
		SELECT status FROM shipments WHERE id = $1::uuid AND deleted_at IS NULL
	`, shipmentID).Scan(&currentStatus)
	if errors.Is(err, pgx.ErrNoRows) {
		c.JSON(http.StatusNotFound, gin.H{"error": "shipment not found"})
		return
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}
	if currentStatus == "SHIPPED" || currentStatus == "DELIVERED" || currentStatus == "CANCELLED" {
		c.JSON(http.StatusOK, gin.H{"ok": true, "status": currentStatus})
		return
	}

	if _, err := h.db.Exec(ctx, `
		UPDATE shipments SET status = 'READY_TO_SHIP' WHERE id = $1::uuid AND deleted_at IS NULL
	`, shipmentID); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed updating shipment status"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "status": "READY_TO_SHIP"})
}

func (h *AdminOpsHandler) DepartShipment(c *gin.Context) {
	shipmentID := c.Param("id")
	ctx, cancel := context.WithTimeout(c.Request.Context(), 8*time.Second)
	defer cancel()

	tx, err := h.db.Begin(ctx)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}
	defer tx.Rollback(ctx)

	var userID, shipmentNo, status, paymentStatus string
	err = tx.QueryRow(ctx, `
		SELECT user_id::text, shipment_no, status, payment_status FROM shipments WHERE id = $1::uuid AND deleted_at IS NULL FOR UPDATE
	`, shipmentID).Scan(&userID, &shipmentNo, &status, &paymentStatus)
	if errors.Is(err, pgx.ErrNoRows) {
		c.JSON(http.StatusNotFound, gin.H{"error": "shipment not found"})
		return
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}
	if paymentStatus != "PAID" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "shipment payment must be PAID before departing"})
		return
	}
	if status == "CANCELLED" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "cannot depart a cancelled shipment"})
		return
	}

	if _, err := tx.Exec(ctx, `
		UPDATE shipments SET status = 'SHIPPED' WHERE id = $1::uuid
	`, shipmentID); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed updating shipment"})
		return
	}

	if _, err := tx.Exec(ctx, `
		UPDATE packages p
		SET status = 'SHIPPED'
		FROM shipment_packages sp
		WHERE sp.package_id = p.id AND sp.shipment_id = $1::uuid
	`, shipmentID); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed updating linked packages"})
		return
	}

	_, _ = tx.Exec(ctx, `
		INSERT INTO tracking_events (shipment_id, timestamp_utc, location, status, description, source)
		VALUES ($1::uuid, NOW(), 'Tangerang Warehouse, ID', 'IN_TRANSIT', 'Departed from Origin', 'MANUAL_ADMIN')
	`, shipmentID)

	if err := tx.Commit(ctx); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}
	notifyCustomer(ctx, h.db, h.email, userID, "Shipment Departed — "+shipmentNo, "Your shipment has departed from Tangerang Warehouse.", "/dashboard/shipments")
	c.JSON(http.StatusOK, gin.H{"ok": true, "status": "SHIPPED"})
}

func (h *AdminOpsHandler) DiscardShipment(c *gin.Context) {
	shipmentID := c.Param("id")
	ctx, cancel := context.WithTimeout(c.Request.Context(), 8*time.Second)
	defer cancel()

	tx, err := h.db.Begin(ctx)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}
	defer tx.Rollback(ctx)

	var userID, shipmentNo, status, paymentStatus string
	err = tx.QueryRow(ctx, `
		SELECT user_id::text, shipment_no, status, payment_status FROM shipments WHERE id = $1::uuid AND deleted_at IS NULL FOR UPDATE
	`, shipmentID).Scan(&userID, &shipmentNo, &status, &paymentStatus)
	if errors.Is(err, pgx.ErrNoRows) {
		c.JSON(http.StatusNotFound, gin.H{"error": "shipment not found"})
		return
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}
	if paymentStatus == "PAID" || status == "SHIPPED" || status == "DELIVERED" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "cannot discard a paid or dispatched shipment"})
		return
	}

	if _, err := tx.Exec(ctx, `
		UPDATE packages p
		SET status = 'READY_TO_SEND'
		FROM shipment_packages sp
		WHERE sp.package_id = p.id AND sp.shipment_id = $1::uuid AND p.status = 'SHIP_REQUESTED'
	`, shipmentID); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed releasing packages"})
		return
	}

	if _, err := tx.Exec(ctx, `
		DELETE FROM shipment_packages WHERE shipment_id = $1::uuid
	`, shipmentID); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed unlinking packages"})
		return
	}

	if _, err := tx.Exec(ctx, `
		DELETE FROM invoices WHERE shipment_id = $1::uuid AND status != 'PAID'
	`, shipmentID); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed voiding unpaid invoice"})
		return
	}

	if _, err := tx.Exec(ctx, `
		UPDATE shipments SET status = 'CANCELLED', deleted_at = NOW() WHERE id = $1::uuid
	`, shipmentID); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed discarding shipment"})
		return
	}

	if err := tx.Commit(ctx); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "status": "CANCELLED"})
}

// ==================== CUSTOMERS, RACKS & CSV REPORTS ====================

func (h *AdminOpsHandler) ListCustomers(c *gin.Context) {
	limit, offset := parsePagination(c, 20, 100)
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	rows, err := h.db.Query(ctx, `
		SELECT u.id::text, u.suite_no, u.name, u.email, u.phone, u.verified, u.active, u.created_at,
		       COALESCE((SELECT country FROM customer_addresses WHERE user_id = u.id ORDER BY is_default DESC, created_at DESC LIMIT 1), 'Maldives') AS country,
		       COALESCE(ARRAY(SELECT address_line || ', ' || country FROM customer_addresses WHERE user_id = u.id ORDER BY is_default DESC, created_at DESC), ARRAY[]::text[]) AS addresses,
		       COALESCE((SELECT COUNT(*) FROM packages WHERE user_id = u.id AND deleted_at IS NULL), 0)::int AS packages_count,
		       COALESCE((SELECT COUNT(*) FROM shipments WHERE user_id = u.id AND deleted_at IS NULL), 0)::int AS shipments_count,
		       COALESCE((SELECT SUM(GREATEST(actual_weight_kg, vol_weight_kg)) FROM packages WHERE user_id = u.id AND deleted_at IS NULL), 0)::float8 AS total_weight_kg
		FROM users u
		WHERE u.role = 'CUSTOMER' AND u.deleted_at IS NULL
		ORDER BY u.created_at DESC
		LIMIT $1 OFFSET $2
	`, limit, offset)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}
	defer rows.Close()

	type custDTO struct {
		ID             string    `json:"id"`
		SuiteNo        string    `json:"suiteNo"`
		Name           string    `json:"name"`
		Email          string    `json:"email"`
		Phone          string    `json:"phone"`
		Country        string    `json:"country"`
		Addresses      []string  `json:"addresses"`
		Verified       bool      `json:"verified"`
		Active         bool      `json:"active"`
		PackagesCount  int       `json:"packagesCount"`
		ShipmentsCount int       `json:"shipmentsCount"`
		TotalWeightKg  float64   `json:"totalWeightKg"`
		CreatedAt      time.Time `json:"createdAt"`
	}
	items := []custDTO{}
	for rows.Next() {
		var u custDTO
		if err := rows.Scan(&u.ID, &u.SuiteNo, &u.Name, &u.Email, &u.Phone, &u.Verified, &u.Active, &u.CreatedAt, &u.Country, &u.Addresses, &u.PackagesCount, &u.ShipmentsCount, &u.TotalWeightKg); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "scan error"})
			return
		}
		items = append(items, u)
	}

	c.JSON(http.StatusOK, gin.H{"customers": items})
}

func (h *AdminOpsHandler) ToggleCustomerVerified(c *gin.Context) {
	custID := c.Param("id")
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	var verified bool
	err := h.db.QueryRow(ctx, `
		UPDATE users
		SET verified = NOT verified
		WHERE id = $1::uuid AND role = 'CUSTOMER' AND deleted_at IS NULL
		RETURNING verified
	`, custID).Scan(&verified)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "customer not found"})
		return
	}

	c.JSON(http.StatusOK, gin.H{"id": custID, "verified": verified})
}

func (h *AdminOpsHandler) ResendCustomerVerifyEmail(c *gin.Context) {
	custID := c.Param("id")
	ctx, cancel := context.WithTimeout(c.Request.Context(), 8*time.Second)
	defer cancel()

	var email, name string
	if err := h.db.QueryRow(ctx, `
		SELECT email, name FROM users
		WHERE id = $1::uuid AND role = 'CUSTOMER' AND deleted_at IS NULL
	`, custID).Scan(&email, &name); err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "customer not found"})
		return
	}

	rawToken, err := randomHex(24)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to generate verification token"})
		return
	}
	if _, err := h.db.Exec(ctx, `
		INSERT INTO email_verifications (user_id, token_hash, expires_at)
		VALUES ($1::uuid, $2, NOW() + INTERVAL '24 hours')
	`, custID, hashToken(rawToken)); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}

	verifyURL := fmt.Sprintf("%s/auth/verify-email?token=%s", strings.TrimRight(os.Getenv("APP_BASE_URL"), "/"), rawToken)
	if strings.TrimSpace(os.Getenv("APP_BASE_URL")) == "" {
		verifyURL = fmt.Sprintf("http://localhost:3000/auth/verify-email?token=%s", rawToken)
	}
	_ = h.email.SendTransactional(ctx, email, name, "Verify Your IndoRaajje Account", fmt.Sprintf(
		"<p>Hi %s,</p><p>Please verify your IndoRaajje account by clicking the link below:</p><p><a href=\"%s\">Verify Email</a></p><p>This link expires in 24 hours.</p>",
		html.EscapeString(name), verifyURL,
	))

	c.JSON(http.StatusOK, gin.H{"sent": true, "email": email})
}

func (h *AdminOpsHandler) CreateCustomer(c *gin.Context) {
	var body struct {
		Name        string `json:"name" binding:"required,min=2,max=100"`
		Email       string `json:"email" binding:"required,email"`
		Phone       string `json:"phone"`
		Password    string `json:"password"`
		Country     string `json:"country"`
		AddressLine string `json:"addressLine"`
		Verified    *bool  `json:"verified"`
		Active      *bool  `json:"active"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid customer payload"})
		return
	}

	pw := strings.TrimSpace(body.Password)
	autoGeneratedPw := false
	if pw == "" {
		autoGeneratedPw = true
		randPw, genErr := randomHex(16)
		if genErr != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to generate initial password"})
			return
		}
		pw = randPw
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(pw), bcrypt.DefaultCost)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to hash password"})
		return
	}

	country := strings.TrimSpace(body.Country)
	if country == "" {
		country = "Maldives"
	}
	verified := true
	if body.Verified != nil {
		verified = *body.Verified
	}
	active := true
	if body.Active != nil {
		active = *body.Active
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 8*time.Second)
	defer cancel()

	tx, err := h.db.Begin(ctx)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}
	defer tx.Rollback(ctx)

	suiteNo := generateSuiteCode()
	email := strings.ToLower(strings.TrimSpace(body.Email))

	var id string
	err = tx.QueryRow(ctx, `
		INSERT INTO users (suite_no, name, email, phone, password_hash, auth_provider, role, verified, active)
		VALUES ($1, $2, $3, $4, $5, 'LOCAL', 'CUSTOMER', $6, $7)
		RETURNING id::text
	`, suiteNo, strings.TrimSpace(body.Name), email, strings.TrimSpace(body.Phone), string(hash), verified, active).Scan(&id)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			c.JSON(http.StatusConflict, gin.H{"error": "email already exists"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to create customer"})
		return
	}

	addrLine := strings.TrimSpace(body.AddressLine)
	if addrLine == "" {
		addrLine = "Main Address"
	}
	_, _ = tx.Exec(ctx, `
		INSERT INTO customer_addresses (user_id, label, country, city, address_line, is_default)
		VALUES ($1, 'Main Address', $2, '', $3, TRUE)
	`, id, country, addrLine)

	if err := tx.Commit(ctx); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}

	if autoGeneratedPw {
		if rawReset, genErr := randomHex(24); genErr == nil {
			_, _ = h.db.Exec(ctx, `
				INSERT INTO password_resets (user_id, token_hash, expires_at)
				VALUES ($1::uuid, $2, NOW() + INTERVAL '24 hours')
			`, id, hashToken(rawReset))
			baseURL := strings.TrimRight(os.Getenv("APP_BASE_URL"), "/")
			if baseURL == "" {
				baseURL = "http://localhost:3000"
			}
			resetURL := fmt.Sprintf("%s/auth/reset-password?token=%s", baseURL, rawReset)
			_ = h.email.SendTransactional(ctx, email, strings.TrimSpace(body.Name), "Set Your IndoRaajje Account Password", fmt.Sprintf(
				"<p>Hi %s,</p><p>Your IndoRaajje account (Suite ID: <strong>%s</strong>) has been created.</p><p>Please set your password using the link below:</p><p><a href=\"%s\">Set Password</a></p>",
				html.EscapeString(strings.TrimSpace(body.Name)), suiteNo, resetURL,
			))
		}
	}

	c.JSON(http.StatusCreated, gin.H{
		"customer": gin.H{
			"id":        id,
			"suiteNo":   suiteNo,
			"name":      strings.TrimSpace(body.Name),
			"email":     email,
			"phone":     strings.TrimSpace(body.Phone),
			"country":   country,
			"verified":  verified,
			"active":    active,
			"addresses": []string{fmt.Sprintf("%s, %s", addrLine, country)},
		},
	})
}

func (h *AdminOpsHandler) AddCustomerAddress(c *gin.Context) {
	customerID := c.Param("id")
	var body struct {
		AddressLine string `json:"addressLine" binding:"required,min=3"`
		Country     string `json:"country"`
		Label       string `json:"label"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "addressLine is required"})
		return
	}
	country := strings.TrimSpace(body.Country)
	if country == "" {
		country = "Maldives"
	}
	label := strings.TrimSpace(body.Label)
	if label == "" {
		label = "Additional Address"
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	var id string
	err := h.db.QueryRow(ctx, `
		INSERT INTO customer_addresses (user_id, label, country, city, address_line, is_default)
		VALUES ($1, $2, $3, '', $4, FALSE)
		RETURNING id::text
	`, customerID, label, country, strings.TrimSpace(body.AddressLine)).Scan(&id)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to add customer address"})
		return
	}

	c.JSON(http.StatusCreated, gin.H{
		"id":      id,
		"address": fmt.Sprintf("%s, %s", strings.TrimSpace(body.AddressLine), country),
	})
}

func (h *AdminOpsHandler) ListRacks(c *gin.Context) {
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	rows, err := h.db.Query(ctx, `SELECT id::text, code, zone, capacity, active FROM racks ORDER BY code ASC`)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}
	defer rows.Close()

	type rackDTO struct {
		ID       string `json:"id"`
		Code     string `json:"code"`
		Zone     string `json:"zone"`
		Capacity int    `json:"capacity"`
		Active   bool   `json:"active"`
	}
	items := []rackDTO{}
	for rows.Next() {
		var r rackDTO
		if err := rows.Scan(&r.ID, &r.Code, &r.Zone, &r.Capacity, &r.Active); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "scan error"})
			return
		}
		items = append(items, r)
	}
	c.JSON(http.StatusOK, gin.H{"racks": items})
}

func (h *AdminOpsHandler) CreateRack(c *gin.Context) {
	var req struct {
		Code     string `json:"code" binding:"required"`
		Zone     string `json:"zone"`
		Capacity int    `json:"capacity" binding:"required,gt=0"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid rack payload"})
		return
	}
	if req.Zone == "" {
		req.Zone = "MAIN"
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	var id string
	err := h.db.QueryRow(ctx, `
		INSERT INTO racks (code, zone, capacity, active) VALUES ($1, $2, $3, TRUE) RETURNING id::text
	`, strings.ToUpper(strings.TrimSpace(req.Code)), strings.TrimSpace(req.Zone), req.Capacity).Scan(&id)
	if err != nil {
		c.JSON(http.StatusConflict, gin.H{"error": "rack code already exists"})
		return
	}

	c.JSON(http.StatusCreated, gin.H{"id": id, "code": strings.ToUpper(strings.TrimSpace(req.Code))})
}

func sanitizeCSVCell(val string) string {
	if val == "" {
		return val
	}
	switch val[0] {
	case '=', '+', '-', '@', '\t', '\r':
		return "'" + val
	}
	return val
}

func sanitizeCSVRow(cells []string) []string {
	out := make([]string, len(cells))
	for i, c := range cells {
		out[i] = sanitizeCSVCell(c)
	}
	return out
}

func (h *AdminOpsHandler) ExportReportCSV(c *gin.Context) {
	reportType := c.Param("type")
	ctx, cancel := context.WithTimeout(c.Request.Context(), 8*time.Second)
	defer cancel()

	var buf bytes.Buffer
	w := csv.NewWriter(&buf)

	switch reportType {
	case "packages":
		_ = w.Write([]string{"PackageNo", "SuiteNo", "Source", "WeightKg", "Status", "ReceivedAt"})
		rows, err := h.db.Query(ctx, `
			SELECT p.package_no, u.suite_no, p.source, p.actual_weight_kg, p.status, p.received_at
			FROM packages p JOIN users u ON u.id = p.user_id
			WHERE p.deleted_at IS NULL ORDER BY p.received_at DESC LIMIT 1000
		`)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
			return
		}
		defer rows.Close()
		for rows.Next() {
			var pNo, sNo, src, st string
			var wt float64
			var dt time.Time
			if rows.Scan(&pNo, &sNo, &src, &wt, &st, &dt) == nil {
				_ = w.Write(sanitizeCSVRow([]string{pNo, sNo, src, fmt.Sprintf("%.2f", wt), st, dt.Format(time.RFC3339)}))
			}
		}
	case "revenue":
		_ = w.Write([]string{"InvoiceNo", "SuiteNo", "Type", "AmountIDR", "AmountUSD", "AmountMVR", "Status", "CreatedAt"})
		rows, err := h.db.Query(ctx, `
			SELECT i.invoice_no, u.suite_no, i.type, i.amount_idr, i.amount_usd, i.amount_mvr, i.status, i.created_at
			FROM invoices i JOIN users u ON u.id = i.user_id
			ORDER BY i.created_at DESC LIMIT 1000
		`)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
			return
		}
		defer rows.Close()
		for rows.Next() {
			var iNo, sNo, tp, st string
			var idr, usd, mvr float64
			var dt time.Time
			if rows.Scan(&iNo, &sNo, &tp, &idr, &usd, &mvr, &st, &dt) == nil {
				_ = w.Write(sanitizeCSVRow([]string{iNo, sNo, tp, fmt.Sprintf("%.0f", idr), fmt.Sprintf("%.2f", usd), fmt.Sprintf("%.2f", mvr), st, dt.Format(time.RFC3339)}))
			}
		}
	default:
		c.JSON(http.StatusBadRequest, gin.H{"error": "unsupported report type (use packages or revenue)"})
		return
	}

	w.Flush()
	c.Header("Content-Type", "text/csv")
	c.Header("Content-Disposition", fmt.Sprintf("attachment; filename=%s-report.csv", reportType))
	c.Data(http.StatusOK, "text/csv", buf.Bytes())
}

// FindPackageByTracking locates an active warehouse package by local tracking number or package_no.
func (h *AdminOpsHandler) FindPackageByTracking(c *gin.Context) {
	tracking := strings.TrimSpace(c.Param("tracking"))
	if tracking == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "tracking number is required"})
		return
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	var pkg struct {
		ID           string `json:"id"`
		PackageNo    string `json:"packageNo"`
		TrackingNo   string `json:"trackingNo"`
		CustomerName string `json:"customerName"`
		SuiteNo      string `json:"suiteNo"`
		Rack         string `json:"rack"`
		Status       string `json:"status"`
	}
	err := h.db.QueryRow(ctx, `
		SELECT p.id::text, p.package_no, p.local_tracking_no, u.name, u.suite_no, COALESCE(r.code, '-'), p.status
		FROM packages p
		JOIN users u ON u.id = p.user_id
		LEFT JOIN racks r ON r.id = p.rack_id
		WHERE p.deleted_at IS NULL
		  AND (LOWER(p.local_tracking_no) = LOWER($1) OR LOWER(p.package_no) = LOWER($1))
		LIMIT 1
	`, tracking).Scan(&pkg.ID, &pkg.PackageNo, &pkg.TrackingNo, &pkg.CustomerName, &pkg.SuiteNo, &pkg.Rack, &pkg.Status)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "package not found"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"package": pkg})
}

// GetPackageDetail returns a single warehouse package along with its mapped package_items.
func (h *AdminOpsHandler) GetPackageDetail(c *gin.Context) {
	id := c.Param("id")
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	var pkg struct {
		ID                  string    `json:"id"`
		PackageNo           string    `json:"packageNo"`
		Rack                string    `json:"rack"`
		TrackingNo          string    `json:"trackingNo"`
		CourierLocal        string    `json:"courierLocal"`
		CustomerName        string    `json:"customerName"`
		CustomerEmail       string    `json:"customerEmail"`
		CustomerPhone       string    `json:"customerPhone"`
		SuiteNo             string    `json:"suiteNo"`
		Description         string    `json:"description"`
		CreatedByName       string    `json:"createdByName"`
		ReceivedAt          time.Time `json:"receivedAt"`
		WeightKg            float64   `json:"weightKg"`
		LengthCm            float64   `json:"lengthCm"`
		WidthCm             float64   `json:"widthCm"`
		HeightCm            float64   `json:"heightCm"`
		VolWeightKg         float64   `json:"volWeightKg"`
		InvoiceVerifyStatus string    `json:"invoiceVerifyStatus"`
		InvoiceFileKey      string    `json:"invoiceFileKey"`
		Status              string    `json:"status"`
		PhotoKeys           []string  `json:"photoKeys"`
	}
	err := h.db.QueryRow(ctx, `
		SELECT p.id::text, p.package_no, COALESCE(r.code, '-'), p.local_tracking_no, p.courier_local,
		       u.name, COALESCE(u.email, ''), COALESCE(u.phone, ''), u.suite_no, COALESCE(p.description, ''),
		       COALESCE(NULLIF(p.created_by_name, ''), 'Admin Indo'),
		       p.received_at, p.actual_weight_kg, p.length_cm, p.width_cm, p.height_cm, p.vol_weight_kg,
		       p.invoice_verify_status, COALESCE(p.invoice_file_key, ''), p.status, COALESCE(p.photo_keys, '[]'::jsonb)
		FROM packages p
		JOIN users u ON u.id = p.user_id
		LEFT JOIN racks r ON r.id = p.rack_id
		WHERE p.id = $1::uuid AND p.deleted_at IS NULL
	`, id).Scan(&pkg.ID, &pkg.PackageNo, &pkg.Rack, &pkg.TrackingNo, &pkg.CourierLocal,
		&pkg.CustomerName, &pkg.CustomerEmail, &pkg.CustomerPhone, &pkg.SuiteNo, &pkg.Description,
		&pkg.CreatedByName,
		&pkg.ReceivedAt, &pkg.WeightKg, &pkg.LengthCm, &pkg.WidthCm, &pkg.HeightCm, &pkg.VolWeightKg,
		&pkg.InvoiceVerifyStatus, &pkg.InvoiceFileKey, &pkg.Status, &pkg.PhotoKeys)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "package not found"})
		return
	}

	type itemDTO struct {
		ID                string  `json:"id"`
		ShoppingRequestID *string `json:"shoppingRequestId,omitempty"`
		Name              string  `json:"name"`
		Brand             string  `json:"brand"`
		Variation         string  `json:"variation"`
		Qty               int     `json:"qty"`
		Amount            float64 `json:"amount"`
	}
	rows, err := h.db.Query(ctx, `
		SELECT id::text, shopping_request_id::text, name, COALESCE(brand, ''), COALESCE(variation, ''), qty, unit_price_usd
		FROM package_items
		WHERE package_id = $1::uuid
		ORDER BY created_at ASC
	`, id)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}
	defer rows.Close()

	pkgItems := []itemDTO{}
	for rows.Next() {
		var it itemDTO
		if rows.Scan(&it.ID, &it.ShoppingRequestID, &it.Name, &it.Brand, &it.Variation, &it.Qty, &it.Amount) == nil {
			pkgItems = append(pkgItems, it)
		}
	}

	c.JSON(http.StatusOK, gin.H{"package": pkg, "items": pkgItems})
}

// MapShoppingItems links a shopping request to a warehouse package and creates package_items.
func (h *AdminOpsHandler) MapShoppingItems(c *gin.Context) {
	srID := c.Param("id")
	var req struct {
		PackageID string `json:"packageId" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "packageId is required"})
		return
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	var pkgNo, pkgUserID string
	if err := h.db.QueryRow(ctx, `
		SELECT package_no, user_id::text FROM packages WHERE id = $1::uuid AND deleted_at IS NULL
	`, req.PackageID).Scan(&pkgNo, &pkgUserID); err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "target package not found"})
		return
	}

	var srUserID, srStatus, productName, orderNo string
	var qty int
	var itemPrice *float64
	if err := h.db.QueryRow(ctx, `
		SELECT user_id::text, status, product_name, qty, item_price_usd, order_no
		FROM shopping_requests WHERE id = $1::uuid AND deleted_at IS NULL
	`, srID).Scan(&srUserID, &srStatus, &productName, &qty, &itemPrice, &orderNo); err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "shopping request not found"})
		return
	}
	if srUserID != pkgUserID {
		c.JSON(http.StatusBadRequest, gin.H{"error": "shopping request belongs to a different customer"})
		return
	}
	if srStatus != "PAID" && srStatus != "PURCHASED" && srStatus != "IN_WAREHOUSE" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "shopping request must be paid before mapping to a package"})
		return
	}

	if _, err := h.db.Exec(ctx, `
		UPDATE shopping_requests
		SET mapped_package_id = $2::uuid, item_status = 'RECEIVED', status = 'IN_WAREHOUSE'
		WHERE id = $1::uuid AND deleted_at IS NULL
	`, srID, req.PackageID); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed updating shopping request"})
		return
	}

	unitPrice := 0.0
	if itemPrice != nil && qty > 0 {
		unitPrice = math.Round((*itemPrice/float64(qty))*100) / 100
	}

	_, err := h.db.Exec(ctx, `
		INSERT INTO package_items (package_id, shopping_request_id, name, qty, unit_price_usd)
		VALUES ($1::uuid, $2::uuid, $3, $4, $5)
		ON CONFLICT (package_id, shopping_request_id) WHERE shopping_request_id IS NOT NULL DO NOTHING
	`, req.PackageID, srID, productName, qty, unitPrice)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed creating package item"})
		return
	}

	notifyCustomer(ctx, h.db, nil, pkgUserID, "Item Arrived at Warehouse — "+orderNo, fmt.Sprintf("Your item %q has arrived at our Tangerang warehouse and was mapped to package %s.", productName, pkgNo), "/dashboard/warehouse")

	c.JSON(http.StatusOK, gin.H{
		"ok":              true,
		"mappedPackageId": req.PackageID,
		"mappedPackageNo": pkgNo,
		"itemStatus":      "RECEIVED",
	})
}

func (h *AdminOpsHandler) GetShipmentDetail(c *gin.Context) {
	shipmentID := c.Param("id")
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	var sh struct {
		ID            string    `json:"id"`
		ShipmentNo    string    `json:"shipmentNo"`
		TrackingCode  string    `json:"trackingCode"`
		Courier       string    `json:"courier"`
		CourierAwb    string    `json:"courierAwb"`
		ToCountry     string    `json:"toCountry"`
		TotalWeightKg float64   `json:"totalWeightKg"`
		ShippingFee   float64   `json:"shippingFeeUsd"`
		Status        string    `json:"status"`
		Payment       string    `json:"payment"`
		Locked        bool      `json:"locked"`
		CreatedAt     time.Time `json:"createdAt"`
		InvoiceID     string          `json:"invoiceId"`
		InvoiceNo     string          `json:"invoiceNo"`
		PhotoKeys     []string        `json:"photoKeys"`
		Pieces        json.RawMessage `json:"pieces"`
	}
	var billTo struct {
		Company     string `json:"company"`
		Name        string `json:"name"`
		Email       string `json:"email"`
		Phone       string `json:"phone"`
		SuiteNo     string `json:"suiteNo"`
		AddressLine string `json:"addressLine"`
		City        string `json:"city"`
		PostalCode  string `json:"postalCode"`
		Country     string `json:"country"`
	}

	err := h.db.QueryRow(ctx, `
		SELECT s.id::text, s.shipment_no, s.tracking_code, s.courier, COALESCE(s.courier_awb, ''),
		       s.to_country, s.total_weight_kg, s.shipping_fee_usd, s.status,
		       s.payment_status, s.locked, s.created_at,
		       COALESCE(i.id::text, ''), COALESCE(i.invoice_no, ''), COALESCE(s.photo_keys, '[]'::jsonb), COALESCE(s.pieces, '[]'::jsonb),
		       u.name, COALESCE(u.email, ''), COALESCE(u.phone, ''), u.suite_no,
		       COALESCE(a.address_line, ''), COALESCE(a.city, ''), COALESCE(a.postal_code, ''), COALESCE(a.country, '')
		FROM shipments s
		JOIN users u ON u.id = s.user_id
		JOIN customer_addresses a ON a.id = s.address_id
		LEFT JOIN invoices i ON i.reference_id = s.id AND i.type = 'SHIPPING_FREIGHT'
		WHERE (s.id::text = $1 OR LOWER(s.shipment_no) = LOWER($1))
		  AND s.deleted_at IS NULL
		LIMIT 1
	`, shipmentID).Scan(
		&sh.ID, &sh.ShipmentNo, &sh.TrackingCode, &sh.Courier, &sh.CourierAwb,
		&sh.ToCountry, &sh.TotalWeightKg, &sh.ShippingFee, &sh.Status,
		&sh.Payment, &sh.Locked, &sh.CreatedAt,
		&sh.InvoiceID, &sh.InvoiceNo, &sh.PhotoKeys, &sh.Pieces,
		&billTo.Name, &billTo.Email, &billTo.Phone, &billTo.SuiteNo,
		&billTo.AddressLine, &billTo.City, &billTo.PostalCode, &billTo.Country,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		c.JSON(http.StatusNotFound, gin.H{"error": "shipment not found"})
		return
	}
	if err != nil {
		fmt.Printf("[GetShipmentDetail] scan error for %s: %v\n", shipmentID, err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}

	type pkgDTO struct {
		ID               string  `json:"id"`
		PackageNo        string  `json:"packageNo"`
		TrackingNo       string  `json:"trackingNo"`
		Courier          string  `json:"courier"`
		ActualWeightKg   float64 `json:"actualWeightKg"`
		VolWeightKg      float64 `json:"volWeightKg"`
		DeclaredValueUsd float64 `json:"declaredValueUsd"`
		Description      string  `json:"description"`
		Categories       string  `json:"categories"`
		RackCode         string  `json:"rackCode"`
	}
	pkgRows, err := h.db.Query(ctx, `
		SELECT p.id::text, p.package_no, p.local_tracking_no, p.courier_local,
		       p.actual_weight_kg, p.vol_weight_kg, p.declared_value_usd,
		       p.description, COALESCE(NULLIF(p.categories, ''), 'GENERAL CARGO'), COALESCE(r.code, '-')
		FROM shipment_packages sp
		JOIN packages p ON p.id = sp.package_id
		LEFT JOIN racks r ON r.id = p.rack_id
		WHERE sp.shipment_id = $1::uuid AND p.deleted_at IS NULL
		ORDER BY p.package_no ASC
	`, sh.ID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed loading shipment packages"})
		return
	}
	defer pkgRows.Close()

	packages := []pkgDTO{}
	pkgByID := map[string]pkgDTO{}
	for pkgRows.Next() {
		var p pkgDTO
		if err := pkgRows.Scan(&p.ID, &p.PackageNo, &p.TrackingNo, &p.Courier,
			&p.ActualWeightKg, &p.VolWeightKg, &p.DeclaredValueUsd, &p.Description, &p.Categories, &p.RackCode); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "scan error"})
			return
		}
		packages = append(packages, p)
		pkgByID[p.ID] = p
	}

	type invoiceItemDTO struct {
		PackageID       string  `json:"packageId"`
		PackageNo       string  `json:"packageNo"`
		PackageWeightKg float64 `json:"packageWeightKg"`
		Name            string  `json:"name"`
		Detail          string  `json:"detail"`
		Brand           string  `json:"brand"`
		Qty             int     `json:"qty"`
		Unit            string  `json:"unit"`
		UnitPriceUsd    float64 `json:"unitPriceUsd"`
		TotalAmountUsd  float64 `json:"totalAmountUsd"`
	}
	itemRows, err := h.db.Query(ctx, `
		SELECT pi.package_id::text, p.package_no, p.actual_weight_kg,
		       pi.name, pi.detail, pi.brand, pi.qty, pi.unit, pi.unit_price_usd
		FROM shipment_packages sp
		JOIN packages p ON p.id = sp.package_id
		JOIN package_items pi ON pi.package_id = p.id
		WHERE sp.shipment_id = $1::uuid AND p.deleted_at IS NULL
		ORDER BY p.package_no ASC, pi.created_at ASC
	`, sh.ID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed loading invoice items"})
		return
	}
	defer itemRows.Close()

	items := []invoiceItemDTO{}
	hasItemsForPkg := map[string]bool{}
	for itemRows.Next() {
		var it invoiceItemDTO
		if err := itemRows.Scan(&it.PackageID, &it.PackageNo, &it.PackageWeightKg,
			&it.Name, &it.Detail, &it.Brand, &it.Qty, &it.Unit, &it.UnitPriceUsd); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "scan error"})
			return
		}
		it.TotalAmountUsd = float64(it.Qty) * it.UnitPriceUsd
		items = append(items, it)
		hasItemsForPkg[it.PackageID] = true
	}

	// Fallback row for packages without mapped package_items (e.g. Self Shopping)
	for _, p := range packages {
		if hasItemsForPkg[p.ID] {
			continue
		}
		desc := strings.TrimSpace(p.Description)
		if desc == "" || strings.EqualFold(desc, p.PackageNo) {
			desc = "General Goods"
		}
		items = append(items, invoiceItemDTO{
			PackageID:       p.ID,
			PackageNo:       p.PackageNo,
			PackageWeightKg: p.ActualWeightKg,
			Name:            desc,
			Detail:          "-",
			Brand:           "-",
			Qty:             1,
			Unit:            "PCS",
			UnitPriceUsd:    p.DeclaredValueUsd,
			TotalAmountUsd:  p.DeclaredValueUsd,
		})
	}

	type eventDTO struct {
		ID           string    `json:"id"`
		TimestampUtc time.Time `json:"timestampUtc"`
		Location     string    `json:"location"`
		Status       string    `json:"status"`
		Description  string    `json:"description"`
	}
	evRows, err := h.db.Query(ctx, `
		SELECT id::text, timestamp_utc, location, status, description
		FROM tracking_events
		WHERE shipment_id = $1::uuid
		ORDER BY timestamp_utc DESC
	`, sh.ID)
	events := []eventDTO{}
	if err == nil {
		defer evRows.Close()
		for evRows.Next() {
			var ev eventDTO
			if sErr := evRows.Scan(&ev.ID, &ev.TimestampUtc, &ev.Location, &ev.Status, &ev.Description); sErr == nil {
				events = append(events, ev)
			}
		}
	}

	c.JSON(http.StatusOK, gin.H{
		"shipment": sh,
		"billTo":   billTo,
		"packages": packages,
		"items":    items,
		"events":   events,
	})
}

func (h *AdminOpsHandler) AddPackagePhoto(c *gin.Context) {
	h.appendPhotoKey(c, "packages")
}

func (h *AdminOpsHandler) DeletePackagePhoto(c *gin.Context) {
	id := c.Param("id")
	var req struct {
		Index int `json:"index"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || req.Index < 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid index"})
		return
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	var photoKeys []string
	if err := h.db.QueryRow(ctx, `
		SELECT COALESCE(photo_keys, '[]'::jsonb) FROM packages WHERE id = $1::uuid AND deleted_at IS NULL
	`, id).Scan(&photoKeys); err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "package not found"})
		return
	}
	if req.Index >= len(photoKeys) {
		c.JSON(http.StatusOK, gin.H{"photoKeys": photoKeys})
		return
	}
	updated := append(photoKeys[:req.Index], photoKeys[req.Index+1:]...)
	if updated == nil {
		updated = []string{}
	}
	updatedJSON, _ := json.Marshal(updated)
	if _, err := h.db.Exec(ctx, `
		UPDATE packages SET photo_keys = $2::jsonb WHERE id = $1::uuid AND deleted_at IS NULL
	`, id, string(updatedJSON)); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed deleting photo"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"photoKeys": updated})
}

func (h *AdminOpsHandler) AddShipmentPhoto(c *gin.Context) {
	h.appendPhotoKey(c, "shipments")
}

func (h *AdminOpsHandler) appendPhotoKey(c *gin.Context, table string) {
	if table != "packages" && table != "shipments" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid target"})
		return
	}
	id := c.Param("id")
	var req struct {
		ObjectKey string `json:"objectKey" binding:"required,min=5"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "objectKey is required"})
		return
	}
	objectKey := strings.TrimSpace(req.ObjectKey)
	if !strings.HasPrefix(objectKey, "package_photo/") && !strings.HasPrefix(objectKey, "data:image/") {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid photo objectKey"})
		return
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	var photoKeys []string
	query := fmt.Sprintf(`
		UPDATE %s
		SET photo_keys = COALESCE(photo_keys, '[]'::jsonb) || jsonb_build_array($2::text)
		WHERE id = $1::uuid AND deleted_at IS NULL
		RETURNING photo_keys
	`, table)
	if err := h.db.QueryRow(ctx, query, id, objectKey).Scan(&photoKeys); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			c.JSON(http.StatusNotFound, gin.H{"error": "record not found"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed saving photo"})
		return
	}

	c.JSON(http.StatusOK, gin.H{"photoKeys": photoKeys})
}

// UpdateShoppingItem allows both ADMIN and SUPER_ADMIN to edit product details/price even after quotation is sent.
func (h *AdminOpsHandler) UpdateShoppingItem(c *gin.Context) {
	reqID := c.Param("id")
	var req struct {
		ItemID       string   `json:"itemId"`
		ProductName  string   `json:"productName"`
		Brand        string   `json:"brand"`
		Notes        string   `json:"notes"`
		Color        string   `json:"color"`
		Size         string   `json:"size"`
		UnitPriceUsd *float64 `json:"unitPriceUsd"`
		Available    *bool    `json:"available"`
		ItemPriceUsd *float64 `json:"itemPriceUsd"`
		MarginUsd    *float64 `json:"marginUsd"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid payload"})
		return
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	tx, err := h.db.Begin(ctx)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}
	defer tx.Rollback(ctx)

	var srStatus string
	var curPrice, curMargin float64
	if err := tx.QueryRow(ctx, `
		SELECT status, COALESCE(item_price_usd, 0)::float8, COALESCE(margin_usd, 0)::float8
		FROM shopping_requests WHERE id = $1::uuid AND deleted_at IS NULL FOR UPDATE
	`, reqID).Scan(&srStatus, &curPrice, &curMargin); err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "shopping request not found"})
		return
	}
	if srStatus != "PENDING_QUOTE" && srStatus != "QUOTED" && srStatus != "APPROVED" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "cannot edit item price after payment or purchase"})
		return
	}

	if req.ItemID != "" {
		avail := true
		if req.Available != nil {
			avail = *req.Available
		}
		unitP := 0.0
		if req.UnitPriceUsd != nil && *req.UnitPriceUsd >= 0 {
			unitP = *req.UnitPriceUsd
		}
		_, _ = tx.Exec(ctx, `
			UPDATE shopping_request_items
			SET product_name = COALESCE(NULLIF($2, ''), product_name),
			    brand = $3,
			    notes = $4,
			    color = $5,
			    size = $6,
			    unit_price_usd = $7,
			    available = $8
			WHERE id = $1::uuid AND request_id = $9::uuid
		`, req.ItemID, strings.TrimSpace(req.ProductName), strings.TrimSpace(req.Brand),
			strings.TrimSpace(req.Notes), strings.TrimSpace(req.Color), strings.TrimSpace(req.Size),
			unitP, avail, reqID)
	}

	if req.ItemPriceUsd != nil && *req.ItemPriceUsd >= 0 {
		curPrice = *req.ItemPriceUsd
	}
	if req.MarginUsd != nil && *req.MarginUsd >= 0 {
		curMargin = *req.MarginUsd
	}
	total := math.Round((curPrice+curMargin)*100) / 100

	var orderNo string
	err = tx.QueryRow(ctx, `
		UPDATE shopping_requests
		SET product_name = COALESCE(NULLIF($2, ''), product_name),
		    brand = $3,
		    notes = $4,
		    color = $5,
		    size = $6,
		    item_price_usd = NULLIF($7::numeric, 0),
		    margin_usd = NULLIF($8::numeric, 0),
		    total_quote_usd = NULLIF($9::numeric, 0)
		WHERE id = $1::uuid AND deleted_at IS NULL
		RETURNING order_no
	`, reqID, strings.TrimSpace(req.ProductName), strings.TrimSpace(req.Brand),
		strings.TrimSpace(req.Notes), strings.TrimSpace(req.Color), strings.TrimSpace(req.Size),
		curPrice, curMargin, total).Scan(&orderNo)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}

	if srStatus == "APPROVED" {
		idrRate, mvrRate := loadActiveCurrencyRates(ctx, h.db)
		amountIdr, amountUsd, amountMvr := lockCurrenciesFromUsdWithRates(total, idrRate, mvrRate)
		_, _ = tx.Exec(ctx, `
			UPDATE invoices
			SET amount_idr = $2, amount_usd = $3, amount_mvr = $4
			WHERE reference_id = $1::uuid AND type = 'ASSISTED_PURCHASE' AND status = 'UNPAID'
		`, reqID, amountIdr, amountUsd, amountMvr)
	}

	if err := tx.Commit(ctx); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "orderNo": orderNo, "totalQuoteUsd": total})
}

func (h *AdminOpsHandler) UpdatePackageInfo(c *gin.Context) {
	pkgID := c.Param("id")
	var req struct {
		RackCode        string   `json:"rackCode"`
		LocalTrackingNo string   `json:"localTrackingNo"`
		CourierLocal    string   `json:"courierLocal"`
		Description     string   `json:"description"`
		Categories      string   `json:"categories"`
		ActualWeightKg  *float64 `json:"actualWeightKg"`
		LengthCm        *float64 `json:"lengthCm"`
		WidthCm         *float64 `json:"widthCm"`
		HeightCm        *float64 `json:"heightCm"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid payload"})
		return
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	var w, l, wd, hg float64
	if err := h.db.QueryRow(ctx, `
		SELECT actual_weight_kg::float8, length_cm::float8, width_cm::float8, height_cm::float8
		FROM packages WHERE id = $1::uuid AND deleted_at IS NULL
	`, pkgID).Scan(&w, &l, &wd, &hg); err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "package not found"})
		return
	}
	if req.ActualWeightKg != nil && *req.ActualWeightKg > 0 {
		w = *req.ActualWeightKg
	}
	if req.LengthCm != nil && *req.LengthCm >= 0 {
		l = *req.LengthCm
	}
	if req.WidthCm != nil && *req.WidthCm >= 0 {
		wd = *req.WidthCm
	}
	if req.HeightCm != nil && *req.HeightCm >= 0 {
		hg = *req.HeightCm
	}
	vol := math.Round(((l*wd*hg)/6000)*100) / 100

	var rackID *string
	if strings.TrimSpace(req.RackCode) != "" {
		var rID string
		if err := h.db.QueryRow(ctx, `SELECT id::text FROM racks WHERE code = $1`, strings.TrimSpace(req.RackCode)).Scan(&rID); err == nil {
			rackID = &rID
		}
	}

	_, err := h.db.Exec(ctx, `
		UPDATE packages
		SET rack_id = COALESCE($2::uuid, rack_id),
		    local_tracking_no = COALESCE(NULLIF($3, ''), local_tracking_no),
		    courier_local = COALESCE(NULLIF($4, ''), courier_local),
		    description = COALESCE(NULLIF($5, ''), description),
		    categories = COALESCE(NULLIF($6, ''), categories),
		    actual_weight_kg = $7,
		    length_cm = $8,
		    width_cm = $9,
		    height_cm = $10,
		    vol_weight_kg = $11
		WHERE id = $1::uuid AND deleted_at IS NULL
	`, pkgID, rackID, strings.TrimSpace(req.LocalTrackingNo), strings.TrimSpace(req.CourierLocal),
		strings.TrimSpace(req.Description), strings.TrimSpace(req.Categories), w, l, wd, hg, vol)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed updating package"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "volWeightKg": vol})
}

func (h *AdminOpsHandler) UpdateShipmentInfo(c *gin.Context) {
	shipmentID := c.Param("id")
	type pieceReq struct {
		WeightKg float64 `json:"weightKg"`
		LengthCm float64 `json:"lengthCm"`
		WidthCm  float64 `json:"widthCm"`
		HeightCm float64 `json:"heightCm"`
	}
	var req struct {
		Pieces []pieceReq `json:"pieces" binding:"required,min=1"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "pieces are required"})
		return
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	var currentStatus, paymentStatus string
	if err := h.db.QueryRow(ctx, `
		SELECT status, payment_status FROM shipments WHERE id = $1::uuid AND deleted_at IS NULL
	`, shipmentID).Scan(&currentStatus, &paymentStatus); err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "shipment not found"})
		return
	}
	if paymentStatus == "PAID" || currentStatus == "SHIPPED" || currentStatus == "DELIVERED" || currentStatus == "CANCELLED" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "shipment information cannot be updated after payment or dispatch"})
		return
	}

	totalWeight := 0.0
	for _, p := range req.Pieces {
		if p.WeightKg > 0 {
			totalWeight += p.WeightKg
		}
	}
	totalWeight = math.Round(totalWeight*100) / 100
	piecesJSON, err := json.Marshal(req.Pieces)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid pieces"})
		return
	}

	if _, err := h.db.Exec(ctx, `
		UPDATE shipments
		SET total_weight_kg = $2,
		    pieces = $3::jsonb
		WHERE id = $1::uuid AND deleted_at IS NULL
	`, shipmentID, totalWeight, string(piecesJSON)); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed updating shipment"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "totalWeightKg": totalWeight})
}

func (h *AdminOpsHandler) ToggleMissingDocs(c *gin.Context) {
	pkgID := c.Param("id")
	var req struct {
		Resolved bool   `json:"resolved"`
		Remarks  string `json:"remarks"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "resolved boolean is required"})
		return
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	if req.Resolved {
		var itemCnt int
		_ = h.db.QueryRow(ctx, `SELECT COUNT(*) FROM package_items WHERE package_id = $1::uuid`, pkgID).Scan(&itemCnt)
		if itemCnt == 0 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "Package items must be filled before resolving Missing Documents"})
			return
		}
		var userID, pkgNo string
		err := h.db.QueryRow(ctx, `
			UPDATE packages SET missing_docs_resolved = TRUE, status = 'READY_TO_SEND', invoice_verify_status = 'APPROVED' WHERE id = $1::uuid AND deleted_at IS NULL RETURNING user_id::text, package_no
		`, pkgID).Scan(&userID, &pkgNo)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "failed updating missing documents"})
			return
		}
		notifyCustomer(ctx, h.db, nil, userID, "Package Ready to Send — "+pkgNo, "Missing documents have been resolved and your package is ready to ship.", "/dashboard/warehouse")
		c.JSON(http.StatusOK, gin.H{"missingDocsResolved": true, "status": "READY_TO_SEND"})
		return
	}

	var userID, pkgNo string
	err := h.db.QueryRow(ctx, `
		UPDATE packages
		SET missing_docs_resolved = FALSE,
		    status = 'ACTION_REQUIRED',
		    missing_docs_remarks = CASE WHEN $2 <> '' THEN $2 ELSE missing_docs_remarks END
		WHERE id = $1::uuid AND deleted_at IS NULL
		RETURNING user_id::text, package_no
	`, pkgID, strings.TrimSpace(req.Remarks)).Scan(&userID, &pkgNo)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed reverting missing documents"})
		return
	}
	remarksText := strings.TrimSpace(req.Remarks)
	if remarksText == "" {
		remarksText = "Please upload the required invoice or complete item details for your package."
	}
	notifyCustomer(ctx, h.db, h.email, userID, "Action Required — "+pkgNo, remarksText, "/dashboard/warehouse")
	c.JSON(http.StatusOK, gin.H{"missingDocsResolved": false, "status": "ACTION_REQUIRED"})
}

func (h *AdminOpsHandler) RaiseShipmentInvoice(c *gin.Context) {
	shipmentID := c.Param("id")
	var req struct {
		TotalUsd        float64                `json:"totalUsd" binding:"required,gt=0"`
		PackageContents string                 `json:"packageContents"`
		ShipmentDate    string                 `json:"shipmentDate"`
		AdditionalFees  map[string]interface{} `json:"additionalFees"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid invoice payload"})
		return
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	tx, err := h.db.Begin(ctx)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}
	defer tx.Rollback(ctx)

	var userID, shipmentNo string
	if err := tx.QueryRow(ctx, `
		SELECT user_id::text, shipment_no FROM shipments WHERE id = $1::uuid AND deleted_at IS NULL FOR UPDATE
	`, shipmentID).Scan(&userID, &shipmentNo); err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "shipment not found"})
		return
	}

	idrRate, mvrRate := loadActiveCurrencyRates(ctx, h.db)
	amountIdr, amountUsd, amountMvr := lockCurrenciesFromUsdWithRates(req.TotalUsd, idrRate, mvrRate)

	var invID, invoiceNo string
	err = tx.QueryRow(ctx, `
		SELECT id::text, invoice_no FROM invoices
		WHERE reference_id = $1::uuid AND type = 'SHIPPING_FREIGHT' AND status = 'UNPAID'
		LIMIT 1
		FOR UPDATE
	`, shipmentID).Scan(&invID, &invoiceNo)
	if err == nil {
		if _, err := tx.Exec(ctx, `
			UPDATE invoices
			SET amount_idr = $2, amount_usd = $3, amount_mvr = $4,
			    additional_fees = $5, package_contents = $6, shipment_date = $7
			WHERE id = $1::uuid
		`, invID, amountIdr, amountUsd, amountMvr, req.AdditionalFees,
			strings.TrimSpace(req.PackageContents), strings.TrimSpace(req.ShipmentDate)); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "failed updating invoice"})
			return
		}
	} else {
		var invSeq int64
		_ = tx.QueryRow(ctx, `SELECT nextval('invoice_no_seq')`).Scan(&invSeq)
		invoiceNo = fmt.Sprintf("INV-%s-%03d", time.Now().UTC().Format("0601"), invSeq)
		if err := tx.QueryRow(ctx, `
			INSERT INTO invoices (invoice_no, user_id, type, reference_id, amount_idr, amount_usd, amount_mvr, additional_fees, package_contents, shipment_date, status)
			VALUES ($1, $2::uuid, 'SHIPPING_FREIGHT', $3::uuid, $4, $5, $6, $7, $8, $9, 'UNPAID')
			RETURNING id::text
		`, invoiceNo, userID, shipmentID, amountIdr, amountUsd, amountMvr, req.AdditionalFees,
			strings.TrimSpace(req.PackageContents), strings.TrimSpace(req.ShipmentDate)).Scan(&invID); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "failed raising invoice"})
			return
		}
	}

	if _, err := tx.Exec(ctx, `
		UPDATE shipments SET shipping_fee_usd = $2, status = 'PENDING_PAYMENT', payment_status = 'UNPAID' WHERE id = $1::uuid
	`, shipmentID, amountUsd); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed updating shipment"})
		return
	}
	if err := tx.Commit(ctx); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}

	notifyCustomer(ctx, h.db, h.email, userID, "Shipping Invoice Ready — "+invoiceNo, fmt.Sprintf("Freight invoice %s ($%.2f USD) for shipment %s is ready for payment.", invoiceNo, amountUsd, shipmentNo), "/dashboard/invoices")

	c.JSON(http.StatusCreated, gin.H{
		"invoiceId": invID,
		"invoiceNo": invoiceNo,
		"amountUsd": amountUsd,
		"amountIdr": amountIdr,
		"amountMvr": amountMvr,
		"status":    "UNPAID",
	})
}

func validateWebhookURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	u, err := url.Parse(trimmed)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" {
		return "", errors.New("webhook URL must be a valid https:// URL")
	}
	host := strings.ToLower(u.Hostname())
	if host == "localhost" || strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".internal") {
		return "", errors.New("webhook URL host is not allowed")
	}
	if ip := net.ParseIP(host); ip != nil {
		if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsUnspecified() {
			return "", errors.New("webhook URL private IP is not allowed")
		}
	}
	return trimmed, nil
}

func postSheetWebhook(ctx context.Context, client *http.Client, webhookURL string, payload []byte) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, webhookURL, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return fmt.Errorf("Google Sheet webhook returned %d", resp.StatusCode)
	}
	return nil
}

func (h *AdminOpsHandler) SyncShoppingToSheet(c *gin.Context) {
	srID := c.Param("id")
	actorID := c.GetString("userID")
	rawWebhook := h.getAppSetting(c.Request.Context(), "google_sheet_webhook_url", "GOOGLE_SHEET_WEBHOOK_URL")
	if rawWebhook == "" {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "GOOGLE_SHEET_WEBHOOK_URL is not configured"})
		return
	}
	webhookURL, err := validateWebhookURL(rawWebhook)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 8*time.Second)
	defer cancel()

	processedBy := "Admin Indo"
	if actorID != "" {
		_ = h.db.QueryRow(ctx, `SELECT name FROM users WHERE id = $1::uuid`, actorID).Scan(&processedBy)
	}

	var orderNo, productName, productUrl, status, customerName, suiteNo string
	var qty int
	var totalQuoteUsd float64
	var createdAt time.Time
	err = h.db.QueryRow(ctx, `
		SELECT sr.order_no, sr.product_name, sr.product_url, sr.qty, COALESCE(sr.total_quote_usd, 0), sr.status, sr.created_at,
		       u.name, u.suite_no
		FROM shopping_requests sr
		JOIN users u ON u.id = sr.user_id
		WHERE sr.id = $1::uuid
	`, srID).Scan(&orderNo, &productName, &productUrl, &qty, &totalQuoteUsd, &status, &createdAt, &customerName, &suiteNo)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "shopping request not found"})
		return
	}

	payload, _ := json.Marshal(map[string]any{
		"orderNo":       orderNo,
		"date":          createdAt.Format("2006-01-02 15:04"),
		"customerName":  customerName,
		"suiteNo":       suiteNo,
		"productName":   productName,
		"productUrl":    productUrl,
		"qty":           qty,
		"totalQuoteUsd": totalQuoteUsd,
		"status":        status,
		"processedBy":   processedBy,
	})
	client := &http.Client{Timeout: 6 * time.Second}
	if err := postSheetWebhook(ctx, client, webhookURL, payload); err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "orderNo": orderNo, "processedBy": processedBy})
}

func (h *AdminOpsHandler) SyncAllShoppingToSheet(c *gin.Context) {
	actorID := c.GetString("userID")
	rawWebhook := h.getAppSetting(c.Request.Context(), "google_sheet_webhook_url", "GOOGLE_SHEET_WEBHOOK_URL")
	if rawWebhook == "" {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "GOOGLE_SHEET_WEBHOOK_URL is not configured"})
		return
	}
	webhookURL, err := validateWebhookURL(rawWebhook)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 14*time.Second)
	defer cancel()

	processedBy := "Admin Indo"
	if actorID != "" {
		_ = h.db.QueryRow(ctx, `SELECT name FROM users WHERE id = $1::uuid`, actorID).Scan(&processedBy)
	}

	rows, err := h.db.Query(ctx, `
		SELECT sr.id::text, sr.order_no, sr.product_name, sr.product_url, sr.qty, COALESCE(sr.total_quote_usd, 0), sr.status, sr.created_at,
		       u.name, u.suite_no
		FROM shopping_requests sr
		JOIN users u ON u.id = sr.user_id
		WHERE sr.status IN ('PAID', 'PURCHASED', 'IN_WAREHOUSE', 'INVOICED')
		  AND sr.synced_to_sheet_at IS NULL
		ORDER BY sr.created_at ASC
		LIMIT 100
	`)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}

	type sheetItem struct {
		id      string
		payload []byte
	}
	var batch []sheetItem
	for rows.Next() {
		var srID, orderNo, productName, productUrl, status, customerName, suiteNo string
		var qty int
		var totalQuoteUsd float64
		var createdAt time.Time
		if rows.Scan(&srID, &orderNo, &productName, &productUrl, &qty, &totalQuoteUsd, &status, &createdAt, &customerName, &suiteNo) != nil {
			continue
		}
		payload, _ := json.Marshal(map[string]any{
			"orderNo":       orderNo,
			"date":          createdAt.Format("2006-01-02 15:04"),
			"customerName":  customerName,
			"suiteNo":       suiteNo,
			"productName":   productName,
			"productUrl":    productUrl,
			"qty":           qty,
			"totalQuoteUsd": totalQuoteUsd,
			"status":        status,
			"processedBy":   processedBy,
		})
		batch = append(batch, sheetItem{id: srID, payload: payload})
	}
	rows.Close()

	client := &http.Client{Timeout: 5 * time.Second}
	sem := make(chan struct{}, 5)
	var wg sync.WaitGroup
	var mu sync.Mutex
	var syncedIDs []string

	for _, item := range batch {
		if ctx.Err() != nil {
			break
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(it sheetItem) {
			defer wg.Done()
			defer func() { <-sem }()
			if err := postSheetWebhook(ctx, client, webhookURL, it.payload); err == nil {
				mu.Lock()
				syncedIDs = append(syncedIDs, it.id)
				mu.Unlock()
			}
		}(item)
	}
	wg.Wait()

	if len(syncedIDs) > 0 {
		_, _ = h.db.Exec(ctx, `UPDATE shopping_requests SET synced_to_sheet_at = NOW() WHERE id = ANY($1::uuid[])`, syncedIDs)
	}

	c.JSON(http.StatusOK, gin.H{"ok": true, "syncedCount": len(syncedIDs)})
}

func appendFilePartFromSource(ctx context.Context, client *http.Client, parts []map[string]any, src string) []map[string]any {
	src = strings.TrimSpace(src)
	if src == "" {
		return parts
	}
	if strings.HasPrefix(src, "data:image/") || strings.HasPrefix(src, "data:application/pdf") {
		if comma := strings.Index(src, ","); comma > 0 {
			meta := src[5:comma]
			mime := strings.Split(meta, ";")[0]
			b64 := src[comma+1:]
			parts = append(parts, map[string]any{
				"inlineData": map[string]any{
					"mimeType": mime,
					"data":     b64,
				},
			})
		}
		return parts
	}
	if strings.HasPrefix(src, "http://") || strings.HasPrefix(src, "https://") {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, src, nil)
		if err != nil {
			return parts
		}
		resp, err := client.Do(req)
		if err != nil {
			return parts
		}
		defer resp.Body.Close()
		if resp.StatusCode >= 400 {
			return parts
		}
		data, err := io.ReadAll(io.LimitReader(resp.Body, 10<<20))
		if err != nil || len(data) == 0 {
			return parts
		}
		mime := strings.Split(resp.Header.Get("Content-Type"), ";")[0]
		if mime == "" || mime == "application/octet-stream" {
			lower := strings.ToLower(src)
			switch {
			case strings.Contains(lower, ".pdf"):
				mime = "application/pdf"
			case strings.Contains(lower, ".png"):
				mime = "image/png"
			case strings.Contains(lower, ".webp"):
				mime = "image/webp"
			default:
				mime = "image/jpeg"
			}
		}
		parts = append(parts, map[string]any{
			"inlineData": map[string]any{
				"mimeType": mime,
				"data":     base64.StdEncoding.EncodeToString(data),
			},
		})
	}
	return parts
}

func (h *AdminOpsHandler) GeneratePackageItemsOCR(c *gin.Context) {
	pkgID := c.Param("id")
	apiKey := h.getAppSetting(c.Request.Context(), "gemini_api_key", "GEMINI_API_KEY")
	if apiKey == "" {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "GEMINI_API_KEY is not configured"})
		return
	}

	ocrCtx, cancel := context.WithTimeout(c.Request.Context(), 40*time.Second)
	defer cancel()

	var description, invoiceFileKey string
	var photoKeys []string
	if err := h.db.QueryRow(ocrCtx, `
		SELECT COALESCE(description, ''), COALESCE(invoice_file_key, ''), COALESCE(photo_keys, '[]'::jsonb)
		FROM packages WHERE id = $1::uuid AND deleted_at IS NULL
	`, pkgID).Scan(&description, &invoiceFileKey, &photoKeys); err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "package not found"})
		return
	}

	idrRate, _ := loadActiveCurrencyRates(ocrCtx, h.db)
	prompt := fmt.Sprintf(
		`Extract package items from this invoice/photo into a JSON array of objects with fields: name (string), qty (integer), amountUsd (number). Convert IDR prices to USD using 1 USD = %.0f IDR. Context: description="%s". Return ONLY a valid JSON array with no extra text.`,
		idrRate, description,
	)

	client := &http.Client{Timeout: 35 * time.Second}
	parts := []map[string]any{{"text": prompt}}
	parts = appendFilePartFromSource(ocrCtx, client, parts, invoiceFileKey)
	if len(parts) == 1 {
		for i, pk := range photoKeys {
			if i >= 2 {
				break
			}
			parts = appendFilePartFromSource(ocrCtx, client, parts, pk)
		}
	}

	reqBody, _ := json.Marshal(map[string]any{
		"contents": []map[string]any{
			{"parts": parts},
		},
		"generationConfig": map[string]any{
			"responseMimeType": "application/json",
			"temperature":      0.1,
		},
	})

	models := []string{"gemini-flash-lite-latest", "gemini-flash-latest"}
	var raw []byte
	var lastStatus int
	for _, model := range models {
		url := fmt.Sprintf("https://generativelanguage.googleapis.com/v1beta/models/%s:generateContent?key=%s", model, apiKey)
		httpReq, err := http.NewRequestWithContext(ocrCtx, http.MethodPost, url, bytes.NewReader(reqBody))
		if err != nil {
			lastStatus = 500
			raw = []byte(err.Error())
			continue
		}
		httpReq.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(httpReq)
		if err != nil {
			lastStatus = 504
			raw = []byte(err.Error())
			fmt.Printf("[OCR] %s error: %v\n", model, err)
			continue
		}
		raw, _ = io.ReadAll(resp.Body)
		resp.Body.Close()
		lastStatus = resp.StatusCode
		if resp.StatusCode < 400 {
			c.JSON(http.StatusOK, gin.H{"ok": true, "model": model, "raw": string(raw)})
			return
		}
		fmt.Printf("[OCR] %s returned %d: %s\n", model, resp.StatusCode, string(raw))
		if resp.StatusCode != 404 && resp.StatusCode != 429 && resp.StatusCode != 503 {
			break
		}
	}
	c.JSON(http.StatusBadGateway, gin.H{"error": fmt.Sprintf("Gemini OCR returned %d", lastStatus), "detail": string(raw)})
}

func (h *AdminOpsHandler) getAppSetting(ctx context.Context, key, envFallback string) string {
	var val string
	if err := h.db.QueryRow(ctx, `SELECT value FROM app_settings WHERE key = $1`, key).Scan(&val); err == nil {
		if trimmed := strings.TrimSpace(val); trimmed != "" {
			return trimmed
		}
	}
	return strings.TrimSpace(os.Getenv(envFallback))
}

func maskSecret(s string) string {
	if len(s) <= 8 {
		if s == "" {
			return ""
		}
		return "****"
	}
	return s[:6] + "..." + s[len(s)-4:]
}

func (h *AdminOpsHandler) GetAdminSettings(c *gin.Context) {
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	geminiKey := h.getAppSetting(ctx, "gemini_api_key", "GEMINI_API_KEY")
	sheetURL := h.getAppSetting(ctx, "google_sheet_webhook_url", "GOOGLE_SHEET_WEBHOOK_URL")

	c.JSON(http.StatusOK, gin.H{
		"geminiApiKeySet":       geminiKey != "",
		"geminiApiKeyMasked":    maskSecret(geminiKey),
		"googleSheetWebhookSet": sheetURL != "",
		"googleSheetWebhookUrl": sheetURL,
	})
}

func (h *AdminOpsHandler) UpdateAdminSettings(c *gin.Context) {
	var req struct {
		GeminiApiKey          string `json:"geminiApiKey"`
		GoogleSheetWebhookUrl string `json:"googleSheetWebhookUrl"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid settings payload"})
		return
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	if k := strings.TrimSpace(req.GeminiApiKey); k != "" {
		if _, err := h.db.Exec(ctx, `
			INSERT INTO app_settings (key, value, updated_at)
			VALUES ('gemini_api_key', $1, NOW())
			ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = NOW()
		`, k); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "failed saving geminiApiKey"})
			return
		}
	}
	if u := strings.TrimSpace(req.GoogleSheetWebhookUrl); u != "" {
		validatedURL, err := validateWebhookURL(u)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		if _, err := h.db.Exec(ctx, `
			INSERT INTO app_settings (key, value, updated_at)
			VALUES ('google_sheet_webhook_url', $1, NOW())
			ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = NOW()
		`, validatedURL); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "failed saving googleSheetWebhookUrl"})
			return
		}
	}

	c.JSON(http.StatusOK, gin.H{"ok": true})
}

func (h *AdminOpsHandler) AddPackageItem(c *gin.Context) {
	pkgID := c.Param("id")
	var req struct {
		Name      string  `json:"name" binding:"required,min=1,max=300"`
		Brand     string  `json:"brand"`
		Variation string  `json:"variation"`
		Qty       int     `json:"qty"`
		Amount    float64 `json:"amount"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "item name is required"})
		return
	}
	qty := req.Qty
	if qty < 1 {
		qty = 1
	}
	amount := req.Amount
	if amount < 0 {
		amount = 0
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	var id string
	brand := strings.TrimSpace(req.Brand)
	variation := strings.TrimSpace(req.Variation)
	if err := h.db.QueryRow(ctx, `
		INSERT INTO package_items (package_id, name, brand, variation, qty, unit_price_usd)
		VALUES ($1::uuid, $2, $3, $4, $5, $6)
		RETURNING id::text
	`, pkgID, strings.TrimSpace(req.Name), brand, variation, qty, amount).Scan(&id); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to add package item"})
		return
	}

	c.JSON(http.StatusCreated, gin.H{
		"id":        id,
		"name":      strings.TrimSpace(req.Name),
		"brand":     brand,
		"variation": variation,
		"qty":       qty,
		"amount":    amount,
	})
}

func (h *AdminOpsHandler) UpdatePackageItem(c *gin.Context) {
	pkgID := c.Param("id")
	itemID := c.Param("itemId")
	var req struct {
		Name      string  `json:"name" binding:"required,min=1,max=300"`
		Brand     string  `json:"brand"`
		Variation string  `json:"variation"`
		Qty       int     `json:"qty"`
		Amount    float64 `json:"amount"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "item name is required"})
		return
	}
	qty := req.Qty
	if qty < 1 {
		qty = 1
	}
	amount := req.Amount
	if amount < 0 {
		amount = 0
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	brand := strings.TrimSpace(req.Brand)
	variation := strings.TrimSpace(req.Variation)
	ct, err := h.db.Exec(ctx, `
		UPDATE package_items
		SET name = $3, brand = $4, variation = $5, qty = $6, unit_price_usd = $7
		WHERE id = $1::uuid AND package_id = $2::uuid
	`, itemID, pkgID, strings.TrimSpace(req.Name), brand, variation, qty, amount)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to update package item"})
		return
	}
	if ct.RowsAffected() == 0 {
		c.JSON(http.StatusNotFound, gin.H{"error": "package item not found"})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"ok":        true,
		"id":        itemID,
		"name":      strings.TrimSpace(req.Name),
		"brand":     brand,
		"variation": variation,
		"qty":       qty,
		"amount":    amount,
	})
}

func (h *AdminOpsHandler) DeletePackageItem(c *gin.Context) {
	pkgID := c.Param("id")
	itemID := c.Param("itemId")

	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	if _, err := h.db.Exec(ctx, `
		DELETE FROM package_items
		WHERE id = $1::uuid AND package_id = $2::uuid
	`, itemID, pkgID); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to delete package item"})
		return
	}

	c.JSON(http.StatusOK, gin.H{"ok": true})
}

func (h *AdminOpsHandler) CreateShipment(c *gin.Context) {
	var req struct {
		CustomerID string   `json:"customerId"`
		SuiteNo    string   `json:"suiteNo"`
		Courier    string   `json:"courier" binding:"required"`
		ToCountry  string   `json:"toCountry" binding:"required"`
		AddressID  string   `json:"addressId"`
		PackageIDs []string `json:"packageIds"`
		WeightKg   float64  `json:"weightKg"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "courier and toCountry are required"})
		return
	}

	courier := strings.ToUpper(strings.TrimSpace(req.Courier))
	toCountry := strings.TrimSpace(req.ToCountry)
	if err := validateCourierDestination(courier, toCountry); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 8*time.Second)
	defer cancel()

	var userID, custName, suiteNo string
	if strings.TrimSpace(req.CustomerID) != "" {
		err := h.db.QueryRow(ctx, `
			SELECT id::text, name, suite_no FROM users
			WHERE (id::text = $1 OR suite_no = $1) AND deleted_at IS NULL
		`, strings.TrimSpace(req.CustomerID)).Scan(&userID, &custName, &suiteNo)
		if err != nil {
			c.JSON(http.StatusNotFound, gin.H{"error": "customer not found"})
			return
		}
	} else if strings.TrimSpace(req.SuiteNo) != "" {
		err := h.db.QueryRow(ctx, `
			SELECT id::text, name, suite_no FROM users
			WHERE suite_no = $1 AND deleted_at IS NULL
		`, strings.TrimSpace(req.SuiteNo)).Scan(&userID, &custName, &suiteNo)
		if err != nil {
			c.JSON(http.StatusNotFound, gin.H{"error": "customer not found"})
			return
		}
	} else {
		c.JSON(http.StatusBadRequest, gin.H{"error": "customerId or suiteNo is required"})
		return
	}

	tx, err := h.db.Begin(ctx)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}
	defer tx.Rollback(ctx)

	addressID := strings.TrimSpace(req.AddressID)
	if addressID != "" {
		var exists bool
		if err := tx.QueryRow(ctx, `
			SELECT EXISTS(SELECT 1 FROM customer_addresses WHERE id = $1::uuid AND user_id = $2::uuid)
		`, addressID, userID).Scan(&exists); err != nil || !exists {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid addressId for customer"})
			return
		}
	} else {
		err := tx.QueryRow(ctx, `
			SELECT id::text FROM customer_addresses
			WHERE user_id = $1::uuid
			ORDER BY is_default DESC, created_at DESC
			LIMIT 1
		`, userID).Scan(&addressID)
		if err != nil {
			if err := tx.QueryRow(ctx, `
				INSERT INTO customer_addresses (user_id, label, recipient_name, country, city, address_line, is_default)
				VALUES ($1::uuid, 'Default', $2, $3, '-', 'Admin created shipment', TRUE)
				RETURNING id::text
			`, userID, custName, toCountry).Scan(&addressID); err != nil {
				c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to resolve customer address"})
				return
			}
		}
	}

	totalWeight := req.WeightKg
	packagesCount := 0
	if len(req.PackageIDs) > 0 {
		var sumW float64
		var cnt int
		if err := tx.QueryRow(ctx, `
			SELECT COALESCE(SUM(GREATEST(actual_weight_kg, vol_weight_kg)), 0)::float8, COUNT(*)::int
			FROM packages
			WHERE id = ANY($1::uuid[]) AND user_id = $2::uuid AND deleted_at IS NULL
		`, req.PackageIDs, userID).Scan(&sumW, &cnt); err != nil || cnt != len(req.PackageIDs) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "one or more packages not found for customer"})
			return
		}
		if sumW > 0 {
			totalWeight = sumW
		}
		packagesCount = cnt
	}
	if totalWeight <= 0 {
		totalWeight = 1.0
	}

	var shpSeq, invSeq int64
	_ = tx.QueryRow(ctx, `SELECT nextval('shipment_no_seq')`).Scan(&shpSeq)
	_ = tx.QueryRow(ctx, `SELECT nextval('invoice_no_seq')`).Scan(&invSeq)

	now := time.Now().UTC()
	prefix := "IDRJE"
	switch courier {
	case "REDBOX":
		prefix = "RB"
	case "EMS":
		prefix = "IDRJR"
	case "GOORITA":
		prefix = "IDRJP"
	}
	shipmentNo := fmt.Sprintf("%s-%03d-%03d", prefix, 260+(shpSeq/1000), shpSeq%1000)
	trackingCode := fmt.Sprintf("%s-%03d-%03d", prefix, (shpSeq/1000)%1000+100, shpSeq%1000)
	invoiceNo := fmt.Sprintf("INV-%s-%03d", now.Format("0601"), invSeq)

	idrRate, mvrRate := loadActiveCurrencyRates(ctx, h.db)
	verifiedFeeUsd, err := resolveServerShippingFeeUsd(ctx, tx, toCountry, courier, totalWeight, idrRate)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	amountIdr, amountUsd, amountMvr := lockCurrenciesFromUsdWithRates(verifiedFeeUsd, idrRate, mvrRate)

	var shipmentID string
	err = tx.QueryRow(ctx, `
		INSERT INTO shipments (
			shipment_no, tracking_code, user_id, address_id, courier, to_country,
			total_weight_kg, shipping_fee_usd, status, payment_status
		)
		VALUES ($1, $2, $3::uuid, $4::uuid, $5, $6, $7, $8, 'PENDING_PAYMENT', 'UNPAID')
		RETURNING id::text
	`, shipmentNo, trackingCode, userID, addressID, courier, toCountry,
		math.Round(totalWeight*100)/100, amountUsd).Scan(&shipmentID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to create shipment"})
		return
	}

	if len(req.PackageIDs) > 0 {
		if _, err := tx.Exec(ctx, `
			INSERT INTO shipment_packages (shipment_id, package_id)
			SELECT $1::uuid, UNNEST($2::uuid[])
		`, shipmentID, req.PackageIDs); err != nil {
			c.JSON(http.StatusConflict, gin.H{"error": "one or more packages already assigned to a shipment"})
			return
		}
		_, _ = tx.Exec(ctx, `
			UPDATE packages SET status = 'SHIP_REQUESTED' WHERE id = ANY($1::uuid[]) AND user_id = $2::uuid
		`, req.PackageIDs, userID)
	}

	var invID string
	if err := tx.QueryRow(ctx, `
		INSERT INTO invoices (invoice_no, user_id, type, reference_id, amount_idr, amount_usd, amount_mvr, status)
		VALUES ($1, $2::uuid, 'SHIPPING_FREIGHT', $3::uuid, $4, $5, $6, 'UNPAID')
		RETURNING id::text
	`, invoiceNo, userID, shipmentID, amountIdr, amountUsd, amountMvr).Scan(&invID); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to create shipping invoice"})
		return
	}

	if err := tx.Commit(ctx); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}

	c.JSON(http.StatusCreated, gin.H{
		"id":            shipmentID,
		"shipmentNo":    shipmentNo,
		"trackingCode":  trackingCode,
		"courier":       courier,
		"customerName":  custName,
		"suiteNo":       suiteNo,
		"toCountry":     toCountry,
		"status":        "PENDING_PAYMENT",
		"payment":       "UNPAID",
		"packagesCount": packagesCount,
		"invoiceId":     invID,
		"invoiceNo":     invoiceNo,
		"amountUsd":     amountUsd,
		"createdAt":     now,
	})
}

package handler

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	idrPerUsd = 15800.0
	mvrPerUsd = 15.42
)

type CustomerHandler struct {
	db *pgxpool.Pool
}

func NewCustomerHandler(db *pgxpool.Pool) *CustomerHandler {
	return &CustomerHandler{db: db}
}

func lockCurrenciesFromUsd(usd float64) (idr, usdRounded, mvr float64) {
	return lockCurrenciesFromUsdWithRates(usd, idrPerUsd, mvrPerUsd)
}

func lockCurrenciesFromUsdWithRates(usd, idrRate, mvrRate float64) (idr, usdRounded, mvr float64) {
	usdRounded = math.Round(usd*100) / 100
	idr = math.Round(usdRounded * idrRate)
	mvr = math.Round(usdRounded*mvrRate*100) / 100
	return idr, usdRounded, mvr
}

// ==================== ADDRESSES ====================

func (h *CustomerHandler) ListAddresses(c *gin.Context) {
	userID := c.GetString("userID")
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	rows, err := h.db.Query(ctx, `
		SELECT id::text, label, country, city, address_line, postal_code, is_default, created_at
		FROM customer_addresses
		WHERE user_id = $1
		ORDER BY is_default DESC, created_at DESC
	`, userID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}
	defer rows.Close()

	type addrDTO struct {
		ID          string    `json:"id"`
		Label       string    `json:"label"`
		Country     string    `json:"country"`
		City        string    `json:"city"`
		AddressLine string    `json:"addressLine"`
		PostalCode  string    `json:"postalCode"`
		IsDefault   bool      `json:"isDefault"`
		CreatedAt   time.Time `json:"createdAt"`
	}
	items := []addrDTO{}
	for rows.Next() {
		var a addrDTO
		if err := rows.Scan(&a.ID, &a.Label, &a.Country, &a.City, &a.AddressLine, &a.PostalCode, &a.IsDefault, &a.CreatedAt); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "scan error"})
			return
		}
		items = append(items, a)
	}

	c.JSON(http.StatusOK, gin.H{"addresses": items})
}

func (h *CustomerHandler) CreateAddress(c *gin.Context) {
	userID := c.GetString("userID")
	var req struct {
		Label       string `json:"label" binding:"required,min=2,max=60"`
		Country     string `json:"country" binding:"required,min=2,max=80"`
		City        string `json:"city" binding:"required,min=2,max=80"`
		AddressLine string `json:"addressLine" binding:"required,min=5,max=300"`
		PostalCode  string `json:"postalCode"`
		IsDefault   bool   `json:"isDefault"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid address payload"})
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

	if req.IsDefault {
		_, _ = tx.Exec(ctx, `UPDATE customer_addresses SET is_default = FALSE WHERE user_id = $1`, userID)
	}

	var id string
	err = tx.QueryRow(ctx, `
		INSERT INTO customer_addresses (user_id, label, country, city, address_line, postal_code, is_default)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		RETURNING id::text
	`, userID, strings.TrimSpace(req.Label), strings.TrimSpace(req.Country), strings.TrimSpace(req.City),
		strings.TrimSpace(req.AddressLine), strings.TrimSpace(req.PostalCode), req.IsDefault).Scan(&id)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to save address"})
		return
	}
	if err := tx.Commit(ctx); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}

	c.JSON(http.StatusCreated, gin.H{"id": id, "message": "address saved"})
}

func (h *CustomerHandler) DeleteAddress(c *gin.Context) {
	userID := c.GetString("userID")
	addrID := c.Param("id")

	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	tag, err := h.db.Exec(ctx, `DELETE FROM customer_addresses WHERE id = $1 AND user_id = $2`, addrID, userID)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "cannot delete address (may be referenced by a shipment)"})
		return
	}
	if tag.RowsAffected() == 0 {
		c.JSON(http.StatusNotFound, gin.H{"error": "address not found"})
		return
	}

	c.JSON(http.StatusOK, gin.H{"message": "address deleted"})
}

// ==================== ASSISTED SHOPPING ====================

type assistedItemDTO struct {
	ID           string  `json:"id"`
	ProductName  string  `json:"productName"`
	ProductURL   string  `json:"productUrl"`
	Qty          int     `json:"qty"`
	Notes        string  `json:"notes"`
	Brand        string  `json:"brand,omitempty"`
	Color        string  `json:"color,omitempty"`
	Size         string  `json:"size,omitempty"`
	UnitPriceUsd float64 `json:"unitPriceUsd,omitempty"`
	Available    bool    `json:"available"`
}

func (h *CustomerHandler) ListAssistedShopping(c *gin.Context) {
	userID := c.GetString("userID")
	limit, offset := parsePagination(c, 20, 100)

	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	rows, err := h.db.Query(ctx, `
		SELECT id::text, order_no, product_name, product_url, qty, notes,
		       item_price_usd, margin_usd, total_quote_usd, status, created_at
		FROM shopping_requests
		WHERE user_id = $1 AND deleted_at IS NULL
		ORDER BY created_at DESC
		LIMIT $2 OFFSET $3
	`, userID, limit, offset)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}
	defer rows.Close()

	type rowDTO struct {
		ID            string            `json:"id"`
		OrderNo       string            `json:"orderNo"`
		ProductName   string            `json:"productName"`
		ProductURL    string            `json:"productUrl"`
		Qty           int               `json:"qty"`
		Notes         string            `json:"notes"`
		ItemPriceUsd  *float64          `json:"itemPriceUsd,omitempty"`
		MarginUsd     *float64          `json:"marginUsd,omitempty"`
		TotalQuoteUsd *float64          `json:"totalQuoteUsd,omitempty"`
		Status        string            `json:"status"`
		CreatedAt     time.Time         `json:"createdAt"`
		Items         []assistedItemDTO `json:"items"`
	}
	items := []rowDTO{}
	reqIDs := []string{}
	for rows.Next() {
		var r rowDTO
		if err := rows.Scan(&r.ID, &r.OrderNo, &r.ProductName, &r.ProductURL, &r.Qty, &r.Notes,
			&r.ItemPriceUsd, &r.MarginUsd, &r.TotalQuoteUsd, &r.Status, &r.CreatedAt); err != nil {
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
				ProductURL:  items[i].ProductURL,
				Qty:         items[i].Qty,
				Notes:       items[i].Notes,
				Available:   true,
			}}
		}
	}

	c.JSON(http.StatusOK, gin.H{"requests": items})
}

func (h *CustomerHandler) CreateAssistedShopping(c *gin.Context) {
	userID := c.GetString("userID")
	type itemInput struct {
		ProductName string `json:"productName" binding:"required,min=2,max=200"`
		ProductURL  string `json:"productUrl" binding:"required,url"`
		Qty         int    `json:"qty" binding:"required,min=1,max=500"`
		Notes       string `json:"notes" binding:"max=1000"`
	}
	var req struct {
		ProductName string      `json:"productName"`
		ProductURL  string      `json:"productUrl"`
		Qty         int         `json:"qty"`
		Notes       string      `json:"notes"`
		Items       []itemInput `json:"items"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid shopping request payload"})
		return
	}

	inItems := req.Items
	if len(inItems) == 0 {
		if len(strings.TrimSpace(req.ProductName)) < 2 || strings.TrimSpace(req.ProductURL) == "" || req.Qty < 1 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid shopping request payload"})
			return
		}
		inItems = []itemInput{{
			ProductName: req.ProductName,
			ProductURL:  req.ProductURL,
			Qty:         req.Qty,
			Notes:       req.Notes,
		}}
	}

	totalQty := 0
	for _, it := range inItems {
		totalQty += it.Qty
	}
	summaryName := strings.TrimSpace(inItems[0].ProductName)
	if len(inItems) > 1 {
		summaryName = fmt.Sprintf("%s (+%d more items)", summaryName, len(inItems)-1)
	}
	firstURL := strings.TrimSpace(inItems[0].ProductURL)
	firstNotes := strings.TrimSpace(inItems[0].Notes)

	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	tx, err := h.db.Begin(ctx)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}
	defer tx.Rollback(ctx)

	var seq int64
	if err := tx.QueryRow(ctx, `SELECT nextval('shopping_no_seq')`).Scan(&seq); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to generate order number"})
		return
	}
	orderNo := fmt.Sprintf("AS-%d-%03d", time.Now().UTC().Year(), seq)

	var id string
	err = tx.QueryRow(ctx, `
		INSERT INTO shopping_requests (order_no, user_id, product_name, product_url, qty, notes, status)
		VALUES ($1, $2, $3, $4, $5, $6, 'PENDING_QUOTE')
		RETURNING id::text
	`, orderNo, userID, summaryName, firstURL, totalQty, firstNotes).Scan(&id)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to create shopping request"})
		return
	}

	createdItems := make([]assistedItemDTO, 0, len(inItems))
	for _, it := range inItems {
		var itemID string
		if err := tx.QueryRow(ctx, `
			INSERT INTO shopping_request_items (request_id, product_name, product_url, qty, notes)
			VALUES ($1::uuid, $2, $3, $4, $5)
			RETURNING id::text
		`, id, strings.TrimSpace(it.ProductName), strings.TrimSpace(it.ProductURL), it.Qty, strings.TrimSpace(it.Notes)).Scan(&itemID); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to save shopping request items"})
			return
		}
		createdItems = append(createdItems, assistedItemDTO{
			ID:          itemID,
			ProductName: strings.TrimSpace(it.ProductName),
			ProductURL:  strings.TrimSpace(it.ProductURL),
			Qty:         it.Qty,
			Notes:       strings.TrimSpace(it.Notes),
			Available:   true,
		})
	}

	if err := tx.Commit(ctx); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}

	notifyAdmins(ctx, h.db,
		"New Assisted Shopping — "+orderNo,
		fmt.Sprintf("%s (%d item(s)) awaiting quotation.", summaryName, totalQty),
		fmt.Sprintf("/admin/shopping/%s", id),
	)

	c.JSON(http.StatusCreated, gin.H{
		"id":          id,
		"orderNo":     orderNo,
		"productName": summaryName,
		"qty":         totalQty,
		"status":      "PENDING_QUOTE",
		"items":       createdItems,
	})
}

// ApproveAssistedQuote locks IDR, USD, and MVR on an ASSISTED_PURCHASE invoice.
func (h *CustomerHandler) ApproveAssistedQuote(c *gin.Context) {
	userID := c.GetString("userID")
	reqID := c.Param("id")
	idemKey := strings.TrimSpace(c.GetHeader("Idempotency-Key"))

	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	tx, err := h.db.Begin(ctx)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}
	defer tx.Rollback(ctx)

	if idemKey != "" {
		var existingInvNo string
		if err := tx.QueryRow(ctx, `SELECT invoice_no FROM invoices WHERE idempotency_key = $1`, idemKey).Scan(&existingInvNo); err == nil {
			c.JSON(http.StatusOK, gin.H{"invoiceNo": existingInvNo, "idempotent": true})
			return
		}
	}

	var status string
	var totalUsd *float64
	err = tx.QueryRow(ctx, `
		SELECT status, total_quote_usd
		FROM shopping_requests
		WHERE id = $1 AND user_id = $2 AND deleted_at IS NULL
		FOR UPDATE
	`, reqID, userID).Scan(&status, &totalUsd)
	if errors.Is(err, pgx.ErrNoRows) {
		c.JSON(http.StatusNotFound, gin.H{"error": "shopping request not found"})
		return
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}
	if status != "QUOTED" || totalUsd == nil || *totalUsd <= 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "request is not in QUOTED state"})
		return
	}

	var invSeq int64
	if err := tx.QueryRow(ctx, `SELECT nextval('invoice_no_seq')`).Scan(&invSeq); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to generate invoice number"})
		return
	}
	invoiceNo := fmt.Sprintf("INV-%s-%03d", time.Now().UTC().Format("0601"), invSeq)
	idrRate, mvrRate := loadActiveCurrencyRates(ctx, h.db)
	amountIdr, amountUsd, amountMvr := lockCurrenciesFromUsdWithRates(*totalUsd, idrRate, mvrRate)

	var idemPtr *string
	if idemKey != "" {
		idemPtr = &idemKey
	}

	var invID string
	err = tx.QueryRow(ctx, `
		INSERT INTO invoices (invoice_no, user_id, type, reference_id, amount_idr, amount_usd, amount_mvr, status, idempotency_key)
		VALUES ($1, $2, 'ASSISTED_PURCHASE', $3, $4, $5, $6, 'UNPAID', $7)
		RETURNING id::text
	`, invoiceNo, userID, reqID, amountIdr, amountUsd, amountMvr, idemPtr).Scan(&invID)
	if err != nil {
		var pgErr *pgconn.PgError
		if idemKey != "" && errors.As(err, &pgErr) && pgErr.Code == "23505" {
			_ = tx.Rollback(ctx)
			var existingInvNo string
			if qErr := h.db.QueryRow(ctx, `SELECT invoice_no FROM invoices WHERE idempotency_key = $1`, idemKey).Scan(&existingInvNo); qErr == nil {
				c.JSON(http.StatusOK, gin.H{"invoiceNo": existingInvNo, "idempotent": true})
				return
			}
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to create invoice"})
		return
	}

	_, _ = tx.Exec(ctx, `UPDATE shopping_requests SET status = 'APPROVED', item_status = 'APPROVED' WHERE id = $1 AND user_id = $2`, reqID, userID)

	if err := tx.Commit(ctx); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}

	notifyAdmins(ctx, h.db,
		"Quotation Approved — "+invoiceNo,
		fmt.Sprintf("Customer approved quotation ($%.2f USD). Awaiting payment.", amountUsd),
		fmt.Sprintf("/admin/shopping/%s", reqID),
	)

	c.JSON(http.StatusCreated, gin.H{
		"invoiceId": invID,
		"invoiceNo": invoiceNo,
		"amountIdr": amountIdr,
		"amountUsd": amountUsd,
		"amountMvr": amountMvr,
		"status":    "UNPAID",
	})
}

func (h *CustomerHandler) RejectAssistedQuote(c *gin.Context) {
	userID := c.GetString("userID")
	reqID := c.Param("id")

	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	ct, err := h.db.Exec(ctx, `
		UPDATE shopping_requests
		SET status = 'REJECTED', item_status = 'REJECTED'
		WHERE id = $1::uuid AND user_id = $2::uuid AND status IN ('PENDING_QUOTE', 'QUOTED') AND deleted_at IS NULL
	`, reqID, userID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to reject quotation"})
		return
	}
	if ct.RowsAffected() == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "shopping request not found or cannot be rejected after approval/payment"})
		return
	}
	notifyAdmins(ctx, h.db,
		"Quotation Rejected by Customer",
		"A customer rejected an assisted shopping quotation.",
		fmt.Sprintf("/admin/shopping/%s", reqID),
	)
	c.JSON(http.StatusOK, gin.H{"ok": true, "status": "REJECTED"})
}

func (h *CustomerHandler) DeleteAssistedShopping(c *gin.Context) {
	userID := c.GetString("userID")
	reqID := c.Param("id")

	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	ct, err := h.db.Exec(ctx, `
		UPDATE shopping_requests
		SET deleted_at = NOW()
		WHERE id = $1::uuid
		  AND user_id = $2::uuid
		  AND status IN ('PENDING_QUOTE', 'QUOTED', 'REJECTED')
		  AND deleted_at IS NULL
	`, reqID, userID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to delete shopping request"})
		return
	}
	if ct.RowsAffected() == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "shopping request not found or cannot be deleted after approval/payment"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

// ==================== SELF SHOPPING & PACKAGES ====================

func (h *CustomerHandler) ListSelfShopping(c *gin.Context) {
	userID := c.GetString("userID")
	limit, offset := parsePagination(c, 20, 100)

	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	rows, err := h.db.Query(ctx, `
		SELECT id::text, package_no, local_tracking_no, vendor_name, description,
		       declared_value_usd, invoice_file_key, invoice_verify_status, reject_reason, received_at
		FROM packages
		WHERE user_id = $1 AND source = 'SELF' AND deleted_at IS NULL
		ORDER BY received_at DESC
		LIMIT $2 OFFSET $3
	`, userID, limit, offset)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}
	defer rows.Close()

	type selfDTO struct {
		ID                  string    `json:"id"`
		PackageNo           string    `json:"packageNo"`
		LocalTrackingNo     string    `json:"localTrackingNo"`
		VendorName          string    `json:"vendorName"`
		Description         string    `json:"description"`
		DeclaredValueUsd    float64   `json:"declaredValueUsd"`
		InvoiceFileKey      string    `json:"invoiceFileKey"`
		InvoiceVerifyStatus string    `json:"invoiceVerifyStatus"`
		RejectReason        string    `json:"rejectReason,omitempty"`
		CreatedAt           time.Time `json:"createdAt"`
	}
	items := []selfDTO{}
	for rows.Next() {
		var s selfDTO
		if err := rows.Scan(&s.ID, &s.PackageNo, &s.LocalTrackingNo, &s.VendorName, &s.Description,
			&s.DeclaredValueUsd, &s.InvoiceFileKey, &s.InvoiceVerifyStatus, &s.RejectReason, &s.CreatedAt); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "scan error"})
			return
		}
		items = append(items, s)
	}

	c.JSON(http.StatusOK, gin.H{"alerts": items})
}

func (h *CustomerHandler) CreateSelfShopping(c *gin.Context) {
	userID := c.GetString("userID")
	var req struct {
		LocalTrackingNo  string  `json:"localTrackingNo" binding:"required,min=3,max=100"`
		CourierLocal     string  `json:"courierLocal"`
		VendorName       string  `json:"vendorName" binding:"required,min=2,max=120"`
		Description      string  `json:"description" binding:"required,min=2,max=300"`
		DeclaredValueUsd float64 `json:"declaredValueUsd" binding:"required,gt=0"`
		InvoiceFileKey   string  `json:"invoiceFileKey" binding:"required,min=3,max=300"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid self-shopping pre-alert (invoice PDF is required)"})
		return
	}

	// Client rule: invoice upload must be PDF only
	lowerKey := strings.ToLower(req.InvoiceFileKey)
	if !strings.HasSuffix(lowerKey, ".pdf") {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invoice file must be PDF (.pdf) only"})
		return
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	var seq int64
	if err := h.db.QueryRow(ctx, `SELECT nextval('package_no_seq')`).Scan(&seq); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to generate package number"})
		return
	}
	pkgNo := fmt.Sprintf("PKG-%s-%03d", time.Now().UTC().Format("0601"), seq)

	var id string
	err := h.db.QueryRow(ctx, `
		INSERT INTO packages (
			package_no, user_id, source, local_tracking_no, courier_local, vendor_name,
			description, declared_value_usd, invoice_file_key, invoice_verify_status, status
		)
		VALUES ($1, $2, 'SELF', $3, $4, $5, $6, $7, $8, 'PENDING_REVIEW', 'DRAFT')
		RETURNING id::text
	`, pkgNo, userID, strings.TrimSpace(req.LocalTrackingNo), strings.TrimSpace(req.CourierLocal),
		strings.TrimSpace(req.VendorName), strings.TrimSpace(req.Description), req.DeclaredValueUsd, strings.TrimSpace(req.InvoiceFileKey)).Scan(&id)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to register pre-alert"})
		return
	}

	c.JSON(http.StatusCreated, gin.H{"id": id, "packageNo": pkgNo, "status": "DRAFT"})
}

func (h *CustomerHandler) ListPackages(c *gin.Context) {
	userID := c.GetString("userID")
	limit, offset := parsePagination(c, 20, 100)

	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	rows, err := h.db.Query(ctx, `
		SELECT id::text, package_no, source, description, actual_weight_kg, length_cm, width_cm, height_cm,
		       vol_weight_kg, received_at, (invoice_verify_status = 'APPROVED') AS invoice_verified, status,
		       COALESCE(photo_keys, '[]'::jsonb), COALESCE(invoice_file_key, ''), COALESCE(missing_docs_remarks, '')
		FROM packages
		WHERE user_id = $1 AND deleted_at IS NULL
		ORDER BY received_at DESC
		LIMIT $2 OFFSET $3
	`, userID, limit, offset)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}
	defer rows.Close()

	type pkgItemDTO struct {
		ID     string  `json:"id"`
		Name   string  `json:"name"`
		Qty    int     `json:"qty"`
		Amount float64 `json:"amount"`
	}
	type pkgDTO struct {
		ID                 string       `json:"id"`
		PackageNo          string       `json:"packageNo"`
		Source             string       `json:"source"`
		Description        string       `json:"description"`
		ActualWeightKg     float64      `json:"actualWeightKg"`
		LengthCm           float64      `json:"lengthCm"`
		WidthCm            float64      `json:"widthCm"`
		HeightCm           float64      `json:"heightCm"`
		VolumetricWeightKg float64      `json:"volumetricWeightKg"`
		ReceivedAt         time.Time    `json:"receivedAt"`
		InvoiceVerified    bool         `json:"invoiceVerified"`
		Status             string       `json:"status"`
		PhotoKeys          []string     `json:"photoKeys"`
		InvoiceFileKey     string       `json:"invoiceFileKey"`
		MissingDocsRemarks string       `json:"missingDocsRemarks"`
		Items              []pkgItemDTO `json:"items"`
	}
	items := []pkgDTO{}
	pkgIDs := []string{}
	for rows.Next() {
		var p pkgDTO
		if err := rows.Scan(&p.ID, &p.PackageNo, &p.Source, &p.Description, &p.ActualWeightKg, &p.LengthCm,
			&p.WidthCm, &p.HeightCm, &p.VolumetricWeightKg, &p.ReceivedAt, &p.InvoiceVerified, &p.Status, &p.PhotoKeys, &p.InvoiceFileKey, &p.MissingDocsRemarks); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "scan error"})
			return
		}
		p.Items = []pkgItemDTO{}
		items = append(items, p)
		pkgIDs = append(pkgIDs, p.ID)
	}
	if len(pkgIDs) > 0 {
		itemRows, err := h.db.Query(ctx, `
			SELECT id::text, package_id::text, name, qty, unit_price_usd
			FROM package_items
			WHERE package_id = ANY($1::uuid[])
			ORDER BY created_at ASC
		`, pkgIDs)
		if err == nil {
			defer itemRows.Close()
			byPkg := map[string][]pkgItemDTO{}
			for itemRows.Next() {
				var it pkgItemDTO
				var pid string
				if err := itemRows.Scan(&it.ID, &pid, &it.Name, &it.Qty, &it.Amount); err == nil {
					byPkg[pid] = append(byPkg[pid], it)
				}
			}
			for i := range items {
				if list, ok := byPkg[items[i].ID]; ok {
					items[i].Items = list
				}
			}
		}
	}

	c.JSON(http.StatusOK, gin.H{"packages": items})
}

func validateUploadedFileKey(raw string) (string, error) {
	key := strings.TrimSpace(raw)
	if key == "" {
		return "", errors.New("fileKey is required")
	}
	lower := strings.ToLower(key)
	if strings.HasPrefix(lower, "data:") {
		if len(key) > 2_800_000 {
			return "", errors.New("inline file exceeds 2MB limit; please upload via storage presigned URL")
		}
		if !strings.HasPrefix(lower, "data:image/jpeg;base64,") &&
			!strings.HasPrefix(lower, "data:image/png;base64,") &&
			!strings.HasPrefix(lower, "data:application/pdf;base64,") {
			return "", errors.New("file must be JPG, PNG, or PDF")
		}
		return key, nil
	}
	if strings.HasSuffix(lower, ".svg") || strings.HasSuffix(lower, ".html") || strings.HasSuffix(lower, ".htm") || strings.HasSuffix(lower, ".js") {
		return "", errors.New("unsupported or unsafe file type")
	}
	if !strings.HasSuffix(lower, ".pdf") &&
		!strings.HasSuffix(lower, ".jpg") &&
		!strings.HasSuffix(lower, ".jpeg") &&
		!strings.HasSuffix(lower, ".png") {
		return "", errors.New("file must be JPG, PNG, or PDF")
	}
	return key, nil
}

func (h *CustomerHandler) UploadPackageInvoice(c *gin.Context) {
	userID := c.GetString("userID")
	pkgID := c.Param("id")
	var req struct {
		FileKey string `json:"fileKey" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "fileKey is required"})
		return
	}
	key, err := validateUploadedFileKey(req.FileKey)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	tag, err := h.db.Exec(ctx, `
		UPDATE packages
		SET invoice_file_key = $3,
		    invoice_verify_status = 'PENDING_REVIEW',
		    status = 'IN_REVIEW'
		WHERE id = $1::uuid AND user_id = $2::uuid AND status IN ('DRAFT', 'ACTION_REQUIRED', 'IN_REVIEW') AND deleted_at IS NULL
	`, pkgID, userID, key)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to save invoice"})
		return
	}
	if tag.RowsAffected() == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "package not found or invoice upload is not allowed in current status"})
		return
	}
	notifyAdmins(ctx, h.db,
		"Invoice PDF Uploaded",
		"Customer uploaded an invoice document for warehouse review.",
		fmt.Sprintf("/admin/packages/%s", pkgID),
	)
	c.JSON(http.StatusOK, gin.H{"ok": true, "status": "IN_REVIEW", "fileKey": key})
}

// ==================== SHIPMENTS CHECKOUT & INVOICES ====================

func (h *CustomerHandler) CheckoutShipment(c *gin.Context) {
	userID := c.GetString("userID")
	idemKey := strings.TrimSpace(c.GetHeader("Idempotency-Key"))
	var req struct {
		AddressID      string   `json:"addressId" binding:"required"`
		Courier        string   `json:"courier" binding:"required,oneof=DHL EMS GOORITA REDBOX INDORAAJJE_EXPRESS INDORAAJJE_REGULAR INDORAAJJE_PRIORITY"`
		PackageIDs     []string `json:"packageIds" binding:"required,min=1,max=50"`
		ShippingFeeUsd float64  `json:"shippingFeeUsd" binding:"required,gt=0"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid checkout payload"})
		return
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 8*time.Second)
	defer cancel()

	tx, err := h.db.Begin(ctx)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}
	defer tx.Rollback(ctx)

	if idemKey != "" {
		var existingNo string
		if err := tx.QueryRow(ctx, `SELECT shipment_no FROM shipments WHERE idempotency_key = $1`, idemKey).Scan(&existingNo); err == nil {
			c.JSON(http.StatusOK, gin.H{"shipmentNo": existingNo, "idempotent": true})
			return
		}
	}

	var toCountry string
	if err := tx.QueryRow(ctx, `SELECT country FROM customer_addresses WHERE id = $1 AND user_id = $2`, req.AddressID, userID).Scan(&toCountry); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "address not found"})
		return
	}

	// Lock selected packages to prevent double-checkout race conditions
	rows, err := tx.Query(ctx, `
		SELECT id::text, actual_weight_kg, vol_weight_kg, status, invoice_verify_status
		FROM packages
		WHERE id = ANY($1::uuid[]) AND user_id = $2 AND deleted_at IS NULL
		FOR UPDATE
	`, req.PackageIDs, userID)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid packageIds"})
		return
	}

	var totalWeight float64
	foundCount := 0
	for rows.Next() {
		var id, pStatus, invStatus string
		var actW, volW float64
		if err := rows.Scan(&id, &actW, &volW, &pStatus, &invStatus); err != nil {
			rows.Close()
			c.JSON(http.StatusInternalServerError, gin.H{"error": "scan error"})
			return
		}
		if pStatus != "READY_TO_SEND" || invStatus != "APPROVED" {
			rows.Close()
			c.JSON(http.StatusBadRequest, gin.H{"error": "all packages must be READY_TO_SEND with APPROVED invoice"})
			return
		}
		totalWeight += math.Max(actW, volW)
		foundCount++
	}
	rows.Close()

	if foundCount != len(req.PackageIDs) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "some packages were not found or do not belong to your suite"})
		return
	}

	var shpSeq, invSeq int64
	if err := tx.QueryRow(ctx, `SELECT nextval('shipment_no_seq')`).Scan(&shpSeq); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "sequence error"})
		return
	}
	if err := tx.QueryRow(ctx, `SELECT nextval('invoice_no_seq')`).Scan(&invSeq); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "sequence error"})
		return
	}

	now := time.Now().UTC()
	prefix := "IDRJE"
	switch strings.ToUpper(strings.TrimSpace(req.Courier)) {
	case "REDBOX":
		prefix = "RB"
	case "EMS", "REGULAR", "INDORAAJJE_REGULAR":
		prefix = "IDRJR"
	case "GOORITA", "PRIORITY", "INDORAAJJE_PRIORITY":
		prefix = "IDRJP"
	case "DHL", "EXPRESS", "INDORAAJJE_EXPRESS":
		prefix = "IDRJE"
	}
	shipmentNo := fmt.Sprintf("%s-%03d-%03d", prefix, 260+(shpSeq/1000), shpSeq%1000)
	courierPrefix := "RB"
	switch req.Courier {
	case "DHL":
		courierPrefix = "IDRJE"
	case "EMS":
		courierPrefix = "IDRJR"
	case "GOORITA":
		courierPrefix = "IDRJP"
	}
	trackingCode := fmt.Sprintf("%s-%03d-%03d", courierPrefix, (shpSeq/1000)%1000+100, shpSeq%1000)
	invoiceNo := fmt.Sprintf("INV-%s-%03d", now.Format("0601"), invSeq)
	if err := validateCourierDestination(req.Courier, toCountry); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	idrRate, mvrRate := loadActiveCurrencyRates(ctx, h.db)
	verifiedFeeUsd, err := resolveServerShippingFeeUsd(ctx, tx, toCountry, req.Courier, totalWeight, idrRate)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	amountIdr, amountUsd, amountMvr := lockCurrenciesFromUsdWithRates(verifiedFeeUsd, idrRate, mvrRate)

	var idemPtr *string
	if idemKey != "" {
		idemPtr = &idemKey
	}

	var shipmentID string
	err = tx.QueryRow(ctx, `
		INSERT INTO shipments (
			shipment_no, tracking_code, user_id, address_id, courier, to_country,
			total_weight_kg, shipping_fee_usd, status, payment_status, idempotency_key
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, 'PENDING_PAYMENT', 'UNPAID', $9)
		RETURNING id::text
	`, shipmentNo, trackingCode, userID, req.AddressID, req.Courier, toCountry,
		math.Round(totalWeight*100)/100, amountUsd, idemPtr).Scan(&shipmentID)
	if err != nil {
		var pgErr *pgconn.PgError
		if idemKey != "" && errors.As(err, &pgErr) && pgErr.Code == "23505" {
			_ = tx.Rollback(ctx)
			var existingNo string
			if qErr := h.db.QueryRow(ctx, `SELECT shipment_no FROM shipments WHERE idempotency_key = $1`, idemKey).Scan(&existingNo); qErr == nil {
				c.JSON(http.StatusOK, gin.H{"shipmentNo": existingNo, "idempotent": true})
				return
			}
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to create shipment"})
		return
	}

	// Bulk insert shipment_packages + update packages status (no N+1)
	if _, err := tx.Exec(ctx, `
		INSERT INTO shipment_packages (shipment_id, package_id)
		SELECT $1::uuid, UNNEST($2::uuid[])
	`, shipmentID, req.PackageIDs); err != nil {
		c.JSON(http.StatusConflict, gin.H{"error": "one or more packages already assigned to a shipment"})
		return
	}

	if _, err := tx.Exec(ctx, `
		UPDATE packages SET status = 'SHIP_REQUESTED' WHERE id = ANY($1::uuid[]) AND user_id = $2
	`, req.PackageIDs, userID); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to update package status"})
		return
	}

	var invID string
	err = tx.QueryRow(ctx, `
		INSERT INTO invoices (invoice_no, user_id, type, reference_id, amount_idr, amount_usd, amount_mvr, status, idempotency_key)
		VALUES ($1, $2, 'SHIPPING_FREIGHT', $3, $4, $5, $6, 'UNPAID', $7)
		RETURNING id::text
	`, invoiceNo, userID, shipmentID, amountIdr, amountUsd, amountMvr, idemPtr).Scan(&invID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to create shipping invoice"})
		return
	}

	if err := tx.Commit(ctx); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}

	notifyAdmins(ctx, h.db,
		"New Shipment Request — "+shipmentNo,
		fmt.Sprintf("Customer requested shipment (%s, invoice %s).", shipmentNo, invoiceNo),
		fmt.Sprintf("/admin/shipments/%s", shipmentID),
	)

	c.JSON(http.StatusCreated, gin.H{
		"shipmentId":   shipmentID,
		"shipmentNo":   shipmentNo,
		"trackingCode": trackingCode,
		"invoiceId":    invID,
		"invoiceNo":    invoiceNo,
		"amountIdr":    amountIdr,
		"amountUsd":    amountUsd,
		"amountMvr":    amountMvr,
	})
}

func validateCourierDestination(courier, toCountry string) error {
	c := strings.ToUpper(strings.TrimSpace(courier))
	dest := strings.ToUpper(strings.TrimSpace(toCountry))
	switch c {
	case "REDBOX":
		if dest != "MV" && dest != "MALDIVES" {
			return fmt.Errorf("REDBOX courier is only available for Maldives (MV)")
		}
	case "GOORITA", "INDORAAJJE_PRIORITY":
		if dest != "AU" && dest != "AUSTRALIA" {
			return fmt.Errorf("%s courier is only available for Australia (AU)", c)
		}
	}
	return nil
}

func resolveServerShippingFeeUsd(
	ctx context.Context,
	tx pgx.Tx,
	toCountry string,
	courier string,
	totalWeight float64,
	idrRate float64,
) (float64, error) {
	if idrRate <= 0 {
		idrRate = 15800
	}
	w := math.Max(totalWeight, 0.5)

	rows, err := tx.Query(ctx, `
		SELECT weight_kg::float8, band_start_kg::float8, band_end_kg::float8,
		       price_idr::float8, is_flat, COALESCE(addon_half_kg_idr::float8, 0)
		FROM tariffs
		WHERE active = TRUE
		  AND UPPER(courier) = UPPER($1)
		  AND (LOWER(country_name) = LOWER($2) OR LOWER(country_code) = LOWER($2))
		ORDER BY CASE WHEN package_type = 'PACKAGE' THEN 0 ELSE 1 END,
		         COALESCE(band_start_kg, weight_kg) ASC,
		         weight_kg ASC
	`, courier, strings.TrimSpace(toCountry))
	if err != nil {
		return 0, fmt.Errorf("failed loading shipping tariff")
	}
	defer rows.Close()

	type tRow struct {
		weightKg   float64
		startKg    *float64
		endKg      *float64
		priceIdr   float64
		isFlat     bool
		addonHalf  float64
	}
	var list []tRow
	for rows.Next() {
		var r tRow
		if rows.Scan(&r.weightKg, &r.startKg, &r.endKg, &r.priceIdr, &r.isFlat, &r.addonHalf) == nil {
			list = append(list, r)
		}
	}
	if len(list) == 0 {
		return 0, fmt.Errorf("shipping tariff is not available for %s via %s", strings.TrimSpace(toCountry), strings.ToUpper(strings.TrimSpace(courier)))
	}

	// 1. Prefer explicit band_start_kg / band_end_kg range match
	for _, r := range list {
		if r.startKg != nil && w >= *r.startKg && (r.endKg == nil || w <= *r.endKg) {
			usd := r.priceIdr / idrRate
			if r.isFlat {
				return math.Round(usd*100) / 100, nil
			}
			return math.Round((usd*math.Max(w, 1))*100) / 100, nil
		}
	}

	// 2. Fallback to bracket weight_kg match (smallest weight_kg >= totalWeight)
	for _, r := range list {
		if r.weightKg >= w {
			usd := r.priceIdr / idrRate
			return math.Round(usd*100) / 100, nil
		}
	}

	// 3. Weight exceeds highest bracket: use highest bracket + addon per 0.5kg if configured
	last := list[len(list)-1]
	baseIdr := last.priceIdr
	if !last.isFlat && w > last.weightKg {
		if last.addonHalf > 0 {
			extraSteps := math.Ceil((w - last.weightKg) / 0.5)
			baseIdr += extraSteps * last.addonHalf
		} else if last.weightKg > 0 {
			baseIdr = (last.priceIdr / last.weightKg) * w
		}
	}
	usd := math.Round((baseIdr/idrRate)*100) / 100
	if usd <= 0 {
		return 0, fmt.Errorf("invalid shipping tariff")
	}
	return usd, nil
}

func (h *CustomerHandler) ListShipments(c *gin.Context) {
	userID := c.GetString("userID")
	limit, offset := parsePagination(c, 20, 100)

	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	// Single JOIN + GROUP BY query (N+1 safe)
	rows, err := h.db.Query(ctx, `
		SELECT s.id::text, s.shipment_no, s.tracking_code, s.courier, s.courier_awb,
		       s.to_country, COUNT(sp.package_id)::int AS package_count, s.total_weight_kg,
		       s.shipping_fee_usd, s.status, s.payment_status, s.created_at
		FROM shipments s
		LEFT JOIN shipment_packages sp ON sp.shipment_id = s.id
		WHERE s.user_id = $1 AND s.deleted_at IS NULL
		GROUP BY s.id
		ORDER BY s.created_at DESC
		LIMIT $2 OFFSET $3
	`, userID, limit, offset)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}
	defer rows.Close()

	type shpDTO struct {
		ID             string    `json:"id"`
		ShipmentNo     string    `json:"shipmentNo"`
		TrackingCode   string    `json:"trackingCode"`
		Courier        string    `json:"courier"`
		CourierAwb     string    `json:"courierAwb"`
		Destination    string    `json:"destination"`
		PackageCount   int       `json:"packageCount"`
		TotalWeightKg  float64   `json:"totalWeightKg"`
		ShippingFeeUsd float64   `json:"shippingFeeUsd"`
		Status         string    `json:"status"`
		PaymentStatus  string    `json:"paymentStatus"`
		CreatedAt      time.Time `json:"createdAt"`
	}
	items := []shpDTO{}
	for rows.Next() {
		var s shpDTO
		if err := rows.Scan(&s.ID, &s.ShipmentNo, &s.TrackingCode, &s.Courier, &s.CourierAwb,
			&s.Destination, &s.PackageCount, &s.TotalWeightKg, &s.ShippingFeeUsd, &s.Status, &s.PaymentStatus, &s.CreatedAt); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "scan error"})
			return
		}
		items = append(items, s)
	}

	c.JSON(http.StatusOK, gin.H{"shipments": items})
}

func (h *CustomerHandler) ListInvoices(c *gin.Context) {
	userID := c.GetString("userID")
	limit, offset := parsePagination(c, 20, 100)

	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	rows, err := h.db.Query(ctx, `
		SELECT id::text, invoice_no, type, reference_id::text, amount_idr, amount_usd, amount_mvr,
		       proof_file_key, status, created_at
		FROM invoices
		WHERE user_id = $1
		ORDER BY created_at DESC
		LIMIT $2 OFFSET $3
	`, userID, limit, offset)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}
	defer rows.Close()

	type invDTO struct {
		ID           string    `json:"id"`
		InvoiceNo    string    `json:"invoiceNo"`
		Type         string    `json:"type"`
		ReferenceID  string    `json:"referenceId"`
		AmountIdr    float64   `json:"amountIdr"`
		AmountUsd    float64   `json:"amountUsd"`
		AmountMvr    float64   `json:"amountMvr"`
		ProofFileKey string    `json:"proofFileKey,omitempty"`
		Status       string    `json:"status"`
		CreatedAt    time.Time `json:"createdAt"`
	}
	items := []invDTO{}
	for rows.Next() {
		var i invDTO
		if err := rows.Scan(&i.ID, &i.InvoiceNo, &i.Type, &i.ReferenceID, &i.AmountIdr, &i.AmountUsd,
			&i.AmountMvr, &i.ProofFileKey, &i.Status, &i.CreatedAt); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "scan error"})
			return
		}
		items = append(items, i)
	}

	c.JSON(http.StatusOK, gin.H{"invoices": items})
}

func (h *CustomerHandler) SubmitPaymentProof(c *gin.Context) {
	userID := c.GetString("userID")
	invID := c.Param("id")
	var req struct {
		ProofFileKey string `json:"proofFileKey" binding:"required,min=3"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "proofFileKey is required"})
		return
	}

	cleanKey, err := validateUploadedFileKey(req.ProofFileKey)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	tag, err := h.db.Exec(ctx, `
		UPDATE invoices
		SET proof_file_key = $1, status = 'PENDING_APPROVAL'
		WHERE id = $2 AND user_id = $3 AND status IN ('UNPAID', 'REJECTED')
	`, cleanKey, invID, userID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}
	if tag.RowsAffected() == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invoice not found or already paid/pending"})
		return
	}

	var invNo, invType, refID string
	if h.db.QueryRow(ctx, `SELECT invoice_no, type, reference_id::text FROM invoices WHERE id = $1`, invID).Scan(&invNo, &invType, &refID) == nil {
		href := "/admin/shipments/" + refID
		if invType == "ASSISTED_PURCHASE" || invType == "ASSISTED_SHOPPING" {
			href = "/admin/shopping/" + refID
		}
		notifyAdmins(ctx, h.db,
			"Payment Proof Uploaded — "+invNo,
			"Customer submitted payment proof for admin verification.",
			href,
		)
	}

	c.JSON(http.StatusOK, gin.H{"status": "PENDING_APPROVAL", "message": "payment proof submitted for admin approval"})
}

func (h *CustomerHandler) UpdateProfile(c *gin.Context) {
	userID := c.GetString("userID")
	var req struct {
		Name  string `json:"name" binding:"required,min=2,max=120"`
		Phone string `json:"phone" binding:"max=40"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "name must be 2-120 characters"})
		return
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	name := strings.TrimSpace(req.Name)
	phone := strings.TrimSpace(req.Phone)

	var out struct {
		ID       string `json:"id"`
		SuiteNo  string `json:"suiteNo"`
		Name     string `json:"name"`
		Email    string `json:"email"`
		Phone    string `json:"phone"`
		Role     string `json:"role"`
		Verified bool   `json:"verified"`
	}
	err := h.db.QueryRow(ctx, `
		UPDATE users
		SET name = $2, phone = $3
		WHERE id = $1::uuid AND deleted_at IS NULL
		RETURNING id::text, suite_no, name, email, phone, role, verified
	`, userID, name, phone).Scan(
		&out.ID, &out.SuiteNo, &out.Name, &out.Email, &out.Phone, &out.Role, &out.Verified,
	)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to update profile"})
		return
	}

	c.JSON(http.StatusOK, gin.H{"user": out})
}

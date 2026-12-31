package handler

import (
	"context"
	"fmt"
	"html"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"indoraajje-api/internal/service"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"
)

type NotificationHandler struct {
	db *pgxpool.Pool
}

func NewNotificationHandler(db *pgxpool.Pool) *NotificationHandler {
	return &NotificationHandler{db: db}
}

func (h *NotificationHandler) List(c *gin.Context) {
	userID := c.GetString("userID")
	limit, offset := parsePagination(c, 20, 100)

	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	var unreadCount int
	if err := h.db.QueryRow(ctx, `
		SELECT COUNT(*) FROM notifications WHERE user_id = $1 AND is_read = FALSE
	`, userID).Scan(&unreadCount); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}

	rows, err := h.db.Query(ctx, `
		SELECT id::text, title, body, href, is_read, created_at
		FROM notifications
		WHERE user_id = $1
		ORDER BY created_at DESC
		LIMIT $2 OFFSET $3
	`, userID, limit, offset)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}
	defer rows.Close()

	type itemDTO struct {
		ID        string    `json:"id"`
		Title     string    `json:"title"`
		Body      string    `json:"body"`
		Href      string    `json:"href"`
		IsRead    bool      `json:"isRead"`
		CreatedAt time.Time `json:"createdAt"`
	}
	items := []itemDTO{}
	for rows.Next() {
		var it itemDTO
		if err := rows.Scan(&it.ID, &it.Title, &it.Body, &it.Href, &it.IsRead, &it.CreatedAt); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "scan error"})
			return
		}
		items = append(items, it)
	}

	c.JSON(http.StatusOK, gin.H{
		"notifications": items,
		"unreadCount":   unreadCount,
	})
}

func (h *NotificationHandler) MarkRead(c *gin.Context) {
	userID := c.GetString("userID")
	notifID := c.Param("id")

	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	tag, err := h.db.Exec(ctx, `
		UPDATE notifications SET is_read = TRUE WHERE id = $1 AND user_id = $2
	`, notifID, userID)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid notification id"})
		return
	}
	if tag.RowsAffected() == 0 {
		c.JSON(http.StatusNotFound, gin.H{"error": "notification not found"})
		return
	}

	c.JSON(http.StatusOK, gin.H{"message": "marked as read"})
}

func (h *NotificationHandler) MarkAllRead(c *gin.Context) {
	userID := c.GetString("userID")

	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	if _, err := h.db.Exec(ctx, `
		UPDATE notifications SET is_read = TRUE WHERE user_id = $1 AND is_read = FALSE
	`, userID); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}

	c.JSON(http.StatusOK, gin.H{"message": "all notifications marked as read"})
}

func parsePagination(c *gin.Context, defaultLimit, maxLimit int) (int, int) {
	limit := defaultLimit
	if raw := c.Query("limit"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			limit = min(n, maxLimit)
		}
	}
	page := 1
	if raw := c.Query("page"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			page = n
		}
	}
	return limit, (page - 1) * limit
}

// notifyAdmins creates an in-app notification for all active ADMIN and SUPER_ADMIN users.
func notifyAdmins(ctx context.Context, db *pgxpool.Pool, title, body, href string) {
	if db == nil {
		return
	}
	_, _ = db.Exec(ctx, `
		INSERT INTO notifications (user_id, title, body, href)
		SELECT id, $1, $2, $3
		FROM users
		WHERE role IN ('ADMIN', 'SUPER_ADMIN') AND active = TRUE AND deleted_at IS NULL
	`, title, body, href)
}

// notifyCustomer creates an in-app notification and sends a transactional email to the customer.
func notifyCustomer(ctx context.Context, db *pgxpool.Pool, emailSvc *service.EmailService, userID, title, body, href string) {
	if db == nil || strings.TrimSpace(userID) == "" {
		return
	}
	_, _ = db.Exec(ctx, `
		INSERT INTO notifications (user_id, title, body, href)
		VALUES ($1::uuid, $2, $3, $4)
	`, userID, title, body, href)

	if emailSvc == nil {
		return
	}
	var email, name string
	if err := db.QueryRow(ctx, `
		SELECT email, name FROM users WHERE id = $1::uuid AND deleted_at IS NULL
	`, userID).Scan(&email, &name); err != nil || strings.TrimSpace(email) == "" {
		return
	}
	baseURL := strings.TrimRight(os.Getenv("APP_BASE_URL"), "/")
	if baseURL == "" {
		baseURL = "http://localhost:3000"
	}
	targetURL := baseURL + href
	htmlBody := fmt.Sprintf(
		"<p>Hi %s,</p><p><strong>%s</strong></p><p>%s</p><p><a href=\"%s\" style=\"display:inline-block;padding:10px 18px;background:#0068A8;color:#ffffff;text-decoration:none;border-radius:999px;font-weight:600;\">Open Customer Portal</a></p>",
		html.EscapeString(name),
		html.EscapeString(title),
		html.EscapeString(body),
		html.EscapeString(targetURL),
	)
	_ = emailSvc.SendTransactional(ctx, email, name, title, htmlBody)
}

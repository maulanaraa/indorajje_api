package handler

import (
	"context"
	"errors"
	"fmt"
	"html"
	"net/http"
	"strings"
	"time"

	"indoraajje-api/internal/service"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/crypto/bcrypt"
)

type AdminUserHandler struct {
	db    *pgxpool.Pool
	email *service.EmailService
}

func NewAdminUserHandler(db *pgxpool.Pool, email *service.EmailService) *AdminUserHandler {
	return &AdminUserHandler{db: db, email: email}
}

type createStaffReq struct {
	Name     string `json:"name" binding:"required,min=2,max=100"`
	Email    string `json:"email" binding:"required,email"`
	Phone    string `json:"phone"`
	Password string `json:"password" binding:"required,min=8,max=72"`
	Role     string `json:"role" binding:"required,oneof=ADMIN SUPER_ADMIN"`
}

func (h *AdminUserHandler) ListStaff(c *gin.Context) {
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	rows, err := h.db.Query(ctx, `
		SELECT id::text, suite_no, name, email, phone, role, active, created_at
		FROM users
		WHERE role IN ('ADMIN', 'SUPER_ADMIN') AND deleted_at IS NULL
		ORDER BY created_at DESC
	`)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}
	defer rows.Close()

	type staffRow struct {
		ID        string    `json:"id"`
		SuiteNo   string    `json:"suiteNo"`
		Name      string    `json:"name"`
		Email     string    `json:"email"`
		Phone     string    `json:"phone"`
		Role      string    `json:"role"`
		Active    bool      `json:"active"`
		CreatedAt time.Time `json:"createdAt"`
	}
	var items []staffRow
	for rows.Next() {
		var s staffRow
		if err := rows.Scan(&s.ID, &s.SuiteNo, &s.Name, &s.Email, &s.Phone, &s.Role, &s.Active, &s.CreatedAt); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "scan error"})
			return
		}
		items = append(items, s)
	}
	if items == nil {
		items = []staffRow{}
	}

	c.JSON(http.StatusOK, gin.H{"users": items})
}

// CreateStaff is restricted strictly to SUPER_ADMIN.
func (h *AdminUserHandler) CreateStaff(c *gin.Context) {
	var req createStaffReq
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid staff payload (role must be ADMIN or SUPER_ADMIN)"})
		return
	}

	email := strings.ToLower(strings.TrimSpace(req.Email))
	hash, err := bcrypt.GenerateFromPassword([]byte(req.Password), bcrypt.DefaultCost)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to hash password"})
		return
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 8*time.Second)
	defer cancel()

	var seqVal int64
	if err := h.db.QueryRow(ctx, `SELECT nextval('suite_no_seq')`).Scan(&seqVal); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to generate staff code"})
		return
	}
	staffCode := fmt.Sprintf("STAFF-%d", seqVal)

	var id, role string
	err = h.db.QueryRow(ctx, `
		INSERT INTO users (suite_no, name, email, phone, password_hash, auth_provider, role, verified, active)
		VALUES ($1, $2, $3, $4, $5, 'LOCAL', $6, TRUE, TRUE)
		RETURNING id::text, role
	`, staffCode, strings.TrimSpace(req.Name), email, strings.TrimSpace(req.Phone), string(hash), req.Role).Scan(&id, &role)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			c.JSON(http.StatusConflict, gin.H{"error": "email already exists"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to create staff user"})
		return
	}

	_ = h.email.SendTransactional(
		ctx,
		email,
		req.Name,
		"IndoRaajje Staff Account Created",
		fmt.Sprintf("<p>Hi %s,</p><p>Your IndoRaajje staff account (<strong>%s</strong>) has been created. Please sign in at <code>/admin/login</code> and change your password.</p>", html.EscapeString(req.Name), role),
	)

	c.JSON(http.StatusCreated, gin.H{
		"id":      id,
		"staffNo": staffCode,
		"email":   email,
		"role":    role,
	})
}

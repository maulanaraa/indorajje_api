package handler

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"time"

	"indoraajje-api/internal/config"
	"indoraajje-api/internal/middleware"
	"indoraajje-api/internal/service"

	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/crypto/bcrypt"
)

type AuthHandler struct {
	db    *pgxpool.Pool
	cfg   config.Config
	email *service.EmailService
}

func NewAuthHandler(db *pgxpool.Pool, cfg config.Config, email *service.EmailService) *AuthHandler {
	return &AuthHandler{db: db, cfg: cfg, email: email}
}

type registerReq struct {
	Name     string `json:"name" binding:"required,min=2,max=100"`
	Email    string `json:"email" binding:"required,email"`
	Phone    string `json:"phone"`
	Password string `json:"password" binding:"required,min=8,max=72"`
}

type loginReq struct {
	Email    string `json:"email" binding:"required,email"`
	Password string `json:"password" binding:"required"`
}

type refreshReq struct {
	RefreshToken string `json:"refreshToken" binding:"required"`
}

type forgotReq struct {
	Email string `json:"email" binding:"required,email"`
}

type resetReq struct {
	Token       string `json:"token" binding:"required"`
	NewPassword string `json:"newPassword" binding:"required,min=8,max=72"`
}

type changePwReq struct {
	CurrentPassword string `json:"currentPassword" binding:"required"`
	NewPassword     string `json:"newPassword" binding:"required,min=8,max=72"`
}

type authUserDTO struct {
	ID       string `json:"id"`
	SuiteNo  string `json:"suiteNo"`
	Name     string `json:"name"`
	Email    string `json:"email"`
	Phone    string `json:"phone"`
	Role     string `json:"role"`
	Verified bool   `json:"verified"`
}

// generateSuiteCode produces a 6-character alphanumeric mix formatted as XXX-XXX (e.g. A1B-2C3).
func generateSuiteCode() string {
	const charset = "ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	buf := make([]byte, 6)
	for i := range buf {
		n, err := rand.Int(rand.Reader, big.NewInt(int64(len(charset))))
		if err != nil {
			buf[i] = charset[i%len(charset)]
			continue
		}
		buf[i] = charset[n.Int64()]
	}
	return fmt.Sprintf("%s-%s", string(buf[:3]), string(buf[3:]))
}

func (h *AuthHandler) Register(c *gin.Context) {
	var req registerReq
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid registration payload"})
		return
	}

	email := strings.ToLower(strings.TrimSpace(req.Email))
	hash, err := bcrypt.GenerateFromPassword([]byte(req.Password), bcrypt.DefaultCost)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to hash password"})
		return
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	var tx pgx.Tx
	var user authUserDTO
	for attempt := 0; attempt < 5; attempt++ {
		tx, err = h.db.Begin(ctx)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
			return
		}
		suiteNo := generateSuiteCode()
		err = tx.QueryRow(ctx, `
			INSERT INTO users (suite_no, name, email, phone, password_hash, role)
			VALUES ($1, $2, $3, $4, $5, 'CUSTOMER')
			RETURNING id::text, suite_no, name, email, phone, role, verified
		`, suiteNo, strings.TrimSpace(req.Name), email, strings.TrimSpace(req.Phone), string(hash)).Scan(
			&user.ID, &user.SuiteNo, &user.Name, &user.Email, &user.Phone, &user.Role, &user.Verified,
		)
		if err == nil {
			break
		}
		_ = tx.Rollback(ctx)
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			if strings.Contains(strings.ToLower(pgErr.ConstraintName), "suite") {
				continue
			}
			c.JSON(http.StatusConflict, gin.H{"error": "email already registered"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to create account"})
		return
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to allocate unique suite code"})
		return
	}
	defer tx.Rollback(ctx)

	_, _ = tx.Exec(ctx, `
		INSERT INTO notifications (user_id, title, body, href)
		VALUES ($1, $2, $3, '/dashboard/warehouse')
	`, user.ID, "Welcome to IndoRaajje", fmt.Sprintf("Your personal Indonesia warehouse Suite ID is %s.", user.SuiteNo))

	verifyToken, err := randomHex(24)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to create verification token"})
		return
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO email_verifications (user_id, token_hash, expires_at)
		VALUES ($1, $2, NOW() + INTERVAL '24 hours')
	`, user.ID, hashToken(verifyToken)); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to store verification token"})
		return
	}

	if err := tx.Commit(ctx); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to commit registration"})
		return
	}

	verifyLink := fmt.Sprintf("%s/verify-email?token=%s", h.cfg.AppBaseURL, verifyToken)
	_ = h.email.SendTransactional(
		ctx,
		user.Email,
		user.Name,
		"Verify your IndoRaajje account — Suite ID "+user.SuiteNo,
		fmt.Sprintf(
			"<p>Hi %s,</p><p>Your IndoRaajje Suite ID is <strong>%s</strong>.</p><p>Please verify your email to activate login: <a href=\"%s\">Verify Email</a> (token: <code>%s</code>)</p>",
			html.EscapeString(user.Name), html.EscapeString(user.SuiteNo), verifyLink, verifyToken,
		),
	)

	c.JSON(http.StatusCreated, gin.H{
		"user":                 user,
		"requiresVerification": true,
		"message":              "Account created. Please verify your email before logging in.",
	})
}

func (h *AuthHandler) Login(c *gin.Context) {
	var req loginReq
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "email and password are required"})
		return
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	var user authUserDTO
	var pwHash string
	var authProvider string
	var active bool
	err := h.db.QueryRow(ctx, `
		SELECT id::text, suite_no, name, email, phone, role, verified, password_hash, auth_provider, active
		FROM users
		WHERE email = $1 AND deleted_at IS NULL
	`, strings.ToLower(strings.TrimSpace(req.Email))).Scan(
		&user.ID, &user.SuiteNo, &user.Name, &user.Email, &user.Phone, &user.Role, &user.Verified, &pwHash, &authProvider, &active,
	)
	if errors.Is(err, pgx.ErrNoRows) || pwHash == "" || bcrypt.CompareHashAndPassword([]byte(pwHash), []byte(req.Password)) != nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "invalid email or password"})
		return
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}
	if !active {
		c.JSON(http.StatusForbidden, gin.H{"error": "account is disabled"})
		return
	}
	if authProvider == "LOCAL" && !user.Verified {
		c.JSON(http.StatusForbidden, gin.H{
			"error":                "email not verified",
			"requiresVerification": true,
		})
		return
	}

	tx, err := h.db.Begin(ctx)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}
	defer tx.Rollback(ctx)

	accessToken, refreshToken, err := h.issueTokens(ctx, tx, user)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to issue tokens"})
		return
	}
	if err := tx.Commit(ctx); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"user":         user,
		"accessToken":  accessToken,
		"refreshToken": refreshToken,
	})
}

func (h *AuthHandler) Refresh(c *gin.Context) {
	var req refreshReq
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "refreshToken is required"})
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

	tokenHash := hashToken(req.RefreshToken)
	var user authUserDTO
	var active bool
	err = tx.QueryRow(ctx, `
		WITH revoked_tok AS (
			UPDATE refresh_tokens
			SET revoked = TRUE
			WHERE token_hash = $1 AND revoked = FALSE AND expires_at > NOW()
			RETURNING user_id
		)
		SELECT u.id::text, u.suite_no, u.name, u.email, u.phone, u.role, u.verified, u.active
		FROM revoked_tok rt
		JOIN users u ON u.id = rt.user_id
		WHERE u.deleted_at IS NULL
	`, tokenHash).Scan(
		&user.ID, &user.SuiteNo, &user.Name, &user.Email, &user.Phone, &user.Role, &user.Verified, &active,
	)
	if errors.Is(err, pgx.ErrNoRows) || !active {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "invalid or expired refresh token"})
		return
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}

	accessToken, refreshToken, err := h.issueTokens(ctx, tx, user)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to issue tokens"})
		return
	}
	if err := tx.Commit(ctx); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"accessToken":  accessToken,
		"refreshToken": refreshToken,
		"user":         user,
	})
}

func (h *AuthHandler) Logout(c *gin.Context) {
	var req refreshReq
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "refreshToken is required"})
		return
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	_, _ = h.db.Exec(ctx, `UPDATE refresh_tokens SET revoked = TRUE WHERE token_hash = $1`, hashToken(req.RefreshToken))
	c.JSON(http.StatusOK, gin.H{"message": "logged out"})
}

func (h *AuthHandler) ForgotPassword(c *gin.Context) {
	var req forgotReq
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "valid email is required"})
		return
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 8*time.Second)
	defer cancel()

	var userID, userName, userEmail string
	err := h.db.QueryRow(ctx, `
		SELECT id::text, name, email FROM users WHERE email = $1 AND deleted_at IS NULL AND active = TRUE
	`, strings.ToLower(strings.TrimSpace(req.Email))).Scan(&userID, &userName, &userEmail)
	if err == nil {
		rawToken, tokErr := randomHex(24)
		if tokErr == nil {
			_, insErr := h.db.Exec(ctx, `
				INSERT INTO password_resets (user_id, token_hash, expires_at)
				VALUES ($1, $2, NOW() + INTERVAL '30 minutes')
			`, userID, hashToken(rawToken))
			if insErr == nil {
				_ = h.email.SendTransactional(
					ctx,
					userEmail,
					userName,
					"IndoRaajje Password Reset",
					fmt.Sprintf("<p>Hi %s,</p><p>Use this reset token (valid 30 minutes): <strong>%s</strong></p>", html.EscapeString(userName), rawToken),
				)
			}
		}
	}

	// Always return 200 to prevent email enumeration
	c.JSON(http.StatusOK, gin.H{"message": "If the email exists, a reset instruction has been sent."})
}

func (h *AuthHandler) ResetPassword(c *gin.Context) {
	var req resetReq
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "token and newPassword (min 8 chars) are required"})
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

	var resetID, userID string
	err = tx.QueryRow(ctx, `
		SELECT id::text, user_id::text
		FROM password_resets
		WHERE token_hash = $1 AND used_at IS NULL AND expires_at > NOW()
		FOR UPDATE
	`, hashToken(req.Token)).Scan(&resetID, &userID)
	if errors.Is(err, pgx.ErrNoRows) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid or expired reset token"})
		return
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}

	newHash, err := bcrypt.GenerateFromPassword([]byte(req.NewPassword), bcrypt.DefaultCost)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to hash password"})
		return
	}

	_, _ = tx.Exec(ctx, `UPDATE users SET password_hash = $1 WHERE id = $2`, string(newHash), userID)
	_, _ = tx.Exec(ctx, `UPDATE password_resets SET used_at = NOW() WHERE id = $1`, resetID)
	_, _ = tx.Exec(ctx, `UPDATE refresh_tokens SET revoked = TRUE WHERE user_id = $1`, userID)

	if err := tx.Commit(ctx); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}

	c.JSON(http.StatusOK, gin.H{"message": "password reset successfully"})
}

func (h *AuthHandler) ChangePassword(c *gin.Context) {
	var req changePwReq
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "currentPassword and newPassword (min 8 chars) are required"})
		return
	}

	userID := c.GetString("userID")
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	var pwHash string
	if err := h.db.QueryRow(ctx, `SELECT password_hash FROM users WHERE id = $1`, userID).Scan(&pwHash); err != nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "user not found"})
		return
	}
	if bcrypt.CompareHashAndPassword([]byte(pwHash), []byte(req.CurrentPassword)) != nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "current password is incorrect"})
		return
	}

	newHash, err := bcrypt.GenerateFromPassword([]byte(req.NewPassword), bcrypt.DefaultCost)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to hash password"})
		return
	}

	tx, err := h.db.Begin(ctx)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}
	defer tx.Rollback(ctx)

	_, _ = tx.Exec(ctx, `UPDATE users SET password_hash = $1 WHERE id = $2`, string(newHash), userID)
	_, _ = tx.Exec(ctx, `UPDATE refresh_tokens SET revoked = TRUE WHERE user_id = $1`, userID)
	if err := tx.Commit(ctx); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}

	c.JSON(http.StatusOK, gin.H{"message": "password updated"})
}

func (h *AuthHandler) Me(c *gin.Context) {
	userID := c.GetString("userID")
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	var user authUserDTO
	err := h.db.QueryRow(ctx, `
		SELECT id::text, suite_no, name, email, phone, role, verified
		FROM users WHERE id = $1 AND deleted_at IS NULL
	`, userID).Scan(&user.ID, &user.SuiteNo, &user.Name, &user.Email, &user.Phone, &user.Role, &user.Verified)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "user not found"})
		return
	}

	c.JSON(http.StatusOK, gin.H{"user": user})
}

func (h *AuthHandler) VerifyEmail(c *gin.Context) {
	var body struct {
		Token string `json:"token" binding:"required"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "token is required"})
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

	var evID, userID string
	err = tx.QueryRow(ctx, `
		SELECT id::text, user_id::text
		FROM email_verifications
		WHERE token_hash = $1 AND verified_at IS NULL AND expires_at > NOW()
		FOR UPDATE
	`, hashToken(body.Token)).Scan(&evID, &userID)
	if errors.Is(err, pgx.ErrNoRows) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid or expired verification token"})
		return
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}

	_, _ = tx.Exec(ctx, `UPDATE users SET verified = TRUE WHERE id = $1`, userID)
	_, _ = tx.Exec(ctx, `UPDATE email_verifications SET verified_at = NOW() WHERE id = $1`, evID)

	var user authUserDTO
	err = tx.QueryRow(ctx, `
		SELECT id::text, suite_no, name, email, phone, role, verified
		FROM users WHERE id = $1
	`, userID).Scan(&user.ID, &user.SuiteNo, &user.Name, &user.Email, &user.Phone, &user.Role, &user.Verified)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}

	accessToken, refreshToken, err := h.issueTokens(ctx, tx, user)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to issue tokens"})
		return
	}
	if err := tx.Commit(ctx); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"message":      "email verified",
		"user":         user,
		"accessToken":  accessToken,
		"refreshToken": refreshToken,
	})
}

func (h *AuthHandler) ResendVerification(c *gin.Context) {
	var body forgotReq
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "valid email is required"})
		return
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 8*time.Second)
	defer cancel()

	var userID, name, email, suiteNo string
	var verified bool
	err := h.db.QueryRow(ctx, `
		SELECT id::text, name, email, suite_no, verified
		FROM users
		WHERE email = $1 AND deleted_at IS NULL AND active = TRUE
	`, strings.ToLower(strings.TrimSpace(body.Email))).Scan(&userID, &name, &email, &suiteNo, &verified)
	if err == nil && !verified {
		if tok, tErr := randomHex(24); tErr == nil {
			_, insErr := h.db.Exec(ctx, `
				INSERT INTO email_verifications (user_id, token_hash, expires_at)
				VALUES ($1, $2, NOW() + INTERVAL '24 hours')
			`, userID, hashToken(tok))
			if insErr == nil {
				link := fmt.Sprintf("%s/verify-email?token=%s", h.cfg.AppBaseURL, tok)
				_ = h.email.SendTransactional(
					ctx,
					email,
					name,
					"Verify your IndoRaajje account — Suite ID "+suiteNo,
					fmt.Sprintf("<p>Hi %s,</p><p>Verify your email: <a href=\"%s\">Verify Email</a> (token: <code>%s</code>)</p>", html.EscapeString(name), link, tok),
				)
			}
		}
	}

	c.JSON(http.StatusOK, gin.H{"message": "If the account is unverified, a verification email has been sent."})
}

func (h *AuthHandler) GoogleAuth(c *gin.Context) {
	var body struct {
		IDToken string `json:"idToken" binding:"required"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "idToken is required"})
		return
	}
	if h.cfg.GoogleClientID == "" {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "Google OAuth is not configured on server"})
		return
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 8*time.Second)
	defer cancel()

	// Verify Google ID Token via Google's official tokeninfo endpoint
	tokenInfoURL := "https://oauth2.googleapis.com/tokeninfo?id_token=" + url.QueryEscape(body.IDToken)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, tokenInfoURL, nil)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid token request"})
		return
	}
	resp, err := (&http.Client{Timeout: 6 * time.Second}).Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "invalid Google ID token"})
		return
	}
	defer resp.Body.Close()

	var gInfo struct {
		Sub           string `json:"sub"`
		Email         string `json:"email"`
		EmailVerified string `json:"email_verified"`
		Name          string `json:"name"`
		Aud           string `json:"aud"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&gInfo); err != nil || gInfo.Aud != h.cfg.GoogleClientID || gInfo.EmailVerified != "true" || gInfo.Email == "" {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Google token verification failed"})
		return
	}

	email := strings.ToLower(strings.TrimSpace(gInfo.Email))
	tx, err := h.db.Begin(ctx)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}
	defer tx.Rollback(ctx)

	var user authUserDTO
	var active bool
	err = tx.QueryRow(ctx, `
		SELECT id::text, suite_no, name, email, phone, role, verified, active
		FROM users
		WHERE (google_sub = $1 OR email = $2) AND deleted_at IS NULL
		LIMIT 1
	`, gInfo.Sub, email).Scan(&user.ID, &user.SuiteNo, &user.Name, &user.Email, &user.Phone, &user.Role, &user.Verified, &active)

	if errors.Is(err, pgx.ErrNoRows) {
		suiteNo := generateSuiteCode()
		displayName := strings.TrimSpace(gInfo.Name)
		if displayName == "" {
			displayName = strings.Split(email, "@")[0]
		}
		err = tx.QueryRow(ctx, `
			INSERT INTO users (suite_no, name, email, password_hash, auth_provider, google_sub, role, verified, active)
			VALUES ($1, $2, $3, '', 'GOOGLE', $4, 'CUSTOMER', TRUE, TRUE)
			RETURNING id::text, suite_no, name, email, phone, role, verified
		`, suiteNo, displayName, email, gInfo.Sub).Scan(
			&user.ID, &user.SuiteNo, &user.Name, &user.Email, &user.Phone, &user.Role, &user.Verified,
		)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to create Google user"})
			return
		}
		active = true
		_, _ = tx.Exec(ctx, `
			INSERT INTO notifications (user_id, title, body, href)
			VALUES ($1, $2, $3, '/dashboard/warehouse')
		`, user.ID, "Welcome to IndoRaajje", fmt.Sprintf("Your personal Indonesia warehouse Suite ID is %s.", user.SuiteNo))
	} else if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	} else {
		_, _ = tx.Exec(ctx, `
			UPDATE users SET google_sub = COALESCE(google_sub, $1), verified = TRUE WHERE id = $2
		`, gInfo.Sub, user.ID)
		user.Verified = true
	}

	if !active {
		c.JSON(http.StatusForbidden, gin.H{"error": "account is disabled"})
		return
	}

	accessToken, refreshToken, err := h.issueTokens(ctx, tx, user)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to issue tokens"})
		return
	}
	if err := tx.Commit(ctx); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"user":         user,
		"accessToken":  accessToken,
		"refreshToken": refreshToken,
	})
}

func (h *AuthHandler) issueTokens(ctx context.Context, tx pgx.Tx, user authUserDTO) (string, string, error) {
	access, err := h.signAccessToken(user)
	if err != nil {
		return "", "", err
	}

	rawRefresh, err := randomHex(32)
	if err != nil {
		return "", "", err
	}

	_, err = tx.Exec(ctx, `
		INSERT INTO refresh_tokens (user_id, token_hash, expires_at)
		VALUES ($1, $2, NOW() + INTERVAL '7 days')
	`, user.ID, hashToken(rawRefresh))
	if err != nil {
		return "", "", err
	}

	return access, rawRefresh, nil
}

func (h *AuthHandler) signAccessToken(user authUserDTO) (string, error) {
	now := time.Now().UTC()
	claims := middleware.AuthClaims{
		UserID:  user.ID,
		SuiteNo: user.SuiteNo,
		Role:    user.Role,
		RegisteredClaims: jwt.RegisteredClaims{
			ExpiresAt: jwt.NewNumericDate(now.Add(15 * time.Minute)),
			IssuedAt:  jwt.NewNumericDate(now),
		},
	}
	return jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(h.cfg.JWTAccessSecret))
}

func randomHex(nBytes int) (string, error) {
	b := make([]byte, nBytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func hashToken(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

func (h *AuthHandler) SendEmailVerificationCode(c *gin.Context) {
	userID := c.GetString("userID")
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	var email, name string
	var verified bool
	if err := h.db.QueryRow(ctx, `
		SELECT email, name, verified FROM users WHERE id = $1::uuid AND deleted_at IS NULL
	`, userID).Scan(&email, &name, &verified); err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "user not found"})
		return
	}
	if verified {
		c.JSON(http.StatusOK, gin.H{"verified": true, "message": "email already verified"})
		return
	}

	n, err := rand.Int(rand.Reader, big.NewInt(1000000))
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to generate code"})
		return
	}
	code := fmt.Sprintf("%06d", n.Int64())

	if _, err := h.db.Exec(ctx, `
		INSERT INTO email_verifications (user_id, token_hash, expires_at)
		VALUES ($1::uuid, $2, NOW() + INTERVAL '15 minutes')
	`, userID, hashToken(code)); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}

	body := fmt.Sprintf(
		"<p>Hi %s,</p><p>Your IndoRaajje email verification code is:</p><h2 style=\"letter-spacing:4px\">%s</h2><p>This code expires in 15 minutes.</p>",
		html.EscapeString(name), code,
	)
	_ = h.email.SendTransactional(ctx, email, name, "IndoRaajje Email Verification Code", body)

	c.JSON(http.StatusOK, gin.H{"sent": true, "message": "verification code sent to " + email})
}

func (h *AuthHandler) ConfirmEmailVerificationCode(c *gin.Context) {
	userID := c.GetString("userID")
	var req struct {
		Code string `json:"code" binding:"required,len=6"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "6-digit verification code is required"})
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

	var evID string
	err = tx.QueryRow(ctx, `
		SELECT id::text FROM email_verifications
		WHERE user_id = $1::uuid AND token_hash = $2 AND verified_at IS NULL AND expires_at > NOW()
		ORDER BY created_at DESC
		LIMIT 1
	`, userID, hashToken(strings.TrimSpace(req.Code))).Scan(&evID)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid or expired verification code"})
		return
	}

	if _, err := tx.Exec(ctx, `UPDATE email_verifications SET verified_at = NOW() WHERE id = $1::uuid`, evID); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}
	if _, err := tx.Exec(ctx, `UPDATE users SET verified = TRUE WHERE id = $1::uuid`, userID); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}
	if err := tx.Commit(ctx); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}

	c.JSON(http.StatusOK, gin.H{"verified": true})
}

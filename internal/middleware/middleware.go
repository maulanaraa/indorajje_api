package middleware

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"
)

type AuthClaims struct {
	UserID  string `json:"uid"`
	SuiteNo string `json:"suiteNo"`
	Role    string `json:"role"`
	jwt.RegisteredClaims
}

func StrictCORS(allowedOrigins []string) gin.HandlerFunc {
	return func(c *gin.Context) {
		origin := c.GetHeader("Origin")
		if origin != "" && slices.Contains(allowedOrigins, origin) {
			c.Header("Access-Control-Allow-Origin", origin)
			c.Header("Vary", "Origin")
			c.Header("Access-Control-Allow-Credentials", "true")
			c.Header("Access-Control-Allow-Headers", "Authorization, Content-Type, Idempotency-Key")
			c.Header("Access-Control-Allow-Methods", "GET, POST, PATCH, PUT, DELETE, OPTIONS")
		}

		if c.Request.Method == http.MethodOptions {
			c.AbortWithStatus(http.StatusNoContent)
			return
		}
		c.Next()
	}
}

func RequestTimeout(d time.Duration) gin.HandlerFunc {
	return func(c *gin.Context) {
		timeout := d
		if strings.HasSuffix(c.Request.URL.Path, "/ocr-items") && timeout < 45*time.Second {
			timeout = 45 * time.Second
		}
		ctx, cancel := context.WithTimeout(c.Request.Context(), timeout)
		defer cancel()
		c.Request = c.Request.WithContext(ctx)
		c.Next()
	}
}

func RequireAuth(accessSecret string, allowedRoles ...string) gin.HandlerFunc {
	return func(c *gin.Context) {
		authHeader := c.GetHeader("Authorization")
		if !strings.HasPrefix(authHeader, "Bearer ") {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "missing bearer token"})
			return
		}

		tokenStr := strings.TrimPrefix(authHeader, "Bearer ")
		claims := &AuthClaims{}
		token, err := jwt.ParseWithClaims(tokenStr, claims, func(t *jwt.Token) (any, error) {
			if _, ok := t.Method.(*jwt.SigningMethodHMAC); !ok {
				return nil, jwt.ErrSignatureInvalid
			}
			return []byte(accessSecret), nil
		})
		if err != nil || !token.Valid {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "invalid or expired token"})
			return
		}

		if len(allowedRoles) > 0 && !slices.Contains(allowedRoles, claims.Role) {
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "insufficient permissions"})
			return
		}

		c.Set("userID", claims.UserID)
		c.Set("suiteNo", claims.SuiteNo)
		c.Set("userRole", claims.Role)
		c.Next()
	}
}

// EnforceAdminWriteRules blocks ADMIN from editing (PUT/PATCH) or deleting (DELETE).
// Only SUPER_ADMIN is allowed to perform edit and delete operations.
func EnforceAdminWriteRules() gin.HandlerFunc {
	return func(c *gin.Context) {
		role := c.GetString("userRole")
		method := c.Request.Method
		if role == "ADMIN" && (method == http.MethodPut || method == http.MethodPatch || method == http.MethodDelete) {
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{
				"error": "ADMIN role is not permitted to edit or delete records",
			})
			return
		}
		c.Next()
	}
}

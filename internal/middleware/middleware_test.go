package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"
)

func signTestToken(t *testing.T, secret, uid, suiteNo, role string, exp time.Time) string {
	t.Helper()
	claims := AuthClaims{
		UserID:  uid,
		SuiteNo: suiteNo,
		Role:    role,
		RegisteredClaims: jwt.RegisteredClaims{
			ExpiresAt: jwt.NewNumericDate(exp),
		},
	}
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	signed, err := token.SignedString([]byte(secret))
	if err != nil {
		t.Fatalf("failed signing token: %v", err)
	}
	return signed
}

func TestRequireAuth_RBACAndClaims(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const secret = "test-access-secret-32-chars-minimum"

	validCustomer := signTestToken(t, secret, "u-1", "RB-1001", "CUSTOMER", time.Now().Add(time.Hour))
	validAdmin := signTestToken(t, secret, "u-2", "ADMIN-1", "ADMIN", time.Now().Add(time.Hour))
	expiredToken := signTestToken(t, secret, "u-3", "RB-1003", "CUSTOMER", time.Now().Add(-time.Minute))
	wrongSecret := signTestToken(t, "other-secret", "u-4", "RB-1004", "CUSTOMER", time.Now().Add(time.Hour))

	tests := []struct {
		name         string
		authHeader   string
		allowedRoles []string
		wantCode     int
		wantUID      string
		wantSuite    string
		wantRole     string
	}{
		{
			name:         "missing bearer header returns 401",
			authHeader:   "",
			allowedRoles: []string{"CUSTOMER"},
			wantCode:     http.StatusUnauthorized,
		},
		{
			name:         "expired token returns 401",
			authHeader:   "Bearer " + expiredToken,
			allowedRoles: []string{"CUSTOMER"},
			wantCode:     http.StatusUnauthorized,
		},
		{
			name:         "wrong signature returns 401",
			authHeader:   "Bearer " + wrongSecret,
			allowedRoles: []string{"CUSTOMER"},
			wantCode:     http.StatusUnauthorized,
		},
		{
			name:         "customer accessing admin route returns 403",
			authHeader:   "Bearer " + validCustomer,
			allowedRoles: []string{"ADMIN", "SUPER_ADMIN"},
			wantCode:     http.StatusForbidden,
		},
		{
			name:         "admin accessing admin route succeeds and sets context",
			authHeader:   "Bearer " + validAdmin,
			allowedRoles: []string{"ADMIN", "SUPER_ADMIN"},
			wantCode:     http.StatusOK,
			wantUID:      "u-2",
			wantSuite:    "ADMIN-1",
			wantRole:     "ADMIN",
		},
		{
			name:         "customer accessing customer route succeeds and sets context",
			authHeader:   "Bearer " + validCustomer,
			allowedRoles: []string{"CUSTOMER"},
			wantCode:     http.StatusOK,
			wantUID:      "u-1",
			wantSuite:    "RB-1001",
			wantRole:     "CUSTOMER",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := gin.New()
			var gotUID, gotSuite, gotRole string
			r.GET("/protected", RequireAuth(secret, tc.allowedRoles...), func(c *gin.Context) {
				gotUID = c.GetString("userID")
				gotSuite = c.GetString("suiteNo")
				gotRole = c.GetString("userRole")
				c.Status(http.StatusOK)
			})

			req := httptest.NewRequest(http.MethodGet, "/protected", nil)
			if tc.authHeader != "" {
				req.Header.Set("Authorization", tc.authHeader)
			}
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)

			if w.Code != tc.wantCode {
				t.Fatalf("status = %d, want %d (body: %s)", w.Code, tc.wantCode, w.Body.String())
			}
			if tc.wantCode == http.StatusOK {
				if gotUID != tc.wantUID || gotSuite != tc.wantSuite || gotRole != tc.wantRole {
					t.Fatalf("context mismatch: got (%s, %s, %s), want (%s, %s, %s)",
						gotUID, gotSuite, gotRole, tc.wantUID, tc.wantSuite, tc.wantRole)
				}
			}
		})
	}
}

func TestEnforceAdminWriteRules(t *testing.T) {
	gin.SetMode(gin.TestMode)

	tests := []struct {
		name     string
		role     string
		method   string
		wantCode int
	}{
		{"ADMIN GET allowed", "ADMIN", http.MethodGet, http.StatusOK},
		{"ADMIN POST allowed", "ADMIN", http.MethodPost, http.StatusOK},
		{"ADMIN PUT blocked", "ADMIN", http.MethodPut, http.StatusForbidden},
		{"ADMIN PATCH blocked", "ADMIN", http.MethodPatch, http.StatusForbidden},
		{"ADMIN DELETE blocked", "ADMIN", http.MethodDelete, http.StatusForbidden},
		{"SUPER_ADMIN PUT allowed", "SUPER_ADMIN", http.MethodPut, http.StatusOK},
		{"SUPER_ADMIN PATCH allowed", "SUPER_ADMIN", http.MethodPatch, http.StatusOK},
		{"SUPER_ADMIN DELETE allowed", "SUPER_ADMIN", http.MethodDelete, http.StatusOK},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := gin.New()
			r.Use(func(c *gin.Context) {
				c.Set("userRole", tc.role)
				c.Next()
			})
			r.Use(EnforceAdminWriteRules())
			r.Any("/resource", func(c *gin.Context) {
				c.Status(http.StatusOK)
			})

			req := httptest.NewRequest(tc.method, "/resource", nil)
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)

			if w.Code != tc.wantCode {
				t.Fatalf("%s %s status = %d, want %d", tc.role, tc.method, w.Code, tc.wantCode)
			}
		})
	}
}

func TestStrictCORS(t *testing.T) {
	gin.SetMode(gin.TestMode)

	r := gin.New()
	r.Use(StrictCORS([]string{"https://indorajje.vercel.app"}))
	r.GET("/ping", func(c *gin.Context) { c.Status(http.StatusOK) })

	// Allowed origin preflight
	reqAllowed := httptest.NewRequest(http.MethodOptions, "/ping", nil)
	reqAllowed.Header.Set("Origin", "https://indorajje.vercel.app")
	wAllowed := httptest.NewRecorder()
	r.ServeHTTP(wAllowed, reqAllowed)
	if wAllowed.Code != http.StatusNoContent {
		t.Fatalf("OPTIONS status = %d, want %d", wAllowed.Code, http.StatusNoContent)
	}
	if got := wAllowed.Header().Get("Access-Control-Allow-Origin"); got != "https://indorajje.vercel.app" {
		t.Fatalf("ACAO = %q, want allowed origin", got)
	}

	// Disallowed origin
	reqBlocked := httptest.NewRequest(http.MethodGet, "/ping", nil)
	reqBlocked.Header.Set("Origin", "https://evil.example.com")
	wBlocked := httptest.NewRecorder()
	r.ServeHTTP(wBlocked, reqBlocked)
	if got := wBlocked.Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("expected empty ACAO for untrusted origin, got %q", got)
	}
}

func TestRateLimitByIP(t *testing.T) {
	gin.SetMode(gin.TestMode)

	r := gin.New()
	r.Use(RateLimitByIP(2, 50*time.Millisecond))
	r.GET("/limited", func(c *gin.Context) { c.Status(http.StatusOK) })

	for i := 1; i <= 3; i++ {
		req := httptest.NewRequest(http.MethodGet, "/limited", nil)
		req.RemoteAddr = "203.0.113.10:12345"
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)

		want := http.StatusOK
		if i == 3 {
			want = http.StatusTooManyRequests
		}
		if w.Code != want {
			t.Fatalf("request %d status = %d, want %d", i, w.Code, want)
		}
	}

	time.Sleep(60 * time.Millisecond)
	reqAfter := httptest.NewRequest(http.MethodGet, "/limited", nil)
	reqAfter.RemoteAddr = "203.0.113.10:12345"
	wAfter := httptest.NewRecorder()
	r.ServeHTTP(wAfter, reqAfter)
	if wAfter.Code != http.StatusOK {
		t.Fatalf("after window reset status = %d, want 200", wAfter.Code)
	}
}

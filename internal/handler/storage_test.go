package handler

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	"indoraajje-api/internal/service"

	"github.com/gin-gonic/gin"
)

func TestPresignUpload_FileGuards(t *testing.T) {
	gin.SetMode(gin.TestMode)
	h := NewStorageHandler(&service.R2StorageService{}, nil)

	tests := []struct {
		name     string
		role     string
		body     string
		wantCode int
	}{
		{
			name:     "invoice accepts valid PDF under 5MB",
			role:     "CUSTOMER",
			body:     `{"purpose":"INVOICE","fileName":"invoice.pdf","contentType":"application/pdf","sizeBytes":102400}`,
			wantCode: http.StatusOK,
		},
		{
			name:     "invoice rejects SVG XSS vector",
			role:     "CUSTOMER",
			body:     `{"purpose":"INVOICE","fileName":"evil.svg","contentType":"image/svg+xml","sizeBytes":1024}`,
			wantCode: http.StatusBadRequest,
		},
		{
			name:     "payment proof rejects PNG",
			role:     "CUSTOMER",
			body:     `{"purpose":"PAYMENT_PROOF","fileName":"receipt.png","contentType":"image/png","sizeBytes":20480}`,
			wantCode: http.StatusBadRequest,
		},
		{
			name:     "invoice rejects file over 5MB",
			role:     "CUSTOMER",
			body:     `{"purpose":"INVOICE","fileName":"huge.pdf","contentType":"application/pdf","sizeBytes":5242881}`,
			wantCode: http.StatusBadRequest,
		},
		{
			name:     "customer cannot upload package photo",
			role:     "CUSTOMER",
			body:     `{"purpose":"PACKAGE_PHOTO","fileName":"box.jpg","contentType":"image/jpeg","sizeBytes":10240}`,
			wantCode: http.StatusForbidden,
		},
		{
			name:     "admin can upload JPG package photo",
			role:     "ADMIN",
			body:     `{"purpose":"PACKAGE_PHOTO","fileName":"box.jpg","contentType":"image/jpeg","sizeBytes":10240}`,
			wantCode: http.StatusOK,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := gin.New()
			r.POST("/storage/presign-upload", func(c *gin.Context) {
				c.Set("userID", "user-1")
				c.Set("userRole", tc.role)
				h.PresignUpload(c)
			})

			req := httptest.NewRequest(http.MethodPost, "/storage/presign-upload", bytes.NewBufferString(tc.body))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)

			if w.Code != tc.wantCode {
				t.Fatalf("status = %d, want %d (body: %s)", w.Code, tc.wantCode, w.Body.String())
			}
		})
	}
}

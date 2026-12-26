package handler

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestLockCurrenciesFromUsd(t *testing.T) {
	tests := []struct {
		name    string
		usdIn   float64
		wantIdr float64
		wantUsd float64
		wantMvr float64
	}{
		{"whole dollar", 10, 158000, 10, 154.2},
		{"fractional rounding", 12.345, 195130, 12.35, 190.44},
		{"zero", 0, 0, 0, 0},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			idr, usd, mvr := lockCurrenciesFromUsd(tc.usdIn)
			if idr != tc.wantIdr || usd != tc.wantUsd || mvr != tc.wantMvr {
				t.Fatalf("lockCurrenciesFromUsd(%v) = (%v, %v, %v), want (%v, %v, %v)",
					tc.usdIn, idr, usd, mvr, tc.wantIdr, tc.wantUsd, tc.wantMvr)
			}
		})
	}
}

func TestCheckoutShipment_PayloadValidation(t *testing.T) {
	gin.SetMode(gin.TestMode)
	h := NewCustomerHandler(nil)

	tests := []struct {
		name string
		body string
	}{
		{
			name: "unsupported courier rejected",
			body: `{"addressId":"addr-1","courier":"FEDEX","packageIds":["pkg-1"],"shippingFeeUsd":25}`,
		},
		{
			name: "empty packageIds rejected",
			body: `{"addressId":"addr-1","courier":"DHL","packageIds":[],"shippingFeeUsd":25}`,
		},
		{
			name: "non-positive shippingFeeUsd rejected",
			body: `{"addressId":"addr-1","courier":"GOORITA","packageIds":["pkg-1"],"shippingFeeUsd":0}`,
		},
		{
			name: "missing addressId rejected",
			body: `{"courier":"EMS","packageIds":["pkg-1"],"shippingFeeUsd":10}`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := gin.New()
			r.POST("/checkout", func(c *gin.Context) {
				c.Set("userID", "user-1")
				h.CheckoutShipment(c)
			})

			req := httptest.NewRequest(http.MethodPost, "/checkout", bytes.NewBufferString(tc.body))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)

			if w.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400 (body: %s)", w.Code, w.Body.String())
			}
		})
	}
}

func TestValidateCourierDestination(t *testing.T) {
	tests := []struct {
		courier string
		country string
		wantErr bool
	}{
		{"REDBOX", "MV", false},
		{"REDBOX", "Maldives", false},
		{"REDBOX", "MY", true},
		{"GOORITA", "AU", false},
		{"GOORITA", "Australia", false},
		{"GOORITA", "SG", true},
		{"DHL", "MY", false},
		{"EMS", "JP", false},
	}

	for _, tc := range tests {
		err := validateCourierDestination(tc.courier, tc.country)
		if (err != nil) != tc.wantErr {
			t.Fatalf("validateCourierDestination(%q, %q) err = %v, wantErr = %v",
				tc.courier, tc.country, err, tc.wantErr)
		}
	}
}

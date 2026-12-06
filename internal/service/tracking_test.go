package service

import "testing"

func TestMaskRecipientName(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{"empty string", "", "R***"},
		{"whitespace only", "   ", "R***"},
		{"single word", "Aishath", "A***"},
		{"two words", "Aishath Hassan", "A*** H***"},
		{"three words with extra spaces", "  Nur   Alief   Putra ", "N*** A*** P***"},
		{"unicode name", "Élodie", "É***"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := MaskRecipientName(tc.input); got != tc.want {
				t.Fatalf("MaskRecipientName(%q) = %q, want %q", tc.input, got, tc.want)
			}
		})
	}
}

func TestMapCourierStatus(t *testing.T) {
	tests := []struct {
		raw  string
		want string
	}{
		{"Shipment delivered to recipient", "DELIVERED"},
		{"With delivery courier", "OUT_FOR_DELIVERY"},
		{"Out for delivery", "OUT_FOR_DELIVERY"},
		{"Customs clearance completed", "CUSTOMS_CLEARANCE"},
		{"Shipment on hold", "EXCEPTION_HOLD"},
		{"Delivery exception reported", "EXCEPTION_HOLD"},
		{"Picked up from shipper", "WAREHOUSE_RECEIVED"},
		{"Received at origin hub", "WAREHOUSE_RECEIVED"},
		{"Departed Jakarta facility", "IN_TRANSIT"},
	}

	for _, tc := range tests {
		t.Run(tc.raw, func(t *testing.T) {
			if got := MapCourierStatus(tc.raw); got != tc.want {
				t.Fatalf("MapCourierStatus(%q) = %q, want %q", tc.raw, got, tc.want)
			}
		})
	}
}

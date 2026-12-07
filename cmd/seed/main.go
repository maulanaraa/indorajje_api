package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/joho/godotenv"
	"golang.org/x/crypto/bcrypt"
)

type seedCustomer struct {
	SuiteNo string
	Name    string
	Email   string
	Phone   string
	City    string
	Address string
	Postal  string
}

func main() {
	_ = godotenv.Load()
	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		log.Fatal("DATABASE_URL is required")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	pool, err := pgxpool.New(ctx, dbURL)
	if err != nil {
		log.Fatalf("connect db: %v", err)
	}
	defer pool.Close()

	hashBytes, err := bcrypt.GenerateFromPassword([]byte("IndoRaajje123!"), bcrypt.DefaultCost)
	if err != nil {
		log.Fatalf("hash password: %v", err)
	}
	pwHash := string(hashBytes)

	// 1. Ensure Racks
	racks := []struct {
		code string
		zone string
	}{
		{"A-1", "MAIN"},
		{"A-2", "MAIN"},
		{"A-3", "MAIN"},
		{"B-1", "PRIORITY"},
		{"M-3", "MALDIVES"},
	}
	rackIDs := map[string]string{}
	for _, r := range racks {
		var id string
		if err := pool.QueryRow(ctx, `
			INSERT INTO racks (code, zone, capacity, active)
			VALUES ($1, $2, 50, TRUE)
			ON CONFLICT (code) DO UPDATE SET active = TRUE
			RETURNING id::text
		`, r.code, r.zone).Scan(&id); err != nil {
			log.Fatalf("seed rack %s: %v", r.code, err)
		}
		rackIDs[r.code] = id
	}

	// 2. Seed 10 Real Customer Accounts + Addresses
	customers := []seedCustomer{
		{"RB-1061", "Aishath Mohamed", "aishath.mohamed@indoraajje.demo", "+960 778-1061", "Malé", "H. Orchid Magu, Henveiru", "20002"},
		{"RB-1062", "Ibrahim Rasheed", "ibrahim.rasheed@indoraajje.demo", "+960 778-1062", "Hulhumalé", "Lot 10421, Nirolhu Magu", "23000"},
		{"RB-1063", "Mariyam Nasha", "mariyam.nasha@indoraajje.demo", "+960 792-1063", "Malé", "M. Sosun Villa, Majeedhee Magu", "20110"},
		{"RB-1064", "Ali Sameem", "ali.sameem@indoraajje.demo", "+960 966-1064", "Addu City", "Nooreethila, Hithadhoo", "19020"},
		{"RB-1065", "Fathimath Zaha", "fathimath.zaha@indoraajje.demo", "+960 743-1065", "Hulhumalé", "Fithiroanu Magu, Flat 4B", "23000"},
		{"RB-1066", "Ahmed Zaus Zahid", "ahmed.zahid@indoraajje.demo", "+960 922-1066", "Maafushi", "Kuredhi Beach Villa, K. Maafushi", "08090"},
		{"RB-1067", "Sanaa Mufeedh", "sanaa.mufeedh@indoraajje.demo", "+960 792-1067", "Malé", "G. Bluebell, Boduthakurufaanu Magu", "20066"},
		{"RB-1068", "Hassan Shareef", "hassan.shareef@indoraajje.demo", "+960 777-1068", "Villimalé", "V. Dhiggaa Magu, House 12", "21010"},
		{"RB-1069", "Aminath Shazna", "aminath.shazna@indoraajje.demo", "+960 755-1069", "Kulhudhuffushi", "Ameenee Magu, HDh. Kulhudhuffushi", "02140"},
		{"RB-1070", "Mohamed Nafiu", "mohamed.nafiu@indoraajje.demo", "+960 948-1070", "Hulhumalé", "Reethigas Magu, Phase 2 Tower 8", "23000"},
	}

	userIDs := map[string]string{}
	addrIDs := map[string]string{}
	for _, c := range customers {
		var uid string
		err := pool.QueryRow(ctx, `
			INSERT INTO users (suite_no, name, email, phone, password_hash, auth_provider, role, verified, active)
			VALUES ($1, $2, $3, $4, $5, 'LOCAL', 'CUSTOMER', TRUE, TRUE)
			ON CONFLICT (email) DO UPDATE SET name = EXCLUDED.name, verified = TRUE, active = TRUE
			RETURNING id::text
		`, c.SuiteNo, c.Name, c.Email, c.Phone, pwHash).Scan(&uid)
		if err != nil {
			log.Fatalf("seed user %s: %v", c.Email, err)
		}
		userIDs[c.SuiteNo] = uid

		var aid string
		err = pool.QueryRow(ctx, `
			SELECT id::text FROM customer_addresses WHERE user_id = $1::uuid LIMIT 1
		`, uid).Scan(&aid)
		if err != nil {
			if err := pool.QueryRow(ctx, `
				INSERT INTO customer_addresses (user_id, label, country, city, address_line, postal_code, is_default)
				VALUES ($1::uuid, 'Home Maldives', 'Maldives', $2, $3, $4, TRUE)
				RETURNING id::text
			`, uid, c.City, c.Address, c.Postal).Scan(&aid); err != nil {
				log.Fatalf("seed address %s: %v", c.SuiteNo, err)
			}
		}
		addrIDs[c.SuiteNo] = aid
	}

	// 3. Seed 10 Packages + Items across realistic statuses
	pkgSeeds := []struct {
		PkgNo, SuiteNo, Rack, Tracking, Courier, Desc, InvStatus, Status string
		Weight, L, W, H, Vol, Val                                        float64
		ItemName                                                         string
		ItemQty                                                          int
		ItemPrice                                                        float64
	}{
		{"PKG-2612-101", "RB-1061", "M-3", "JP8821049101", "JNE", "Indonesian Batik & Dresses", "APPROVED", "READY_TO_SEND", 2.5, 31, 20, 24, 2.98, 82.00, "Batik Dress Set", 2, 41.00},
		{"PKG-2612-102", "RB-1062", "A-1", "SPXID066405102", "SHOPEE EXPRESS", "Kopi Nusantara & Snacks", "APPROVED", "READY_TO_SEND", 3.0, 34, 31, 15, 3.16, 45.00, "Arabica Coffee Beans 1kg", 3, 15.00},
		{"PKG-2612-103", "RB-1063", "A-2", "JZ3039585103", "J&T EXPRESS", "Skincare & Personal Care", "PENDING_REVIEW", "ACTION_REQUIRED", 1.5, 25, 20, 12, 1.20, 64.00, "Wardah Skincare Bundle", 4, 16.00},
		{"PKG-2612-104", "RB-1064", "A-3", "TKPD99120104", "SICEPAT", "Spareparts & Tools", "APPROVED", "SHIP_REQUESTED", 1.2, 30, 22, 10, 1.32, 38.00, "Motorcycle Sparepart", 2, 19.00},
		{"PKG-2612-105", "RB-1065", "B-1", "JNAC306794105", "JNE", "Hotel Linen & Amenities", "APPROVED", "SHIP_REQUESTED", 5.0, 40, 34, 25, 6.80, 185.00, "Hotel Cotton Towels", 10, 18.50},
		{"PKG-2612-106", "RB-1066", "M-3", "SPXID066405106", "SHOPEE EXPRESS", "Hair Styler & Electronics", "APPROVED", "SHIPPED", 2.2, 31, 20, 18, 2.23, 88.00, "Electric Hair Styler", 1, 88.00},
		{"PKG-2612-107", "RB-1067", "A-1", "JZ3039585107", "J&T EXPRESS", "Muslim Fashion Clothes", "APPROVED", "SHIPPED", 6.0, 41, 31, 26, 6.61, 152.00, "Modest Tunic & Hijab", 6, 25.33},
		{"PKG-2612-108", "RB-1068", "A-2", "TKPD99120108", "TOKOPEDIA", "Herbal Tea & Spices", "PENDING_REVIEW", "DRAFT", 1.8, 24, 18, 14, 1.21, 32.00, "Indonesian Spice Pack", 4, 8.00},
		{"PKG-2612-109", "RB-1069", "B-1", "JNAC306794109", "JNE", "Kids Clothing Set", "APPROVED", "READY_TO_SEND", 3.5, 35, 27, 15, 2.84, 72.00, "Kids Cotton Pajamas", 6, 12.00},
		{"PKG-2612-110", "RB-1070", "M-3", "SPXID066405110", "SHOPEE EXPRESS", "Beauty Serum & Sunscreen", "APPROVED", "SHIPPED", 2.0, 28, 20, 15, 1.68, 95.00, "Facial Serum Pack", 5, 19.00},
	}

	pkgIDs := map[string]string{}
	for _, p := range pkgSeeds {
		var pid string
		err := pool.QueryRow(ctx, `
			INSERT INTO packages (
				package_no, user_id, rack_id, source, local_tracking_no, courier_local,
				description, declared_value_usd, actual_weight_kg, length_cm, width_cm, height_cm, vol_weight_kg,
				invoice_verify_status, status
			)
			VALUES ($1, $2::uuid, $3::uuid, 'SELF', $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)
			ON CONFLICT (package_no) DO UPDATE SET status = EXCLUDED.status
			RETURNING id::text
		`, p.PkgNo, userIDs[p.SuiteNo], rackIDs[p.Rack], p.Tracking, p.Courier, p.Desc,
			p.Val, p.Weight, p.L, p.W, p.H, p.Vol, p.InvStatus, p.Status).Scan(&pid)
		if err != nil {
			log.Fatalf("seed package %s: %v", p.PkgNo, err)
		}
		pkgIDs[p.PkgNo] = pid

		var cnt int
		_ = pool.QueryRow(ctx, `SELECT COUNT(*) FROM package_items WHERE package_id = $1::uuid`, pid).Scan(&cnt)
		if cnt == 0 {
			_, _ = pool.Exec(ctx, `
				INSERT INTO package_items (package_id, name, qty, unit_price_usd)
				VALUES ($1::uuid, $2, $3, $4)
			`, pid, p.ItemName, p.ItemQty, p.ItemPrice)
		}
	}

	// 4. Seed 10 Assisted Shopping Requests
	shopSeeds := []struct {
		OrderNo, SuiteNo, Product, URL, Status, Notes string
		Qty                                           int
		Price, Margin                                 float64
	}{
		{"REQ-2612-101", "RB-1061", "Somethinc Ceramic Skin Saviour", "https://shopee.co.id/somethinc-cream", "PENDING_QUOTE", "Please buy 50ml jar", 2, 0, 0},
		{"REQ-2612-102", "RB-1062", "Kopi Kapal Api Special 10x165g", "https://tokopedia.com/kapal-api-pack", "QUOTED", "Original black roast", 3, 18.00, 4.50},
		{"REQ-2612-103", "RB-1063", "Buttonscarves Voile Square Hijab", "https://buttonscarves.com/voile", "PAID", "Color: Dusty Rose & Cream", 2, 42.00, 6.00},
		{"REQ-2612-104", "RB-1064", "Eiger Riding Backpack 25L", "https://eigeradventure.com/pack-25l", "PURCHASED", "Black color with raincover", 1, 55.00, 8.00},
		{"REQ-2612-105", "RB-1067", "Wardah Colorfit Lip Ink Set", "https://shopee.co.id/wardah-lip-ink", "PENDING_QUOTE", "Shades 01, 03, 04, 06", 4, 0, 0},
		{"REQ-2612-106", "RB-1069", "Batik Keris Kids Shirt", "https://tokopedia.com/batik-keris-kids", "QUOTED", "Size L (age 8-9)", 2, 28.00, 5.00},
		{"REQ-2612-107", "RB-1065", "Erigo Oversized Hoodie Navy", "https://shopee.co.id/erigo-hoodie-navy", "PENDING_QUOTE", "Size XL, cancel if out of stock", 2, 0, 0},
		{"REQ-2612-108", "RB-1066", "Avoskin Miraculous Refining Toner", "https://tokopedia.com/avoskin-toner", "PURCHASED", "100ml bottle, bubble wrap", 3, 36.00, 5.50},
		{"REQ-2612-109", "RB-1068", "Consina Tarebbi 60L Carrier", "https://shopee.co.id/consina-tarebbi", "QUOTED", "Olive green", 1, 48.00, 7.00},
		{"REQ-2612-110", "RB-1070", "Indomie Goreng Jumbo Carton (40pcs)", "https://tokopedia.com/indomie-jumbo", "REJECTED", "Expired promo listing", 2, 0, 0},
	}
	for _, sr := range shopSeeds {
		total := sr.Price + sr.Margin
		_, err := pool.Exec(ctx, `
			INSERT INTO shopping_requests (order_no, user_id, product_name, product_url, qty, notes, item_price_usd, margin_usd, total_quote_usd, status)
			VALUES ($1, $2::uuid, $3, $4, $5, $6, NULLIF($7::numeric, 0), NULLIF($8::numeric, 0), NULLIF($9::numeric, 0), $10)
			ON CONFLICT (order_no) DO UPDATE SET notes = EXCLUDED.notes
		`, sr.OrderNo, userIDs[sr.SuiteNo], sr.Product, sr.URL, sr.Qty, sr.Notes, sr.Price, sr.Margin, total, sr.Status)
		if err != nil {
			log.Fatalf("seed shopping %s: %v", sr.OrderNo, err)
		}
	}

	// 5. Seed 5 Shipments + Shipment Packages + Invoices + Tracking Events
	shipSeeds := []struct {
		ShpNo, TrackCode, SuiteNo, Courier, Awb, Status, PayStatus, PkgNo, InvNo string
		Weight, FeeUsd                                                          float64
	}{
		{"SHP-2612-101", "RB-98101", "RB-1064", "REDBOX", "RB3603185101", "PENDING_PAYMENT", "UNPAID", "PKG-2612-104", "INV-2612-101", 1.32, 14.50},
		{"SHP-2612-102", "RB-98102", "RB-1065", "REDBOX", "RB3603185102", "READY_TO_SHIP", "PAID", "PKG-2612-105", "INV-2612-102", 6.80, 62.00},
		{"SHP-2612-103", "RB-98103", "RB-1066", "DHL", "DHL998120103", "SHIPPED", "PAID", "PKG-2612-106", "INV-2612-103", 2.23, 58.00},
		{"SHP-2612-104", "RB-98104", "RB-1067", "REDBOX", "RB3603185104", "SHIPPED", "PAID", "PKG-2612-107", "INV-2612-104", 6.61, 59.50},
		{"SHP-2612-105", "RB-98105", "RB-1070", "EMS", "EE884120105ID", "SHIPPED", "PAID", "PKG-2612-110", "INV-2612-105", 2.00, 39.00},
	}
	for _, s := range shipSeeds {
		var sid string
		err := pool.QueryRow(ctx, `
			INSERT INTO shipments (shipment_no, tracking_code, user_id, address_id, courier, courier_awb, to_country, total_weight_kg, shipping_fee_usd, locked, status, payment_status)
			VALUES ($1, $2, $3::uuid, $4::uuid, $5, $6, 'Maldives', $7, $8, TRUE, $9, $10)
			ON CONFLICT (shipment_no) DO UPDATE SET status = EXCLUDED.status
			RETURNING id::text
		`, s.ShpNo, s.TrackCode, userIDs[s.SuiteNo], addrIDs[s.SuiteNo], s.Courier, s.Awb, s.Weight, s.FeeUsd, s.Status, s.PayStatus).Scan(&sid)
		if err != nil {
			log.Fatalf("seed shipment %s: %v", s.ShpNo, err)
		}

		_, _ = pool.Exec(ctx, `
			INSERT INTO shipment_packages (shipment_id, package_id)
			VALUES ($1::uuid, $2::uuid)
			ON CONFLICT DO NOTHING
		`, sid, pkgIDs[s.PkgNo])

		invStatus := "UNPAID"
		if s.PayStatus == "PAID" {
			invStatus = "PAID"
		}
		_, _ = pool.Exec(ctx, `
			INSERT INTO invoices (invoice_no, user_id, type, reference_id, amount_idr, amount_usd, amount_mvr, status)
			VALUES ($1, $2::uuid, 'SHIPPING_FREIGHT', $3::uuid, $4, $5, $6, $7)
			ON CONFLICT (invoice_no) DO NOTHING
		`, s.InvNo, userIDs[s.SuiteNo], sid, s.FeeUsd*15800, s.FeeUsd, s.FeeUsd*15.42, invStatus)

		var evCnt int
		_ = pool.QueryRow(ctx, `SELECT COUNT(*) FROM tracking_events WHERE shipment_id = $1::uuid`, sid).Scan(&evCnt)
		if evCnt == 0 {
			evStatus := "WAREHOUSE_RECEIVED"
			evDesc := "Package processed at Tangerang Hub"
			if s.Status == "SHIPPED" {
				evStatus = "IN_TRANSIT"
				evDesc = fmt.Sprintf("Departed Indonesia via %s", s.Courier)
			}
			_, _ = pool.Exec(ctx, `
				INSERT INTO tracking_events (shipment_id, timestamp_utc, location, status, description, source)
				VALUES ($1::uuid, NOW(), 'Tangerang Hub, ID', $2, $3, 'MANUAL_ADMIN')
			`, sid, evStatus, evDesc)
		}
	}

	// 6. Seed Pre-Arrivals & Shipment Exports
	preArrivals := []struct {
		Suite, Track, Vendor, Courier, Eta, Status string
	}{
		{"RB-1061", "JP9920148001", "Shopee", "JNE", "Dec 9, 2026", "EXPECTED"},
		{"RB-1062", "SPXID09911002", "Shopee", "Shopee Express", "Dec 10, 2026", "EXPECTED"},
		{"RB-1065", "TKPD88120003", "Tokopedia", "SiCepat", "Dec 8, 2026", "RECEIVED"},
	}
	for _, pa := range preArrivals {
		var exists bool
		_ = pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pre_arrivals WHERE tracking_no = $1)`, pa.Track).Scan(&exists)
		if !exists {
			_, _ = pool.Exec(ctx, `
				INSERT INTO pre_arrivals (suite_no, tracking_no, vendor, courier, eta_date, status)
				VALUES ($1, $2, $3, $4, $5, $6)
			`, pa.Suite, pa.Track, pa.Vendor, pa.Courier, pa.Eta, pa.Status)
		}
	}

	_, _ = pool.Exec(ctx, `
		INSERT INTO shipment_exports (serial, mawb, dispatch_date, to_country, status, boxes)
		VALUES
			('MS/ID/2612-01', '232-71503095', 'Dec 6, 2026, 09:24 AM', 'Indonesia', 'EXPORT GENERATED', '[{"id":"bx-1","label":"Box 1","lengthCm":60,"breadthCm":45,"heightCm":40,"dimensions":"60 x 45 x 40","volWeightKg":21.6,"massWeightKg":19.4,"shipmentCount":2}]'::jsonb),
			('MS/ID/2612-02', '126-88412091', 'Dec 5, 2026, 04:10 PM', 'Indonesia', 'SHIPMENTS DEPARTED', '[{"id":"bx-2","label":"Box 1","lengthCm":50,"breadthCm":40,"heightCm":35,"dimensions":"50 x 40 x 35","volWeightKg":14.0,"massWeightKg":12.5,"shipmentCount":3}]'::jsonb)
		ON CONFLICT (serial) DO NOTHING
	`)

	// 7. Seed Pickup Requests from seeded customers
	pickups := []struct {
		OrderNo, CustomerName, Vendor, Location, Status string
	}{
		{"PR/ID/2612-01", "Aishath Mohamed", "Toko Batik Nusantara", "Tanah Abang Blok A Lt. 2, Jakarta Pusat", "REQUESTED"},
		{"PR/ID/2612-02", "Ibrahim Rasheed", "Lazada Official Warehouse", "Jl. Raya Bogor KM 24, Jakarta Timur", "REQUESTED"},
		{"PR/ID/2612-03", "Mariyam Nasha", "Kopi Kenangan Roastery", "Kemang Raya No. 45, Jakarta Selatan", "CONFIRMED"},
		{"PR/ID/2612-04", "Ali Sameem", "Eiger Adventure Store", "Jl. Sumatera No. 23, Bandung", "PICKED UP"},
		{"PR/ID/2612-05", "Fathimath Zaha", "Wardah Beauty Hub", "BSD City Sektor 7, Tangerang Selatan", "CANCELLED"},
	}
	for _, pk := range pickups {
		var exists bool
		_ = pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM shopping_pickups WHERE order_no = $1)`, pk.OrderNo).Scan(&exists)
		if !exists {
			_, _ = pool.Exec(ctx, `
				INSERT INTO shopping_pickups (order_no, customer_name, vendor, location, status)
				VALUES ($1, $2, $3, $4, $5)
			`, pk.OrderNo, pk.CustomerName, pk.Vendor, pk.Location, pk.Status)
		}
	}

	fmt.Println("Seed completed: 10 customers, 10 packages, 10 shopping requests, 5 shipments, 3 pre-arrivals, 2 exports, 5 pickups.")
}

package server

import (
	"time"

	"indoraajje-api/internal/config"
	"indoraajje-api/internal/handler"
	"indoraajje-api/internal/middleware"
	"indoraajje-api/internal/service"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"
)

func SetupRouter(cfg config.Config, dbPool *pgxpool.Pool) *gin.Engine {
	if cfg.AppEnv == "production" {
		gin.SetMode(gin.ReleaseMode)
	}

	router := gin.New()
	_ = router.SetTrustedProxies([]string{"127.0.0.1", "::1", "10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16"})
	router.Use(gin.Recovery())
	router.Use(gin.Logger())
	router.Use(middleware.StrictCORS(cfg.CORSAllowedOrigins))
	router.Use(middleware.RequestTimeout(15 * time.Second))

	health := handler.NewHealthHandler(dbPool)
	emailSvc := service.NewEmailService(cfg.BrevoAPIKey, cfg.BrevoSenderEmail, cfg.BrevoSenderName)
	r2Svc := service.NewR2StorageService(cfg.R2AccountID, cfg.R2AccessKeyID, cfg.R2SecretAccessKey, cfg.R2BucketName)
	supaSvc := service.NewSupabaseStorageService(cfg.SupabaseURL, cfg.SupabaseSecretKey, cfg.SupabaseBucket)
	trackSvc := service.NewTrackingService(cfg.DHLAPIKey, cfg.Track17APIKey)
	auth := handler.NewAuthHandler(dbPool, cfg, emailSvc)
	adminUsers := handler.NewAdminUserHandler(dbPool, emailSvc)
	adminOps := handler.NewAdminOpsHandler(dbPool, emailSvc)
	adminWiring := handler.NewAdminWiringHandler(dbPool)
	notifs := handler.NewNotificationHandler(dbPool)
	customer := handler.NewCustomerHandler(dbPool)
	storage := handler.NewStorageHandler(r2Svc, supaSvc)
	storage.SetDB(dbPool)
	pub := handler.NewPublicHandler(dbPool, trackSvc)

	publicRateLimit := middleware.RateLimitByIPWithRedis(30, time.Minute, cfg.RedisURL)

	router.GET("/healthz", health.Check)

	v1 := router.Group("/api/v1")
	{
		v1.GET("/healthz", health.Check)
		v1.GET("/rates", pub.ListRates)
		v1.GET("/currencies", adminWiring.GetCurrencies)
		v1.GET("/track/:code", publicRateLimit, pub.TrackShipment)

		authGroup := v1.Group("/auth")
		{
			authGroup.POST("/register", publicRateLimit, auth.Register)
			authGroup.POST("/verify-email", auth.VerifyEmail)
			authGroup.POST("/resend-verification", publicRateLimit, auth.ResendVerification)
			authGroup.POST("/google", publicRateLimit, auth.GoogleAuth)
			authGroup.POST("/login", publicRateLimit, auth.Login)
			authGroup.POST("/refresh", auth.Refresh)
			authGroup.POST("/logout", auth.Logout)
			authGroup.POST("/forgot-password", publicRateLimit, auth.ForgotPassword)
			authGroup.POST("/reset-password", auth.ResetPassword)

			authed := authGroup.Group("")
			authed.Use(middleware.RequireAuth(cfg.JWTAccessSecret))
			authed.GET("/me", auth.Me)
			authed.POST("/change-password", auth.ChangePassword)
		}

		notifGroup := v1.Group("/notifications")
		notifGroup.Use(middleware.RequireAuth(cfg.JWTAccessSecret))
		{
			notifGroup.GET("", notifs.List)
			notifGroup.POST("/read-all", notifs.MarkAllRead)
			notifGroup.POST("/:id/read", notifs.MarkRead)
		}

		customerGroup := v1.Group("/customer")
		customerGroup.Use(middleware.RequireAuth(cfg.JWTAccessSecret, "CUSTOMER", "SUPER_ADMIN"))
		{
			customerGroup.GET("/addresses", customer.ListAddresses)
			customerGroup.POST("/addresses", customer.CreateAddress)
			customerGroup.DELETE("/addresses/:id", customer.DeleteAddress)

			customerGroup.GET("/assisted-shopping", customer.ListAssistedShopping)
			customerGroup.POST("/assisted-shopping", customer.CreateAssistedShopping)
			customerGroup.POST("/assisted-shopping/:id/approve", customer.ApproveAssistedQuote)
			customerGroup.POST("/assisted-shopping/:id/reject", customer.RejectAssistedQuote)
			customerGroup.DELETE("/assisted-shopping/:id", customer.DeleteAssistedShopping)

			customerGroup.GET("/self-shopping", customer.ListSelfShopping)
			customerGroup.POST("/self-shopping", customer.CreateSelfShopping)

			customerGroup.GET("/packages", customer.ListPackages)
			customerGroup.POST("/packages/:id/invoice", customer.UploadPackageInvoice)
			customerGroup.POST("/shipments/checkout", customer.CheckoutShipment)
			customerGroup.GET("/shipments", customer.ListShipments)

			customerGroup.GET("/invoices", customer.ListInvoices)
			customerGroup.POST("/invoices/:id/pay", customer.SubmitPaymentProof)

			customerGroup.PATCH("/profile", customer.UpdateProfile)
			customerGroup.POST("/verify-email/send", auth.SendEmailVerificationCode)
			customerGroup.POST("/verify-email/confirm", auth.ConfirmEmailVerificationCode)
		}

		storageGroup := v1.Group("/storage")
		storageGroup.Use(middleware.RequireAuth(cfg.JWTAccessSecret))
		{
			storageGroup.POST("/presign-upload", storage.PresignUpload)
			storageGroup.GET("/presign-view", storage.PresignView)
		}

		// Admin panel routes: ADMIN can read (GET) & create (POST), but CANNOT edit (PUT/PATCH) or delete (DELETE).
		// Only SUPER_ADMIN has full edit/delete & staff management permissions.
		superOnly := middleware.RequireAuth(cfg.JWTAccessSecret, "SUPER_ADMIN")
		adminGroup := v1.Group("/admin")
		adminGroup.Use(middleware.RequireAuth(cfg.JWTAccessSecret, "ADMIN", "SUPER_ADMIN"))
		adminGroup.Use(middleware.EnforceAdminWriteRules())
		{
			adminGroup.GET("/dashboard/metrics", adminOps.DashboardMetrics)

			adminGroup.GET("/packages", adminOps.ListPackages)
			adminGroup.GET("/packages/by-tracking/:tracking", adminOps.FindPackageByTracking)
			adminGroup.GET("/packages/:id", adminOps.GetPackageDetail)
			adminGroup.GET("/packages/:id/extras", adminWiring.GetPackageExtras)
			adminGroup.POST("/packages/:id/charges", adminWiring.AddPackageCharge)
			adminGroup.POST("/packages/:id/logs", adminWiring.AddPackageLog)
			adminGroup.POST("/packages", adminOps.CreatePackage)
			adminGroup.POST("/packages/:id/update", superOnly, adminOps.UpdatePackageInfo)
			adminGroup.POST("/packages/:id/ocr-items", adminOps.GeneratePackageItemsOCR)
			adminGroup.POST("/packages/:id/items", adminOps.AddPackageItem)
			adminGroup.PATCH("/packages/:id/items/:itemId", adminOps.UpdatePackageItem)
			adminGroup.DELETE("/packages/:id/items/:itemId", adminOps.DeletePackageItem)
			adminGroup.POST("/packages/:id/missing-docs", adminOps.ToggleMissingDocs)
			adminGroup.POST("/packages/:id/photos", adminOps.AddPackagePhoto)
			adminGroup.DELETE("/packages/:id/photos", adminOps.DeletePackagePhoto)
			adminGroup.POST("/packages/:id/verify-invoice", adminOps.VerifyPackageInvoice)
			adminGroup.DELETE("/packages/:id", adminOps.DeletePackage)

			adminGroup.GET("/shopping", adminOps.ListShopping)
			adminGroup.GET("/shopping/:id", adminOps.GetShoppingDetail)
			adminGroup.POST("/shopping/:id/quote", adminOps.SendQuotation)
			adminGroup.POST("/shopping/:id/update-item", superOnly, adminOps.UpdateShoppingItem)
			adminGroup.PATCH("/shopping/:id/order-status", adminOps.UpdateShoppingOrderStatus)
			adminGroup.POST("/shopping/:id/reject", adminOps.RejectShopping)
			adminGroup.POST("/shopping/:id/complete", adminOps.CompleteShopping)
			adminGroup.POST("/shopping/sync-sheet", adminOps.SyncAllShoppingToSheet)
			adminGroup.POST("/shopping/:id/sync-sheet", adminOps.SyncShoppingToSheet)
			adminGroup.POST("/shopping/:id/map-items", adminOps.MapShoppingItems)

			adminGroup.POST("/invoices/:id/approve", superOnly, adminOps.ApproveInvoicePayment)

			adminGroup.GET("/shipments", adminOps.ListShipments)
			adminGroup.POST("/shipments", adminOps.CreateShipment)
			adminGroup.GET("/shipments/:id", adminOps.GetShipmentDetail)
			adminGroup.POST("/shipments/:id/update", superOnly, adminOps.UpdateShipmentInfo)
			adminGroup.POST("/shipments/:id/raise-invoice", superOnly, adminOps.RaiseShipmentInvoice)
			adminGroup.POST("/shipments/:id/mark-ready", adminOps.MarkShipmentReady)
			adminGroup.POST("/shipments/:id/depart", superOnly, adminOps.DepartShipment)
			adminGroup.POST("/shipments/:id/discard", superOnly, adminOps.DiscardShipment)
			adminGroup.GET("/shipments/:id/logs", adminWiring.GetShipmentLogs)
			adminGroup.POST("/shipments/:id/logs", adminWiring.AddShipmentLog)
			adminGroup.POST("/shipments/:id/photos", adminOps.AddShipmentPhoto)
			adminGroup.POST("/shipments/:id/events", adminOps.AddTrackingEvent)

			adminGroup.GET("/customers", adminOps.ListCustomers)
			adminGroup.POST("/customers", adminOps.CreateCustomer)
			adminGroup.POST("/customers/:id/toggle-verified", adminOps.ToggleCustomerVerified)
			adminGroup.POST("/customers/:id/resend-verify", adminOps.ResendCustomerVerifyEmail)
			adminGroup.POST("/customers/:id/addresses", adminOps.AddCustomerAddress)
			adminGroup.GET("/racks", adminOps.ListRacks)
			adminGroup.POST("/racks", adminOps.CreateRack)
			adminGroup.GET("/tariffs", adminWiring.ListTariffs)
			adminGroup.POST("/tariffs", adminWiring.CreateTariff)
			adminGroup.PUT("/tariffs/:id", adminWiring.UpdateTariff)
			adminGroup.DELETE("/tariffs/:id", adminWiring.DeleteTariff)
			adminGroup.GET("/charges", adminWiring.ListExtraCharges)
			adminGroup.POST("/charges", adminWiring.CreateExtraCharge)
			adminGroup.PUT("/currencies", adminWiring.UpdateCurrencyRates)
			adminGroup.GET("/pre-arrivals", adminWiring.ListPreArrivals)
			adminGroup.POST("/pre-arrivals", adminWiring.CreatePreArrival)
			adminGroup.GET("/vendors", adminWiring.ListVendors)
			adminGroup.POST("/vendors", adminWiring.CreateVendor)
			adminGroup.GET("/categories", adminWiring.ListCategories)
			adminGroup.POST("/categories", adminWiring.CreateCategory)
			adminGroup.DELETE("/categories/:id", adminWiring.DeleteCategory)
			adminGroup.GET("/exports", adminWiring.ListExports)
			adminGroup.GET("/exports/manifest", adminWiring.ExportRedboxManifestCSV)
			adminGroup.GET("/exports/:id", adminWiring.GetExportDetail)
			adminGroup.PUT("/exports/:id", adminWiring.UpdateExport)
			adminGroup.POST("/exports", adminWiring.CreateExport)
			adminGroup.POST("/exports/:id/departed", superOnly, adminWiring.MarkExportDeparted)
			adminGroup.GET("/pickups", adminWiring.ListPickups)
			adminGroup.GET("/pickups/:id", adminWiring.GetPickupDetail)
			adminGroup.POST("/pickups", adminWiring.CreatePickup)
			adminGroup.POST("/pickups/:id/quote", adminWiring.QuotePickup)
			adminGroup.POST("/pickups/:id/reject", adminWiring.RejectPickup)
			adminGroup.POST("/pickups/:id/complete", adminWiring.CompletePickup)
			adminGroup.GET("/reports/:type", adminOps.ExportReportCSV)

			adminGroup.GET("/users", adminUsers.ListStaff)
			adminGroup.POST("/users", superOnly, adminUsers.CreateStaff)
			adminGroup.GET("/settings", superOnly, adminOps.GetAdminSettings)
			adminGroup.POST("/settings", superOnly, adminOps.UpdateAdminSettings)
		}
	}

	return router
}

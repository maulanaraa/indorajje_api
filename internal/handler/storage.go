package handler

import (
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"indoraajje-api/internal/service"

	"github.com/gin-gonic/gin"
)

type StorageHandler struct {
	r2   *service.R2StorageService
	supa *service.SupabaseStorageService
}

func NewStorageHandler(r2 *service.R2StorageService, supa *service.SupabaseStorageService) *StorageHandler {
	return &StorageHandler{r2: r2, supa: supa}
}

func (h *StorageHandler) PresignUpload(c *gin.Context) {
	userID := c.GetString("userID")
	role := c.GetString("userRole")

	var req struct {
		Purpose     string `json:"purpose" binding:"required,oneof=INVOICE PAYMENT_PROOF PACKAGE_PHOTO"`
		FileName    string `json:"fileName" binding:"required,min=3,max=150"`
		ContentType string `json:"contentType" binding:"required"`
		SizeBytes   int64  `json:"sizeBytes" binding:"required,gt=0,lte=5242880"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid upload request (max 5 MB)"})
		return
	}

	ext := strings.ToLower(filepath.Ext(req.FileName))
	ct := strings.ToLower(strings.TrimSpace(req.ContentType))

	if req.Purpose == "INVOICE" || req.Purpose == "PAYMENT_PROOF" {
		if ext != ".pdf" || ct != "application/pdf" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "only PDF (.pdf / application/pdf) files are allowed"})
			return
		}
	} else {
		// PACKAGE_PHOTO is staff-only
		if role != "ADMIN" && role != "SUPER_ADMIN" {
			c.JSON(http.StatusForbidden, gin.H{"error": "only staff can upload package photos"})
			return
		}
		if (ext != ".jpg" && ext != ".jpeg" && ext != ".png") || (ct != "image/jpeg" && ct != "image/png") {
			c.JSON(http.StatusBadRequest, gin.H{"error": "package photos must be JPG or PNG"})
			return
		}
	}

	randSuffix, _ := randomHex(6)
	objectKey := fmt.Sprintf("%s/%s/%d-%s%s", strings.ToLower(req.Purpose), userID, time.Now().UTC().Unix(), randSuffix, ext)

	if h.supa != nil && h.supa.IsConfigured() {
		uploadURL, err := h.supa.PresignUploadURL(objectKey)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to generate supabase signed upload url"})
			return
		}
		c.JSON(http.StatusOK, gin.H{
			"objectKey": objectKey,
			"uploadUrl": uploadURL,
			"expiresIn": 7200,
		})
		return
	}

	if !h.r2.IsConfigured() {
		c.JSON(http.StatusOK, gin.H{
			"objectKey": objectKey,
			"uploadUrl": "",
			"mockMode":  true,
			"message":   "R2 not configured in local env; use objectKey directly for local testing",
		})
		return
	}

	uploadURL, err := h.r2.PresignURL(http.MethodPut, objectKey, 5*time.Minute)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to generate presigned upload url"})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"objectKey": objectKey,
		"uploadUrl": uploadURL,
		"expiresIn": 300,
	})
}

func (h *StorageHandler) PresignView(c *gin.Context) {
	userID := c.GetString("userID")
	role := c.GetString("userRole")
	objectKey := strings.TrimLeft(strings.TrimSpace(c.Query("key")), "/")
	if objectKey == "" || strings.Contains(objectKey, "..") {
		c.JSON(http.StatusBadRequest, gin.H{"error": "valid object key is required"})
		return
	}

	// Anti-IDOR: customers may only view objects under their own userID prefix
	if role == "CUSTOMER" && !strings.Contains(objectKey, "/"+userID+"/") {
		c.JSON(http.StatusForbidden, gin.H{"error": "forbidden"})
		return
	}

	if h.supa != nil && h.supa.IsConfigured() {
		viewURL, err := h.supa.PresignViewURL(objectKey, 5*time.Minute)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to generate supabase signed view url"})
			return
		}
		c.JSON(http.StatusOK, gin.H{"objectKey": objectKey, "viewUrl": viewURL, "expiresIn": 300})
		return
	}

	if !h.r2.IsConfigured() {
		c.JSON(http.StatusOK, gin.H{"objectKey": objectKey, "viewUrl": "", "mockMode": true})
		return
	}

	viewURL, err := h.r2.PresignURL(http.MethodGet, objectKey, 5*time.Minute)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to generate presigned view url"})
		return
	}

	c.JSON(http.StatusOK, gin.H{"objectKey": objectKey, "viewUrl": viewURL, "expiresIn": 300})
}

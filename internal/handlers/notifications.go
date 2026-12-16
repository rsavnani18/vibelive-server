package handlers

import (
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/rsavnani18/vibelive-server/internal/config"
	"github.com/rsavnani18/vibelive-server/internal/notifications"
)

type RegisterFCMTokenRequest struct {
	Token    string `json:"token"`
	Platform string `json:"platform"` // "android" | "web"
}

// POST /api/v1/notifications/token
func RegisterFCMToken(c *gin.Context) {
	if config.FirestoreClient == nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Firestore unavailable"})
		return
	}

	uid := strings.TrimSpace(c.GetString("uid"))
	if uid == "" {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Unauthorized"})
		return
	}

	var req RegisterFCMTokenRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid payload"})
		return
	}

	cleanToken := strings.TrimSpace(req.Token)
	if len(cleanToken) < 20 || len(cleanToken) > 4096 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid FCM token"})
		return
	}

	platform := strings.ToLower(strings.TrimSpace(req.Platform))
	if platform != "android" && platform != "web" {
		platform = "web"
	}

	docID := notifications.HashToken(cleanToken)
	_, err := config.FirestoreClient.Collection("users").
		Doc(uid).
		Collection("fcm_tokens").
		Doc(docID).
		Set(c.Request.Context(), map[string]interface{}{
			"token":     cleanToken,
			"platform":  platform,
			"updatedAt": time.Now(),
		})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to save device token"})
		return
	}

	c.JSON(http.StatusOK, gin.H{"ok": true})
}

// DELETE /api/v1/notifications/token
func UnregisterFCMToken(c *gin.Context) {
	if config.FirestoreClient == nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Firestore unavailable"})
		return
	}

	uid := strings.TrimSpace(c.GetString("uid"))
	if uid == "" {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Unauthorized"})
		return
	}

	var req RegisterFCMTokenRequest
	if err := c.ShouldBindJSON(&req); err != nil || strings.TrimSpace(req.Token) == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Token is required"})
		return
	}

	docID := notifications.HashToken(req.Token)
	_, _ = config.FirestoreClient.Collection("users").
		Doc(uid).
		Collection("fcm_tokens").
		Doc(docID).
		Delete(c.Request.Context())

	c.JSON(http.StatusOK, gin.H{"ok": true})
}

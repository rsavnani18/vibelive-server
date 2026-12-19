package handlers

import (
	"net/http"
	"strings"
	"time"

	"cloud.google.com/go/firestore"
	"github.com/gin-gonic/gin"
	"github.com/rsavnani18/vibelive-server/internal/config"
	"github.com/rsavnani18/vibelive-server/internal/notifications"
)

const (
	maxFCMTokensPerUser = 8
	fcmRegMaxPerMinute  = 15
)

var fcmRegRateTracker = make(map[string]ipRateEntry)

type RegisterFCMTokenRequest struct {
	Token    string `json:"token"`
	Platform string `json:"platform"` // "android" | "web"
}

// POST /api/v1/notifications/token (Protected - Active Non-Blocked Accounts Only, Max 8 Devices)
func RegisterFCMToken(c *gin.Context) {
	if config.FirestoreClient == nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Firestore unavailable"})
		return
	}

	_, user, ok := loadActiveUserForSettings(c)
	if !ok {
		return
	}

	ctx := c.Request.Context()
	now := time.Now().UTC()
	if !allowDistributedRateLimit(ctx, "fcm", user.UID, fcmRegMaxPerMinute, time.Minute, now, fcmRegRateTracker) {
		c.JSON(http.StatusTooManyRequests, gin.H{"error": "Too many notification token updates. Please try again shortly."})
		return
	}

	var req RegisterFCMTokenRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid payload"})
		return
	}

	cleanToken := strings.TrimSpace(req.Token)
	if len(cleanToken) < 20 || len(cleanToken) > 4096 || strings.ContainsAny(cleanToken, "\r\n") {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid FCM token"})
		return
	}

	platform := strings.ToLower(strings.TrimSpace(req.Platform))
	if platform != "android" && platform != "web" {
		platform = "web"
	}

	tokensCol := config.FirestoreClient.Collection("users").Doc(user.UID).Collection("fcm_tokens")
	docID := notifications.HashToken(cleanToken)

	if _, err := tokensCol.Doc(docID).Set(ctx, map[string]interface{}{
		"token":     cleanToken,
		"platform":  platform,
		"updatedAt": now,
	}); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to save device token"})
		return
	}

	// Prune oldest tokens beyond maxFCMTokensPerUser to prevent device token flooding
	if docs, err := tokensCol.OrderBy("updatedAt", firestore.Desc).Limit(maxFCMTokensPerUser + 20).Documents(ctx).GetAll(); err == nil && len(docs) > maxFCMTokensPerUser {
		for _, oldDoc := range docs[maxFCMTokensPerUser:] {
			if oldDoc.Ref.ID == docID {
				continue
			}
			_, _ = oldDoc.Ref.Delete(ctx)
		}
	}

	c.JSON(http.StatusOK, gin.H{"ok": true})
}

// DELETE /api/v1/notifications/token (Protected - Allows logout cleanup even if account is suspended)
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

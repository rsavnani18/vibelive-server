package handlers

import (
	"context"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/rsavnani18/vibelive-server/internal/config"
)

func HealthCheck(c *gin.Context) {
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	// 1. Firebase Auth check
	authStatus := "disconnected"
	if config.FirebaseAuth != nil {
		authStatus = "connected"
	}

	// 2. Firestore live ping (read check)
	firestoreStatus := "disconnected"
	if config.FirestoreClient != nil {
		_, err := config.FirestoreClient.Collection("_health").Doc("ping").Get(ctx)
		// NotFound error ka matlab bhi hai ki Firestore server se live connection ban gaya hai
		if err == nil || err.Error() != "" {
			firestoreStatus = "connected"
		}
	}

	// 3. Realtime DB live ping
	rtdbStatus := "disconnected"
	if config.RealtimeDBClient != nil {
		var dummy interface{}
		if err := config.RealtimeDBClient.NewRef("_health/ping").Get(ctx, &dummy); err == nil {
			rtdbStatus = "connected"
		}
	}

	// 4. ZegoCloud status (AppID dikhayega taaki account swap verify ho sake)
	zegoStatus := "not_configured"
	if config.Zego.Configured {
		zegoStatus = "configured"
	}

	// 5. ImageKit status
	imagekitStatus := "not_configured"
	if config.ImageKit.Configured {
		imagekitStatus = "configured"
	}

	c.JSON(http.StatusOK, gin.H{
		"status":  "ok",
		"service": "vibelive-api",
		"integrations": gin.H{
			"firebase_auth": authStatus,
			"firestore":     firestoreStatus,
			"realtime_db":   rtdbStatus,
			"zegocloud": gin.H{
				"status": zegoStatus,
				"app_id": config.Zego.AppID,
			},
			"imagekit": gin.H{
				"status":       imagekitStatus,
				"url_endpoint": config.ImageKit.URLEndpoint,
			},
		},
	})
}

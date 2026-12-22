package main

import (
	"log"
	"net/http"
	"os"
	"strings"

	"github.com/gin-contrib/cors"
	"github.com/gin-gonic/gin"
	"github.com/joho/godotenv"
	"github.com/rsavnani18/vibelive-server/internal/config"
	"github.com/rsavnani18/vibelive-server/internal/handlers"
	"github.com/rsavnani18/vibelive-server/internal/middleware"
)

const maxRequestBodyBytes = 1 << 20 // 1 MB cap for JSON API requests

func securityHeadersMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("X-Content-Type-Options", "nosniff")
		c.Header("X-Frame-Options", "DENY")
		c.Header("Referrer-Policy", "strict-origin-when-cross-origin")
		c.Next()
	}
}

func maxBodySizeMiddleware(limit int64) gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.Request.Body != nil {
			c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, limit)
		}
		c.Next()
	}
}

func main() {
	_ = godotenv.Load()

	// Initialize Firebase, ZegoCloud & ImageKit
	config.InitFirebase()
	config.InitZegoCloud()
	config.InitImageKit()

	r := gin.Default()
	r.Use(securityHeadersMiddleware())
	r.Use(maxBodySizeMiddleware(maxRequestBodyBytes))

	// Trusted proxy configuration to prevent spoofed X-Forwarded-For IP rate-limit bypass
	rawProxies := strings.TrimSpace(os.Getenv("TRUSTED_PROXIES"))
	if rawProxies == "" {
		if err := r.SetTrustedProxies(nil); err != nil {
			log.Fatalf("Failed to disable untrusted proxies: %v", err)
		}
	} else {
		var proxies []string
		for _, p := range strings.Split(rawProxies, ",") {
			if trimmed := strings.TrimSpace(p); trimmed != "" {
				proxies = append(proxies, trimmed)
			}
		}
		if err := r.SetTrustedProxies(proxies); err != nil {
			log.Fatalf("Invalid TRUSTED_PROXIES configuration: %v", err)
		}
	}

	trustedIPHeader := strings.TrimSpace(os.Getenv("TRUSTED_IP_HEADER"))
	if trustedIPHeader == "" && os.Getenv("VERCEL") == "1" {
		trustedIPHeader = "X-Real-IP"
	}
	if trustedIPHeader != "" {
		r.TrustedPlatform = trustedIPHeader
	}

	rawOrigins := os.Getenv("ALLOWED_ORIGINS")
	if rawOrigins == "" {
		rawOrigins = "http://localhost:5173,http://localhost:4173,http://localhost,https://localhost"
	}

	var allowedOrigins []string
	for _, o := range strings.Split(rawOrigins, ",") {
		if trimmed := strings.TrimSpace(o); trimmed != "" {
			allowedOrigins = append(allowedOrigins, trimmed)
		}
	}

	r.Use(cors.New(cors.Config{
		AllowOrigins:     allowedOrigins,
		AllowMethods:     []string{"GET", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"},
		AllowHeaders:     []string{"Origin", "Content-Type", "Authorization"},
		AllowCredentials: true,
	}))

	// Public Health Check
	r.GET("/health", handlers.HealthCheck)

	// Public Auth Routes (IP Rate-Limited)
	publicAuth := r.Group("/api/v1/auth")
	{
		publicAuth.POST("/mpin-login", handlers.MPINLogin)
	}

	// Protected API Routes (Requires Verified Firebase ID Token)
	api := r.Group("/api/v1")
	api.Use(middleware.FirebaseAuthMiddleware())
	{
		api.GET("/auth/session", handlers.VerifySession)
		api.POST("/auth/sync", handlers.SyncUser)
		api.POST("/user/complete-onboarding", handlers.CompleteOnboarding)
		api.POST("/user/update-user-location", handlers.UpdateLocation)
		api.POST("/user/location", handlers.UpdateLocation)

		// Profile Settings & Mandatory Email-OTP MPIN Security
		api.PATCH("/user/avatar", handlers.UpdateAvatar)
		api.PATCH("/user/username", handlers.UpdateUsername)
		api.PATCH("/user/bio", handlers.UpdateBio)
		api.POST("/user/mpin/request-otp", handlers.RequestMPINOTP)
		api.POST("/user/mpin/confirm", handlers.ConfirmMPINWithOTP)
		api.PATCH("/user/mpin/toggle", handlers.ToggleMPIN)
		api.GET("/user/levels", handlers.GetUserLevels)

		// User Search, Public Profile, Block/Report & Paginated Social Lists
		api.GET("/users/search", handlers.SearchUserByID)
		api.GET("/users/profile/:userId", handlers.GetPublicUserProfile)
		api.GET("/users/friends", handlers.GetFriendsList)
		api.GET("/users/following", handlers.GetFollowingList)
		api.GET("/users/followers", handlers.GetFollowersList)
		api.GET("/users/blocked", handlers.GetBlockedUsersList)
		api.POST("/users/:uid/follow", handlers.FollowUser)
		api.DELETE("/users/:uid/follow", handlers.UnfollowUser)
		api.POST("/users/:uid/block", handlers.BlockUser)
		api.DELETE("/users/:uid/block", handlers.UnblockUser)
		api.POST("/users/:uid/report", handlers.ReportUserSpam)

		// Diamonds Wallet, Universal Ledger & Beans Fixed-Card Exchange
		api.GET("/wallet/diamonds/ledger", handlers.GetDiamondsLedger)
		api.GET("/wallet/beans/ledger", handlers.GetBeansLedger)
		api.POST("/wallet/beans/exchange", handlers.ExchangeBeans)

		// Official Diamonds Seller Wallet (Strictly Seller-Only, Transfer-Only Balance)
		api.GET("/seller/ledger", handlers.GetSellerLedger)
		api.GET("/seller/search", handlers.SellerSearchUser)
		api.POST("/seller/transfer", handlers.SellerTransferDiamonds)

		// Party Rooms (Serverless-safe lifecycle, room-scoped Zego token, profile snapshot, nearby sorting)
		api.POST("/party/draft", handlers.SavePartyDraft)
		api.POST("/party/start", handlers.StartPartyRoom)
		api.POST("/party/token", handlers.GetPartyToken)
		api.POST("/party/end", handlers.EndPartyRoom)
		api.POST("/party/heartbeat", handlers.PartyHeartbeat)
		api.POST("/party/verify-or-close", handlers.VerifyOrClosePartyRoom)
		api.POST("/party/rotate-zego", handlers.RotatePartyZego)
		api.GET("/party/nearby", handlers.GetNearbyPartyRooms)

		// Party Gifts (Authoritative CDN Catalog & Atomic Multi-Recipient Sending)
		api.GET("/gifts/catalog", handlers.GetGiftCatalog)
		api.POST("/party/gift/send", handlers.SendPartyGift)

		// Games — Vibe Race (Serverless-safe Car Race + Reusable Bot Engine)
		api.GET("/games/car-race/state", handlers.GetCarRaceState)
		api.POST("/games/car-race/tick", handlers.TickCarRace)
		api.POST("/games/car-race/bet", handlers.PlaceCarRaceBet)
		api.GET("/games/car-race/history", handlers.GetCarRaceHistory)

		// Direct Messaging (Write-only on Go; reads & read-receipts happen directly via RTDB)
		api.POST("/messages/send", handlers.SendDirectMessage)

		// Push Notifications (Reusable FCM Device Token Registry)
		api.POST("/notifications/token", handlers.RegisterFCMToken)
		api.DELETE("/notifications/token", handlers.UnregisterFCMToken)

		// Media Integrations
		api.GET("/imagekit/auth", handlers.GetImageKitAuth)
	}

	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}

	log.Printf("Server starting on port %s...", port)
	if err := r.Run(":" + port); err != nil {
		log.Fatal(err)
	}
}

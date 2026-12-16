package handlers

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"encoding/hex"
	"fmt"
	"html"
	"math/big"
	"net/http"
	"net/smtp"
	"os"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"cloud.google.com/go/firestore"
	"github.com/gin-gonic/gin"
	"github.com/rsavnani18/vibelive-server/internal/config"
	"github.com/rsavnani18/vibelive-server/internal/levels"
	"github.com/rsavnani18/vibelive-server/internal/models"
	"golang.org/x/crypto/bcrypt"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const (
	avatarCooldown   = 24 * time.Hour
	bioCooldown      = 24 * time.Hour
	usernameCooldown = 7 * 24 * time.Hour
	otpTTL           = 5 * time.Minute
	otpResendWait    = 60 * time.Second
	otpMaxPerHour    = 5
)

var sixDigitRegex = regexp.MustCompile(`^\d{6}$`)

func checkCooldown(lastUpdated *time.Time, window time.Duration, now time.Time) (bool, time.Time, time.Duration) {
	if lastUpdated == nil || lastUpdated.IsZero() {
		return false, time.Time{}, 0
	}
	nextAllowed := lastUpdated.Add(window)
	if now.Before(nextAllowed) {
		return true, nextAllowed, nextAllowed.Sub(now)
	}
	return false, nextAllowed, 0
}

func getOTPSecretKey() []byte {
	if secret := strings.TrimSpace(os.Getenv("OTP_HMAC_SECRET")); secret != "" {
		return []byte(secret)
	}
	if config.Zego.ServerSecret != "" {
		return []byte(config.Zego.ServerSecret)
	}
	if config.ImageKit.PrivateKey != "" {
		return []byte(config.ImageKit.PrivateKey)
	}
	return []byte("vibelive-otp-fallback-key")
}

func hashOTP(uid, otp string) string {
	mac := hmac.New(sha256.New, getOTPSecretKey())
	mac.Write([]byte(uid + ":" + otp))
	return hex.EncodeToString(mac.Sum(nil))
}

func generateSixDigitOTP() (string, error) {
	n, err := rand.Int(rand.Reader, big.NewInt(1000000))
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%06d", n.Int64()), nil
}

func sendGmailOTP(toEmail, username, otp string) error {
	fromEmail := strings.TrimSpace(os.Getenv("SMTP_EMAIL"))
	appPassword := strings.ReplaceAll(strings.TrimSpace(os.Getenv("SMTP_APP_PASSWORD")), " ", "")

	if fromEmail == "" || appPassword == "" {
		return fmt.Errorf("email OTP service is not configured on server")
	}

	displayName := strings.TrimSpace(username)
	if displayName == "" {
		displayName = "VibeLive User"
	}
	safeDisplayName := html.EscapeString(displayName)

	subject := "VibeLive Security Verification Code"
	body := fmt.Sprintf(
		"From: VibeLive Security <%s>\r\n"+
			"To: %s\r\n"+
			"Subject: %s\r\n"+
			"MIME-Version: 1.0\r\n"+
			"Content-Type: text/html; charset=\"UTF-8\"\r\n\r\n"+
			"<div style=\"font-family:Inter,Arial,sans-serif;max-width:460px;margin:0 auto;padding:24px;background:#1a040e;color:#ffffff;border-radius:16px;border:1px solid #ff2e9340;\">"+
			"<h2 style=\"margin:0 0 8px;color:#ff4da6;font-size:20px;\">VibeLive Security Verification</h2>"+
			"<p style=\"margin:0 0 16px;color:#f5d0e6;font-size:14px;\">Hi %s, use the verification code below to set or update your 6-digit Security PIN (MPIN):</p>"+
			"<div style=\"background:#2d0717;border:1px solid #ff2e9366;border-radius:12px;padding:16px;text-align:center;font-size:28px;font-weight:800;letter-spacing:8px;color:#ffffff;\">%s</div>"+
			"<p style=\"margin:16px 0 0;color:#d8b4c8;font-size:12px;\">This code expires in <strong>5 minutes</strong>. Never share this code with anyone.</p>"+
			"</div>",
		fromEmail,
		toEmail,
		subject,
		safeDisplayName,
		otp,
	)

	smtpHost := "smtp.gmail.com"
	smtpPort := "587"

	conn, err := smtp.Dial(smtpHost + ":" + smtpPort)
	if err != nil {
		return err
	}
	defer conn.Close()

	tlsConfig := &tls.Config{
		ServerName: smtpHost,
		MinVersion: tls.VersionTLS12,
	}
	if err := conn.StartTLS(tlsConfig); err != nil {
		return err
	}

	auth := smtp.PlainAuth("", fromEmail, appPassword, smtpHost)
	if err := conn.Auth(auth); err != nil {
		return err
	}

	if err := conn.Mail(fromEmail); err != nil {
		return err
	}
	if err := conn.Rcpt(toEmail); err != nil {
		return err
	}

	writer, err := conn.Data()
	if err != nil {
		return err
	}
	if _, err := writer.Write([]byte(body)); err != nil {
		_ = writer.Close()
		return err
	}
	if err := writer.Close(); err != nil {
		return err
	}

	return conn.Quit()
}

func loadActiveUserForSettings(c *gin.Context) (*firestore.DocumentRef, *models.User, bool) {
	uid := c.GetString("uid")
	if uid == "" {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Unauthorized"})
		return nil, nil, false
	}

	docRef := config.FirestoreClient.Collection("users").Doc(uid)
	snap, err := docRef.Get(c.Request.Context())
	if err != nil {
		if status.Code(err) == codes.NotFound {
			c.JSON(http.StatusNotFound, gin.H{"error": "User not found"})
			return nil, nil, false
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Database error"})
		return nil, nil, false
	}

	var user models.User
	if err := snap.DataTo(&user); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to parse user profile"})
		return nil, nil, false
	}

	if user.IsBlocked || !user.IsActive {
		c.JSON(http.StatusForbidden, gin.H{
			"error":        suspendedSupportMessage,
			"code":         "ACCOUNT_SUSPENDED",
			"supportEmail": models.SupportEmail,
		})
		return nil, nil, false
	}

	return docRef, &user, true
}

// PATCH /api/v1/user/avatar (Protected - Max 1 change per 24 hours)
func UpdateAvatar(c *gin.Context) {
	docRef, user, ok := loadActiveUserForSettings(c)
	if !ok {
		return
	}

	var req struct {
		AvatarUrl string `json:"avatarUrl" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Avatar URL is required"})
		return
	}

	newAvatar := strings.TrimSpace(req.AvatarUrl)
	endpoint := strings.TrimRight(config.ImageKit.URLEndpoint, "/")
	if endpoint == "" || !strings.HasPrefix(newAvatar, endpoint+"/") {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid avatar media URL"})
		return
	}

	if newAvatar == user.AvatarUrl {
		c.JSON(http.StatusOK, gin.H{
			"avatarUrl":       user.AvatarUrl,
			"avatarUpdatedAt": user.AvatarUpdatedAt,
		})
		return
	}

	now := time.Now().UTC()
	if locked, nextAt, rem := checkCooldown(user.AvatarUpdatedAt, avatarCooldown, now); locked {
		c.JSON(http.StatusTooManyRequests, gin.H{
			"error":       fmt.Sprintf("You can change your avatar once every 24 hours. Try again in %s.", formatRemainingDuration(rem)),
			"nextAllowed": nextAt.Format(time.RFC3339),
		})
		return
	}

	if _, err := docRef.Update(c.Request.Context(), []firestore.Update{
		{Path: "avatarUrl", Value: newAvatar},
		{Path: "avatarUpdatedAt", Value: now},
		{Path: "updatedAt", Value: now},
	}); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to update avatar"})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"avatarUrl":       newAvatar,
		"avatarUpdatedAt": now,
	})
}

// PATCH /api/v1/user/username (Protected - Max 1 change per 7 days)
func UpdateUsername(c *gin.Context) {
	docRef, user, ok := loadActiveUserForSettings(c)
	if !ok {
		return
	}

	var req struct {
		Username string `json:"username" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Nick name is required"})
		return
	}

	cleaned := sanitizeDisplayText(req.Username)
	length := utf8.RuneCountInString(cleaned)
	if length < 2 || length > 20 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Nick name must be between 2 and 20 characters"})
		return
	}

	if cleaned == user.Username {
		c.JSON(http.StatusOK, gin.H{
			"username":          user.Username,
			"usernameUpdatedAt": user.UsernameUpdatedAt,
		})
		return
	}

	now := time.Now().UTC()
	if locked, nextAt, rem := checkCooldown(user.UsernameUpdatedAt, usernameCooldown, now); locked {
		c.JSON(http.StatusTooManyRequests, gin.H{
			"error":       fmt.Sprintf("You can change your nick name once a week. Try again in %s.", formatRemainingDuration(rem)),
			"nextAllowed": nextAt.Format(time.RFC3339),
		})
		return
	}

	if _, err := docRef.Update(c.Request.Context(), []firestore.Update{
		{Path: "username", Value: cleaned},
		{Path: "usernameUpdatedAt", Value: now},
		{Path: "updatedAt", Value: now},
	}); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to update nick name"})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"username":          cleaned,
		"usernameUpdatedAt": now,
	})
}

// PATCH /api/v1/user/bio (Protected - Max 1 change per 24 hours)
func UpdateBio(c *gin.Context) {
	docRef, user, ok := loadActiveUserForSettings(c)
	if !ok {
		return
	}

	var req struct {
		Bio string `json:"bio"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid self introduction payload"})
		return
	}

	cleaned := sanitizeDisplayText(req.Bio)
	if utf8.RuneCountInString(cleaned) > 150 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Self introduction cannot exceed 150 characters"})
		return
	}

	if cleaned == user.Bio {
		c.JSON(http.StatusOK, gin.H{
			"bio":          user.Bio,
			"bioUpdatedAt": user.BioUpdatedAt,
		})
		return
	}

	now := time.Now().UTC()
	if locked, nextAt, rem := checkCooldown(user.BioUpdatedAt, bioCooldown, now); locked {
		c.JSON(http.StatusTooManyRequests, gin.H{
			"error":       fmt.Sprintf("You can update your self introduction once every 24 hours. Try again in %s.", formatRemainingDuration(rem)),
			"nextAllowed": nextAt.Format(time.RFC3339),
		})
		return
	}

	if _, err := docRef.Update(c.Request.Context(), []firestore.Update{
		{Path: "bio", Value: cleaned},
		{Path: "bioUpdatedAt", Value: now},
		{Path: "updatedAt", Value: now},
	}); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to update self introduction"})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"bio":          cleaned,
		"bioUpdatedAt": now,
	})
}

// POST /api/v1/user/mpin/request-otp (Protected - Mandatory Email OTP for every MPIN set/change)
func RequestMPINOTP(c *gin.Context) {
	_, user, ok := loadActiveUserForSettings(c)
	if !ok {
		return
	}

	if strings.TrimSpace(user.Email) == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "No registered email found on your account"})
		return
	}

	now := time.Now().UTC()
	ctx := c.Request.Context()
	secretRef := config.FirestoreClient.Collection("user_secrets").Doc(user.UID)
	secretSnap, secretErr := secretRef.Get(ctx)
	var secret models.UserSecret
	if secretErr == nil && secretSnap.Exists() {
		_ = secretSnap.DataTo(&secret)
	}

	// Enforce 60s resend cooldown to prevent spam
	if secret.MPINOTPSentAt != nil && now.Sub(*secret.MPINOTPSentAt) < otpResendWait {
		waitSec := int((otpResendWait - now.Sub(*secret.MPINOTPSentAt)).Seconds()) + 1
		c.JSON(http.StatusTooManyRequests, gin.H{
			"error": fmt.Sprintf("Please wait %d seconds before requesting another OTP.", waitSec),
		})
		return
	}

	// Enforce max 5 OTP emails per hour per user
	windowStart := now
	hourlyCount := 0
	if secret.MPINOTPWindowStart != nil && now.Sub(*secret.MPINOTPWindowStart) < time.Hour {
		windowStart = *secret.MPINOTPWindowStart
		hourlyCount = secret.MPINOTPHourlyCount
	}
	if hourlyCount >= otpMaxPerHour {
		c.JSON(http.StatusTooManyRequests, gin.H{
			"error": "Hourly OTP limit reached. Please try again after 1 hour.",
		})
		return
	}

	otp, err := generateSixDigitOTP()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to generate verification code"})
		return
	}

	if err := sendGmailOTP(user.Email, user.Username, otp); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to send verification email. Please try again shortly."})
		return
	}

	expiresAt := now.Add(otpTTL)
	if _, err := secretRef.Set(ctx, map[string]interface{}{
		"mpinOtpHash":        hashOTP(user.UID, otp),
		"mpinOtpExpiresAt":   expiresAt,
		"mpinOtpAttempts":    0,
		"mpinOtpSentAt":      now,
		"mpinOtpWindowStart": windowStart,
		"mpinOtpHourlyCount": hourlyCount + 1,
		"updatedAt":          now,
	}, firestore.MergeAll); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to save verification state"})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"message":   "Verification code sent to your email",
		"expiresIn": 300,
	})
}

// POST /api/v1/user/mpin/confirm (Protected - Verifies mandatory Email OTP & sets new 6-digit MPIN)
func ConfirmMPINWithOTP(c *gin.Context) {
	docRef, user, ok := loadActiveUserForSettings(c)
	if !ok {
		return
	}

	var req struct {
		OTP  string `json:"otp" binding:"required"`
		MPIN string `json:"mpin" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "6-digit OTP and new 6-digit MPIN are required"})
		return
	}

	otp := strings.TrimSpace(req.OTP)
	mpin := strings.TrimSpace(req.MPIN)

	if !sixDigitRegex.MatchString(otp) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "OTP must be 6 numeric digits"})
		return
	}
	if !sixDigitRegex.MatchString(mpin) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "New MPIN must be 6 numeric digits"})
		return
	}

	now := time.Now().UTC()
	ctx := c.Request.Context()
	secretRef := config.FirestoreClient.Collection("user_secrets").Doc(user.UID)
	secretSnap, err := secretRef.Get(ctx)
	if err != nil || !secretSnap.Exists() {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Please request an email verification code first"})
		return
	}

	var secret models.UserSecret
	if err := secretSnap.DataTo(&secret); err != nil || secret.MPINOTPHash == "" || secret.MPINOTPExpiresAt == nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Please request an email verification code first"})
		return
	}

	if now.After(*secret.MPINOTPExpiresAt) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Verification code has expired. Please request a new one."})
		return
	}

	if secret.MPINOTPAttempts >= 5 {
		_, _ = secretRef.Set(ctx, map[string]interface{}{
			"mpinOtpHash":      firestore.Delete,
			"mpinOtpExpiresAt": firestore.Delete,
			"mpinOtpAttempts":  0,
			"updatedAt":        now,
		}, firestore.MergeAll)
		c.JSON(http.StatusTooManyRequests, gin.H{"error": "Too many wrong OTP attempts. Please request a new code."})
		return
	}

	expectedHash := hashOTP(user.UID, otp)
	if subtle.ConstantTimeCompare([]byte(expectedHash), []byte(secret.MPINOTPHash)) != 1 {
		_, _ = secretRef.Set(ctx, map[string]interface{}{
			"mpinOtpAttempts": secret.MPINOTPAttempts + 1,
			"updatedAt":       now,
		}, firestore.MergeAll)
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Incorrect verification code"})
		return
	}

	hashedPIN, err := bcrypt.GenerateFromPassword([]byte(mpin), bcrypt.DefaultCost)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to secure MPIN"})
		return
	}

	// Save new MPIN hash, invalidate single-use OTP, and reset login lockout counters
	if _, err := secretRef.Set(ctx, map[string]interface{}{
		"mpinHash":           string(hashedPIN),
		"failedMpinAttempts": 0,
		"mpinLockStage":      0,
		"mpinLockedUntil":    firestore.Delete,
		"mpinOtpHash":        firestore.Delete,
		"mpinOtpExpiresAt":   firestore.Delete,
		"mpinOtpAttempts":    0,
		"updatedAt":          now,
	}, firestore.MergeAll); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to store MPIN"})
		return
	}

	if _, err := docRef.Update(ctx, []firestore.Update{
		{Path: "hasMpin", Value: true},
		{Path: "mpinEnabled", Value: true},
		{Path: "mpinUpdatedAt", Value: now},
		{Path: "mpinHash", Value: firestore.Delete},
		{Path: "updatedAt", Value: now},
	}); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to activate MPIN"})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"message":       "Security PIN updated successfully",
		"hasMpin":       true,
		"mpinEnabled":   true,
		"mpinUpdatedAt": now,
	})
}

// PATCH /api/v1/user/mpin/toggle (Protected - Enable or Disable MPIN login)
func ToggleMPIN(c *gin.Context) {
	docRef, user, ok := loadActiveUserForSettings(c)
	if !ok {
		return
	}

	var req struct {
		Enabled bool `json:"enabled"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid toggle payload"})
		return
	}

	if req.Enabled && !user.HasMPIN {
		c.JSON(http.StatusBadRequest, gin.H{
			"error": "Please set your 6-digit MPIN first before enabling it.",
			"code":  "MPIN_NOT_SET",
		})
		return
	}

	now := time.Now().UTC()
	if _, err := docRef.Update(c.Request.Context(), []firestore.Update{
		{Path: "mpinEnabled", Value: req.Enabled},
		{Path: "updatedAt", Value: now},
	}); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to update MPIN toggle"})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"mpinEnabled": req.Enabled,
	})
}

// GET /api/v1/user/levels (Protected - Authoritative 55-level progress & backend-driven badge styles)
func GetUserLevels(c *gin.Context) {
	_, user, ok := loadActiveUserForSettings(c)
	if !ok {
		return
	}

	rich := levels.BuildProgress("rich", user.TotalSentCoins)
	charm := levels.BuildProgress("charm", user.TotalReceivedCoins)

	c.JSON(http.StatusOK, gin.H{
		"rich":  rich,
		"charm": charm,
	})
}

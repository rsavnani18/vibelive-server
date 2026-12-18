package handlers

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"encoding/hex"
	"fmt"
	"html"
	"log"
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

type otpRequestOutcome int

const (
	otpReqNone otpRequestOutcome = iota
	otpReqResendWait
	otpReqHourlyLimit
	otpReqReserved
)

type otpConfirmOutcome int

const (
	otpConfirmNone otpConfirmOutcome = iota
	otpConfirmMissing
	otpConfirmExpired
	otpConfirmTooMany
	otpConfirmWrong
	otpConfirmSuccess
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

func getOTPSecretKey() ([]byte, error) {
	secret := strings.TrimSpace(os.Getenv("OTP_HMAC_SECRET"))
	if len(secret) < 32 {
		return nil, fmt.Errorf("OTP_HMAC_SECRET must be set and at least 32 characters")
	}
	return []byte(secret), nil
}

func hashOTPWithKey(key []byte, uid, otp string) string {
	mac := hmac.New(sha256.New, key)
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

func isSMTPConfigured() bool {
	fromEmail := strings.TrimSpace(os.Getenv("SMTP_EMAIL"))
	appPassword := strings.ReplaceAll(strings.TrimSpace(os.Getenv("SMTP_APP_PASSWORD")), " ", "")
	return fromEmail != "" && appPassword != "" && !strings.ContainsAny(fromEmail, "\r\n")
}

func sendGmailOTP(toEmail, username, otp string) error {
	fromEmail := strings.TrimSpace(os.Getenv("SMTP_EMAIL"))
	toEmail = strings.TrimSpace(toEmail)
	appPassword := strings.ReplaceAll(strings.TrimSpace(os.Getenv("SMTP_APP_PASSWORD")), " ", "")

	if fromEmail == "" || appPassword == "" {
		return fmt.Errorf("email OTP service is not configured on server")
	}
	if strings.ContainsAny(fromEmail, "\r\n") || strings.ContainsAny(toEmail, "\r\n") {
		return fmt.Errorf("invalid email header characters")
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

	toEmail := strings.TrimSpace(user.Email)
	if toEmail == "" || strings.ContainsAny(toEmail, "\r\n") {
		c.JSON(http.StatusBadRequest, gin.H{"error": "No valid registered email found on your account"})
		return
	}

	otpKey, err := getOTPSecretKey()
	if err != nil {
		log.Printf("RequestMPINOTP config error: %v\n", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Verification service is temporarily unavailable."})
		return
	}

	if !isSMTPConfigured() {
		log.Println("RequestMPINOTP error: SMTP_EMAIL or SMTP_APP_PASSWORD missing/invalid")
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Verification email service is temporarily unavailable."})
		return
	}

	otp, err := generateSixDigitOTP()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to generate verification code"})
		return
	}
	otpHash := hashOTPWithKey(otpKey, user.UID, otp)

	now := time.Now().UTC()
	expiresAt := now.Add(otpTTL)
	ctx := c.Request.Context()
	secretRef := config.FirestoreClient.Collection("user_secrets").Doc(user.UID)

	var (
		outcome         otpRequestOutcome
		waitSeconds     int
		prevSentAt      *time.Time
		prevWindowStart *time.Time
		prevHourlyCount int
	)

	txErr := config.FirestoreClient.RunTransaction(ctx, func(ctx context.Context, tx *firestore.Transaction) error {
		outcome = otpReqNone
		waitSeconds = 0
		prevSentAt = nil
		prevWindowStart = nil
		prevHourlyCount = 0

		secretSnap, err := tx.Get(secretRef)
		secretExists := true
		var secret models.UserSecret
		if err != nil {
			if status.Code(err) == codes.NotFound {
				secretExists = false
			} else {
				return err
			}
		} else if secretSnap.Exists() {
			_ = secretSnap.DataTo(&secret)
		} else {
			secretExists = false
		}

		// Enforce 60s resend cooldown atomically before sending email
		if secret.MPINOTPSentAt != nil && now.Sub(*secret.MPINOTPSentAt) < otpResendWait {
			waitSeconds = int((otpResendWait - now.Sub(*secret.MPINOTPSentAt)).Seconds()) + 1
			outcome = otpReqResendWait
			return nil
		}

		// Enforce max 5 OTP emails per hour per user atomically
		windowStart := now
		hourlyCount := 0
		if secret.MPINOTPWindowStart != nil && now.Sub(*secret.MPINOTPWindowStart) < time.Hour {
			windowStart = *secret.MPINOTPWindowStart
			hourlyCount = secret.MPINOTPHourlyCount
		}
		if hourlyCount >= otpMaxPerHour {
			outcome = otpReqHourlyLimit
			return nil
		}

		prevSentAt = secret.MPINOTPSentAt
		prevWindowStart = secret.MPINOTPWindowStart
		prevHourlyCount = secret.MPINOTPHourlyCount

		if secretExists {
			if err := tx.Update(secretRef, []firestore.Update{
				{Path: "mpinOtpHash", Value: otpHash},
				{Path: "mpinOtpExpiresAt", Value: expiresAt},
				{Path: "mpinOtpAttempts", Value: 0},
				{Path: "mpinOtpSentAt", Value: now},
				{Path: "mpinOtpWindowStart", Value: windowStart},
				{Path: "mpinOtpHourlyCount", Value: hourlyCount + 1},
				{Path: "updatedAt", Value: now},
			}); err != nil {
				return err
			}
		} else {
			if err := tx.Set(secretRef, map[string]interface{}{
				"mpinOtpHash":        otpHash,
				"mpinOtpExpiresAt":   expiresAt,
				"mpinOtpAttempts":    0,
				"mpinOtpSentAt":      now,
				"mpinOtpWindowStart": windowStart,
				"mpinOtpHourlyCount": hourlyCount + 1,
				"updatedAt":          now,
			}); err != nil {
				return err
			}
		}

		outcome = otpReqReserved
		return nil
	})
	if txErr != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to save verification state"})
		return
	}

	switch outcome {
	case otpReqResendWait:
		c.JSON(http.StatusTooManyRequests, gin.H{
			"error": fmt.Sprintf("Please wait %d seconds before requesting another OTP.", waitSeconds),
		})
		return
	case otpReqHourlyLimit:
		c.JSON(http.StatusTooManyRequests, gin.H{
			"error": "Hourly OTP limit reached. Please try again after 1 hour.",
		})
		return
	case otpReqReserved:
		// Proceed to send email outside transaction
	default:
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Unable to process OTP request"})
		return
	}

	if err := sendGmailOTP(toEmail, user.Username, otp); err != nil {
		log.Printf("sendGmailOTP error for uid=%s: %v\n", user.UID, err)
		// Best-effort rollback only if no newer OTP request overwrote this slot
		_ = config.FirestoreClient.RunTransaction(ctx, func(ctx context.Context, tx *firestore.Transaction) error {
			curSnap, err := tx.Get(secretRef)
			if err != nil || !curSnap.Exists() {
				return nil
			}
			var cur models.UserSecret
			if err := curSnap.DataTo(&cur); err != nil || cur.MPINOTPHash != otpHash {
				return nil
			}
			rollback := []firestore.Update{
				{Path: "mpinOtpHash", Value: firestore.Delete},
				{Path: "mpinOtpExpiresAt", Value: firestore.Delete},
				{Path: "mpinOtpAttempts", Value: 0},
				{Path: "mpinOtpHourlyCount", Value: prevHourlyCount},
				{Path: "updatedAt", Value: time.Now().UTC()},
			}
			if prevSentAt != nil {
				rollback = append(rollback, firestore.Update{Path: "mpinOtpSentAt", Value: *prevSentAt})
			} else {
				rollback = append(rollback, firestore.Update{Path: "mpinOtpSentAt", Value: firestore.Delete})
			}
			if prevWindowStart != nil {
				rollback = append(rollback, firestore.Update{Path: "mpinOtpWindowStart", Value: *prevWindowStart})
			} else {
				rollback = append(rollback, firestore.Update{Path: "mpinOtpWindowStart", Value: firestore.Delete})
			}
			return tx.Update(secretRef, rollback)
		})
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to send verification email. Please try again shortly."})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"message":   "Verification code sent to your email",
		"expiresIn": 300,
	})
}

// POST /api/v1/user/mpin/confirm (Protected - Atomically verifies Email OTP & sets new 6-digit MPIN)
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

	otpKey, err := getOTPSecretKey()
	if err != nil {
		log.Printf("ConfirmMPINWithOTP config error: %v\n", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Verification service is temporarily unavailable."})
		return
	}
	expectedHash := hashOTPWithKey(otpKey, user.UID, otp)

	now := time.Now().UTC()
	ctx := c.Request.Context()
	secretRef := config.FirestoreClient.Collection("user_secrets").Doc(user.UID)

	var outcome otpConfirmOutcome

	txErr := config.FirestoreClient.RunTransaction(ctx, func(ctx context.Context, tx *firestore.Transaction) error {
		outcome = otpConfirmNone

		secretSnap, err := tx.Get(secretRef)
		if err != nil {
			if status.Code(err) == codes.NotFound {
				outcome = otpConfirmMissing
				return nil
			}
			return err
		}
		if !secretSnap.Exists() {
			outcome = otpConfirmMissing
			return nil
		}

		var secret models.UserSecret
		if err := secretSnap.DataTo(&secret); err != nil || secret.MPINOTPHash == "" || secret.MPINOTPExpiresAt == nil {
			outcome = otpConfirmMissing
			return nil
		}

		if now.After(*secret.MPINOTPExpiresAt) {
			if err := tx.Update(secretRef, []firestore.Update{
				{Path: "mpinOtpHash", Value: firestore.Delete},
				{Path: "mpinOtpExpiresAt", Value: firestore.Delete},
				{Path: "mpinOtpAttempts", Value: 0},
				{Path: "updatedAt", Value: now},
			}); err != nil {
				return err
			}
			outcome = otpConfirmExpired
			return nil
		}

		if secret.MPINOTPAttempts >= 5 {
			if err := tx.Update(secretRef, []firestore.Update{
				{Path: "mpinOtpHash", Value: firestore.Delete},
				{Path: "mpinOtpExpiresAt", Value: firestore.Delete},
				{Path: "mpinOtpAttempts", Value: 0},
				{Path: "updatedAt", Value: now},
			}); err != nil {
				return err
			}
			outcome = otpConfirmTooMany
			return nil
		}

		if subtle.ConstantTimeCompare([]byte(expectedHash), []byte(secret.MPINOTPHash)) != 1 {
			nextAttempts := secret.MPINOTPAttempts + 1
			if nextAttempts >= 5 {
				if err := tx.Update(secretRef, []firestore.Update{
					{Path: "mpinOtpHash", Value: firestore.Delete},
					{Path: "mpinOtpExpiresAt", Value: firestore.Delete},
					{Path: "mpinOtpAttempts", Value: 0},
					{Path: "updatedAt", Value: now},
				}); err != nil {
					return err
				}
				outcome = otpConfirmTooMany
			} else {
				if err := tx.Update(secretRef, []firestore.Update{
					{Path: "mpinOtpAttempts", Value: nextAttempts},
					{Path: "updatedAt", Value: now},
				}); err != nil {
					return err
				}
				outcome = otpConfirmWrong
			}
			// Return nil so Firestore commits attempt increment / invalidation
			return nil
		}

		hashedPIN, err := bcrypt.GenerateFromPassword([]byte(mpin), bcrypt.DefaultCost)
		if err != nil {
			return err
		}

		// Atomically save new MPIN hash, invalidate single-use OTP, and reset all lockout counters
		if err := tx.Update(secretRef, []firestore.Update{
			{Path: "mpinHash", Value: string(hashedPIN)},
			{Path: "failedMpinAttempts", Value: 0},
			{Path: "mpinLockStage", Value: 0},
			{Path: "mpinLockedUntil", Value: firestore.Delete},
			{Path: "mpinLastFailedAt", Value: firestore.Delete},
			{Path: "mpinIpFailures", Value: firestore.Delete},
			{Path: "mpinOtpHash", Value: firestore.Delete},
			{Path: "mpinOtpExpiresAt", Value: firestore.Delete},
			{Path: "mpinOtpAttempts", Value: 0},
			{Path: "updatedAt", Value: now},
		}); err != nil {
			return err
		}

		if err := tx.Update(docRef, []firestore.Update{
			{Path: "hasMpin", Value: true},
			{Path: "mpinEnabled", Value: true},
			{Path: "mpinUpdatedAt", Value: now},
			{Path: "mpinHash", Value: firestore.Delete},
			{Path: "updatedAt", Value: now},
		}); err != nil {
			return err
		}

		outcome = otpConfirmSuccess
		return nil
	})
	if txErr != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to store MPIN"})
		return
	}

	switch outcome {
	case otpConfirmMissing:
		c.JSON(http.StatusBadRequest, gin.H{"error": "Please request an email verification code first"})
		return
	case otpConfirmExpired:
		c.JSON(http.StatusBadRequest, gin.H{"error": "Verification code has expired. Please request a new one."})
		return
	case otpConfirmTooMany:
		c.JSON(http.StatusTooManyRequests, gin.H{"error": "Too many wrong OTP attempts. Please request a new code."})
		return
	case otpConfirmWrong:
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Incorrect verification code"})
		return
	case otpConfirmSuccess:
		c.JSON(http.StatusOK, gin.H{
			"message":       "Security PIN updated successfully",
			"hasMpin":       true,
			"mpinEnabled":   true,
			"mpinUpdatedAt": now,
		})
		return
	default:
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to verify OTP"})
		return
	}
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

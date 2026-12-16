package handlers

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"cloud.google.com/go/firestore"
	"github.com/gin-gonic/gin"
	"github.com/rsavnani18/vibelive-server/internal/config"
	"github.com/rsavnani18/vibelive-server/internal/levels"
	"github.com/rsavnani18/vibelive-server/internal/models"
	"golang.org/x/crypto/bcrypt"
	"google.golang.org/api/iterator"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type ipRateEntry struct {
	count       int
	windowStart time.Time
}

var (
	mpinIPMu      sync.Mutex
	mpinIPTracker = make(map[string]ipRateEntry)
)

func allowMPINLoginIP(ip string, now time.Time) bool {
	if ip == "" {
		return true
	}
	mpinIPMu.Lock()
	defer mpinIPMu.Unlock()

	if len(mpinIPTracker) > 5000 {
		for k, v := range mpinIPTracker {
			if now.Sub(v.windowStart) > 2*time.Minute {
				delete(mpinIPTracker, k)
			}
		}
	}

	entry, exists := mpinIPTracker[ip]
	if !exists || now.Sub(entry.windowStart) >= time.Minute {
		mpinIPTracker[ip] = ipRateEntry{count: 1, windowStart: now}
		return true
	}
	if entry.count >= 15 {
		return false
	}
	entry.count++
	mpinIPTracker[ip] = entry
	return true
}

func generateUniqueUserID(ctx context.Context) (string, error) {
	for i := 0; i < 10; i++ {
		n, err := rand.Int(rand.Reader, big.NewInt(900000000))
		if err != nil {
			return "", err
		}
		candidate := fmt.Sprintf("%09d", n.Int64()+100000000)

		iter := config.FirestoreClient.Collection("users").Where("userId", "==", candidate).Limit(1).Documents(ctx)
		_, err = iter.Next()
		if err == iterator.Done {
			return candidate, nil
		}
		if err != nil {
			return "", err
		}
	}
	return "", fmt.Errorf("failed to generate unique 9-digit userId")
}

func reverseGeocode(ctx context.Context, lat, lng float64) (string, string) {
	reqCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	url := fmt.Sprintf(
		"https://nominatim.openstreetmap.org/reverse?format=json&lat=%f&lon=%f&zoom=10&addressdetails=1",
		lat,
		lng,
	)
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, url, nil)
	if err != nil {
		return "", ""
	}
	req.Header.Set("User-Agent", "VibeLiveApp/1.0 (codevix26@gmail.com)")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", ""
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", ""
	}

	var geo struct {
		Address struct {
			City          string `json:"city"`
			Town          string `json:"town"`
			Village       string `json:"village"`
			StateDistrict string `json:"state_district"`
			State         string `json:"state"`
			Country       string `json:"country"`
		} `json:"address"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&geo); err != nil {
		return "", ""
	}

	city := geo.Address.City
	if city == "" {
		city = geo.Address.Town
	}
	if city == "" {
		city = geo.Address.Village
	}
	if city == "" {
		city = geo.Address.StateDistrict
	}
	if city == "" {
		city = geo.Address.State
	}

	return city, geo.Address.Country
}

// GET /api/v1/auth/session (Protected)
func VerifySession(c *gin.Context) {
	uid := c.GetString("uid")
	if uid == "" {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Unauthorized"})
		return
	}

	ctx := c.Request.Context()
	docSnap, err := config.FirestoreClient.Collection("users").Doc(uid).Get(ctx)
	if err != nil {
		if status.Code(err) == codes.NotFound {
			c.JSON(http.StatusUnauthorized, gin.H{"error": "Account not initialized"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to verify session"})
		return
	}

	var user models.User
	if err := docSnap.DataTo(&user); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to parse account status"})
		return
	}

	if user.IsBlocked || !user.IsActive {
		c.JSON(http.StatusForbidden, gin.H{
			"error":        suspendedSupportMessage,
			"code":         "ACCOUNT_SUSPENDED",
			"supportEmail": models.SupportEmail,
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"verified":          true,
		"uid":               user.UID,
		"isProfileComplete": user.IsProfileComplete,
		"richBadge":         levels.GetRichBadgeStyle(user.RichLevel),
		"charmBadge":        levels.GetCharmBadgeStyle(user.CharmLevel),
	})
}

// POST /api/v1/auth/sync (Protected)
func SyncUser(c *gin.Context) {
	uid := c.GetString("uid")
	if uid == "" {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Unauthorized"})
		return
	}

	ctx := c.Request.Context()
	docRef := config.FirestoreClient.Collection("users").Doc(uid)
	docSnap, err := docRef.Get(ctx)

	now := time.Now().UTC()

	// Existing User
	if err == nil && docSnap.Exists() {
		var user models.User
		if err := docSnap.DataTo(&user); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to parse user data"})
			return
		}

		if user.IsBlocked || !user.IsActive {
			c.JSON(http.StatusForbidden, gin.H{
				"error":        suspendedSupportMessage,
				"code":         "ACCOUNT_SUSPENDED",
				"supportEmail": models.SupportEmail,
			})
			return
		}

		rawData := docSnap.Data()
		updates := []firestore.Update{
			{Path: "lastSeen", Value: now},
		}

		if _, exists := rawData["isBlocked"]; !exists {
			updates = append(updates, firestore.Update{Path: "isBlocked", Value: false})
			user.IsBlocked = false
		}
		if _, exists := rawData["friendsCount"]; !exists {
			updates = append(updates, firestore.Update{Path: "friendsCount", Value: int64(0)})
			user.FriendsCount = 0
		}
		if _, exists := rawData["mpinEnabled"]; !exists {
			defaultEnabled := user.HasMPIN
			updates = append(updates, firestore.Update{Path: "mpinEnabled", Value: defaultEnabled})
			user.MPINEnabled = defaultEnabled
		}
		if legacyHash, exists := rawData["mpinHash"]; exists {
			if hashStr, ok := legacyHash.(string); ok && hashStr != "" {
				_, _ = config.FirestoreClient.Collection("user_secrets").Doc(uid).Set(ctx, map[string]interface{}{
					"mpinHash":  hashStr,
					"updatedAt": now,
				}, firestore.MergeAll)
			}
			updates = append(updates, firestore.Update{Path: "mpinHash", Value: firestore.Delete})
		}

		_, _ = docRef.Update(ctx, updates)
		user.LastSeen = now

		c.JSON(http.StatusOK, gin.H{
			"isNewUser": false,
			"user":      user,
		})
		return
	}

	if status.Code(err) != codes.NotFound {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Database error"})
		return
	}

	// New User
	authRecord, err := config.FirebaseAuth.GetUser(ctx, uid)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch Firebase auth record"})
		return
	}

	uniqueID, err := generateUniqueUserID(ctx)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to generate user ID"})
		return
	}

	newUser := models.User{
		UID:                uid,
		UserID:             uniqueID,
		Username:           sanitizeDisplayText(authRecord.DisplayName),
		Email:              authRecord.Email,
		Role:               "user",
		HasMPIN:            false,
		MPINEnabled:        false,
		IsProfileComplete:  false,
		IsBlocked:          false,
		Gender:             "",
		BirthYear:          0,
		AvatarUrl:          "",
		Bio:                "",
		WalletBalance:      0,
		EarningsBalance:    0,
		TotalSentCoins:     0,
		RichLevel:          0,
		TotalReceivedCoins: 0,
		CharmLevel:         0,
		Lat:                0,
		Lng:                0,
		City:               "",
		Country:            "",
		FriendsCount:       0,
		FollowerCount:      0,
		FollowingCount:     0,
		IsActive:           true,
		CreatedAt:          now,
		UpdatedAt:          now,
		LastSeen:           now,
	}

	if _, err := docRef.Set(ctx, newUser); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to create user profile"})
		return
	}

	c.JSON(http.StatusCreated, gin.H{
		"isNewUser": true,
		"user":      newUser,
	})
}

// POST /api/v1/auth/mpin-login (Public - IP Rate-Limited + Per-Account Lockout)
func MPINLogin(c *gin.Context) {
	now := time.Now().UTC()
	if !allowMPINLoginIP(c.ClientIP(), now) {
		c.JSON(http.StatusTooManyRequests, gin.H{
			"error": "Too many login attempts from your network. Please wait a minute and try again.",
		})
		return
	}

	var req struct {
		UserID string `json:"userId" binding:"required"`
		MPIN   string `json:"mpin" binding:"required"`
	}

	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "User ID and MPIN are required"})
		return
	}

	userID := strings.TrimSpace(req.UserID)
	mpin := strings.TrimSpace(req.MPIN)

	if !nineDigitUserIDRegex.MatchString(userID) || !sixDigitRegex.MatchString(mpin) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid User ID or MPIN format"})
		return
	}

	ctx := c.Request.Context()
	iter := config.FirestoreClient.Collection("users").Where("userId", "==", userID).Limit(1).Documents(ctx)
	docSnap, err := iter.Next()
	if err == iterator.Done {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Invalid User ID or MPIN"})
		return
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Database error"})
		return
	}

	var user models.User
	if err := docSnap.DataTo(&user); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to read user"})
		return
	}

	if user.IsBlocked || !user.IsActive {
		c.JSON(http.StatusForbidden, gin.H{
			"error":        suspendedSupportMessage,
			"code":         "ACCOUNT_SUSPENDED",
			"supportEmail": models.SupportEmail,
		})
		return
	}

	rawUser := docSnap.Data()
	mpinEnabled := user.MPINEnabled
	if _, hasFlag := rawUser["mpinEnabled"]; !hasFlag && user.HasMPIN {
		mpinEnabled = true
	}

	if !user.HasMPIN {
		c.JSON(http.StatusForbidden, gin.H{
			"error": "MPIN is not set for this account. Please sign in with Google first and set your MPIN in Profile Settings.",
			"code":  "MPIN_NOT_SET",
		})
		return
	}

	if !mpinEnabled {
		c.JSON(http.StatusForbidden, gin.H{
			"error": "MPIN login is disabled for this account. Please sign in with Google or enable MPIN in Profile Settings.",
			"code":  "MPIN_DISABLED",
		})
		return
	}

	secretRef := config.FirestoreClient.Collection("user_secrets").Doc(user.UID)
	secretSnap, secretErr := secretRef.Get(ctx)
	var secret models.UserSecret
	if secretErr == nil && secretSnap.Exists() {
		_ = secretSnap.DataTo(&secret)
	}

	if secret.MPINLockedUntil != nil && now.Before(*secret.MPINLockedUntil) {
		remaining := formatRemainingDuration(secret.MPINLockedUntil.Sub(now))
		c.JSON(http.StatusTooManyRequests, gin.H{
			"error": fmt.Sprintf(
				"MPIN login is temporarily blocked due to incorrect attempts. Try again in %s, or sign in with Google.",
				remaining,
			),
			"code":        "MPIN_LOCKED",
			"lockedUntil": secret.MPINLockedUntil.Format(time.RFC3339),
		})
		return
	}

	storedHash := secret.MPINHash
	if storedHash == "" {
		storedHash = user.MPINHash
	}
	if storedHash == "" {
		c.JSON(http.StatusForbidden, gin.H{
			"error": "MPIN is not set for this account. Please sign in with Google first.",
			"code":  "MPIN_NOT_SET",
		})
		return
	}

	if err := bcrypt.CompareHashAndPassword([]byte(storedHash), []byte(mpin)); err != nil {
		attempts := secret.FailedMPINAttempts + 1
		stage := secret.MPINLockStage
		var lockedUntil *time.Time
		var errMsg string

		if stage == 0 {
			if attempts >= 3 {
				t := now.Add(30 * time.Minute)
				lockedUntil = &t
				stage = 1
				errMsg = "3 incorrect MPIN attempts. MPIN login is blocked for 30 minutes. You can still sign in with Google."
			} else {
				left := 3 - attempts
				errMsg = fmt.Sprintf("Incorrect MPIN. %d attempt(s) left before a 30-minute MPIN lock.", left)
			}
		} else {
			postInitial := attempts - 3
			if postInitial > 0 && postInitial%2 == 0 {
				t := now.Add(12 * time.Hour)
				lockedUntil = &t
				stage = 2
				errMsg = "MPIN login is blocked for 12 hours due to repeated incorrect attempts. You can still sign in with Google."
			} else {
				errMsg = "Incorrect MPIN. 1 attempt left before a 12-hour MPIN lock."
			}
		}

		secretUpdate := map[string]interface{}{
			"failedMpinAttempts": attempts,
			"mpinLockStage":      stage,
			"updatedAt":          now,
		}
		if lockedUntil != nil {
			secretUpdate["mpinLockedUntil"] = *lockedUntil
		} else {
			secretUpdate["mpinLockedUntil"] = firestore.Delete
		}
		_, _ = secretRef.Set(ctx, secretUpdate, firestore.MergeAll)

		statusCode := http.StatusUnauthorized
		if lockedUntil != nil {
			statusCode = http.StatusTooManyRequests
		}
		c.JSON(statusCode, gin.H{"error": errMsg})
		return
	}

	if secret.FailedMPINAttempts > 0 || secret.MPINLockStage > 0 || secret.MPINLockedUntil != nil {
		_, _ = secretRef.Set(ctx, map[string]interface{}{
			"failedMpinAttempts": 0,
			"mpinLockStage":      0,
			"mpinLockedUntil":    firestore.Delete,
			"updatedAt":          now,
		}, firestore.MergeAll)
	}

	customToken, err := config.FirebaseAuth.CustomToken(ctx, user.UID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to generate login token"})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"customToken": customToken,
		"user": gin.H{
			"uid":               user.UID,
			"userId":            user.UserID,
			"username":          user.Username,
			"isProfileComplete": user.IsProfileComplete,
			"isBlocked":         user.IsBlocked,
		},
	})
}

// POST /api/v1/user/complete-onboarding (Protected)
func CompleteOnboarding(c *gin.Context) {
	uid := c.GetString("uid")

	var req struct {
		Username  string   `json:"username" binding:"required"`
		Gender    string   `json:"gender" binding:"required"`
		BirthYear int      `json:"birthYear" binding:"required"`
		AvatarUrl string   `json:"avatarUrl"`
		Lat       *float64 `json:"lat"`
		Lng       *float64 `json:"lng"`
	}

	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Username, gender, and birthYear are required"})
		return
	}

	username := sanitizeDisplayText(req.Username)
	charCount := utf8.RuneCountInString(username)
	if charCount < 2 || charCount > 20 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Username must be between 2 and 20 characters"})
		return
	}

	gender := strings.ToLower(strings.TrimSpace(req.Gender))
	if gender != "male" && gender != "female" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Gender must be 'male' or 'female'"})
		return
	}

	currentYear := time.Now().UTC().Year()
	age := currentYear - req.BirthYear
	if req.BirthYear < 1920 || age < 18 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "You must be at least 18 years old"})
		return
	}

	ctx := c.Request.Context()
	docRef := config.FirestoreClient.Collection("users").Doc(uid)
	existingSnap, err := docRef.Get(ctx)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "User record not found. Please login again."})
		return
	}

	var existingUser models.User
	if err := existingSnap.DataTo(&existingUser); err == nil {
		if existingUser.IsBlocked || !existingUser.IsActive {
			c.JSON(http.StatusForbidden, gin.H{
				"error":        suspendedSupportMessage,
				"code":         "ACCOUNT_SUSPENDED",
				"supportEmail": models.SupportEmail,
			})
			return
		}
	}

	avatarUrl := strings.TrimSpace(req.AvatarUrl)
	endpoint := strings.TrimRight(config.ImageKit.URLEndpoint, "/")
	if avatarUrl != "" && (endpoint == "" || !strings.HasPrefix(avatarUrl, endpoint+"/")) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid avatar URL"})
		return
	}
	if avatarUrl == "" {
		if gender == "female" {
			avatarUrl = models.DefaultFemaleAvatar
		} else {
			avatarUrl = models.DefaultMaleAvatar
		}
	}

	now := time.Now().UTC()
	updates := []firestore.Update{
		{Path: "username", Value: username},
		{Path: "gender", Value: gender},
		{Path: "birthYear", Value: req.BirthYear},
		{Path: "avatarUrl", Value: avatarUrl},
		{Path: "isProfileComplete", Value: true},
		{Path: "updatedAt", Value: now},
	}

	if req.Lat != nil && req.Lng != nil {
		lat, lng := *req.Lat, *req.Lng
		if !math.IsNaN(lat) && !math.IsNaN(lng) && lat >= -90 && lat <= 90 && lng >= -180 && lng <= 180 && !(lat == 0 && lng == 0) {
			updates = append(updates,
				firestore.Update{Path: "lat", Value: lat},
				firestore.Update{Path: "lng", Value: lng},
			)
			city, country := reverseGeocode(ctx, lat, lng)
			if city != "" {
				updates = append(updates, firestore.Update{Path: "city", Value: city})
			}
			if country != "" {
				updates = append(updates, firestore.Update{Path: "country", Value: country})
			}
		}
	}

	if _, err := docRef.Update(ctx, updates); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to complete onboarding"})
		return
	}

	docSnap, err := docRef.Get(ctx)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch updated profile"})
		return
	}

	var updatedUser models.User
	_ = docSnap.DataTo(&updatedUser)

	c.JSON(http.StatusOK, gin.H{
		"message": "Profile completed successfully",
		"user":    updatedUser,
	})
}

// POST /api/v1/user/update-user-location (Protected)
func UpdateLocation(c *gin.Context) {
	uid := c.GetString("uid")
	if uid == "" {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Unauthorized"})
		return
	}

	var req struct {
		Lat *float64 `json:"lat" binding:"required"`
		Lng *float64 `json:"lng" binding:"required"`
	}

	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Valid lat and lng are required"})
		return
	}

	lat, lng := *req.Lat, *req.Lng
	if math.IsNaN(lat) || math.IsInf(lat, 0) || math.IsNaN(lng) || math.IsInf(lng, 0) ||
		lat < -90 || lat > 90 || lng < -180 || lng > 180 || (lat == 0 && lng == 0) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid GPS coordinates"})
		return
	}

	ctx := c.Request.Context()
	docRef := config.FirestoreClient.Collection("users").Doc(uid)
	docSnap, err := docRef.Get(ctx)
	if err != nil {
		if status.Code(err) == codes.NotFound {
			c.JSON(http.StatusNotFound, gin.H{"error": "User not found"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Database error"})
		return
	}

	var existing models.User
	if err := docSnap.DataTo(&existing); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to read user profile"})
		return
	}

	if existing.IsBlocked || !existing.IsActive {
		c.JSON(http.StatusForbidden, gin.H{
			"error":        suspendedSupportMessage,
			"code":         "ACCOUNT_SUSPENDED",
			"supportEmail": models.SupportEmail,
		})
		return
	}

	now := time.Now().UTC()
	updates := []firestore.Update{
		{Path: "lat", Value: lat},
		{Path: "lng", Value: lng},
		{Path: "lastSeen", Value: now},
		{Path: "updatedAt", Value: now},
	}

	city := existing.City
	country := existing.Country

	movedSignificantly := math.Abs(existing.Lat-lat) > 0.01 || math.Abs(existing.Lng-lng) > 0.01
	if movedSignificantly || city == "" || country == "" {
		newCity, newCountry := reverseGeocode(ctx, lat, lng)
		if newCity != "" {
			city = newCity
			updates = append(updates, firestore.Update{Path: "city", Value: city})
		}
		if newCountry != "" {
			country = newCountry
			updates = append(updates, firestore.Update{Path: "country", Value: country})
		}
	}

	if _, err := docRef.Update(ctx, updates); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to update location"})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"updated": true,
		"lat":     lat,
		"lng":     lng,
		"city":    city,
		"country": country,
	})
}

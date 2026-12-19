package handlers

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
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

const (
	genericMPINError       = "Invalid User ID or MPIN. If you haven't set or enabled MPIN, please sign in with Google."
	genericMPINLockedError = "Too many failed attempts. Please try again later, or sign in with Google."
	mpinQuietResetWindow   = 24 * time.Hour
	mpinMaxIPTracked       = 25
)

type mpinOutcome int

const (
	mpinOutcomeNone mpinOutcome = iota
	mpinOutcomeGenericFail
	mpinOutcomeInvalid
	mpinOutcomeLocked
	mpinOutcomeSuspended
	mpinOutcomeSuccess
)

type ipRateEntry struct {
	count       int
	windowStart time.Time
}

type mpinIPFailureState struct {
	count        int64
	stage        int64
	lockedUntil  *time.Time
	lastFailedAt *time.Time
}

var (
	mpinIPMu        sync.Mutex
	mpinIPTracker   = make(map[string]ipRateEntry)
	mpinPairTracker = make(map[string]ipRateEntry)

	dummyMPINOnce sync.Once
	dummyMPINHash []byte
)

func allowRateEntry(tracker map[string]ipRateEntry, key string, limit int, now time.Time) bool {
	if key == "" {
		return true
	}
	mpinIPMu.Lock()
	defer mpinIPMu.Unlock()

	if len(tracker) > 5000 {
		for k, v := range tracker {
			if now.Sub(v.windowStart) > 2*time.Minute {
				delete(tracker, k)
			}
		}
	}

	entry, exists := tracker[key]
	if !exists || now.Sub(entry.windowStart) >= time.Minute {
		tracker[key] = ipRateEntry{count: 1, windowStart: now}
		return true
	}
	if entry.count >= limit {
		return false
	}
	entry.count++
	tracker[key] = entry
	return true
}

func allowMPINLoginIP(ctx context.Context, ipHash string, now time.Time) bool {
	return allowDistributedRateLimit(ctx, "mpin_ip", ipHash, 15, time.Minute, now, mpinIPTracker)
}

func allowMPINLoginPair(ctx context.Context, ipHash, userID string, now time.Time) bool {
	if ipHash == "" || userID == "" {
		return true
	}
	return allowDistributedRateLimit(ctx, "mpin_pair", ipHash+"_"+userID, 5, time.Minute, now, mpinPairTracker)
}

func hashClientIP(ip string) string {
	cleaned := strings.TrimSpace(ip)
	if cleaned == "" {
		return "unknown"
	}
	if key, err := getOTPSecretKey(); err == nil {
		mac := hmac.New(sha256.New, key)
		mac.Write([]byte("mpin-ip:" + cleaned))
		return hex.EncodeToString(mac.Sum(nil))[:16]
	}
	sum := sha256.Sum256([]byte("vibelive-mpin-ip:" + cleaned))
	return hex.EncodeToString(sum[:])[:16]
}

func runDummyMPINCheck(mpin string) {
	dummyMPINOnce.Do(func() {
		hash, err := bcrypt.GenerateFromPassword([]byte("000000"), bcrypt.DefaultCost)
		if err == nil {
			dummyMPINHash = hash
		}
	})
	if len(dummyMPINHash) > 0 {
		_ = bcrypt.CompareHashAndPassword(dummyMPINHash, []byte(mpin))
	}
}

func asInt64(v interface{}) int64 {
	switch n := v.(type) {
	case int64:
		return n
	case int:
		return int64(n)
	case float64:
		return int64(n)
	default:
		return 0
	}
}

func asTimePtr(v interface{}) *time.Time {
	if t, ok := v.(time.Time); ok && !t.IsZero() {
		utc := t.UTC()
		return &utc
	}
	return nil
}

func parseMPINIPFailures(raw map[string]interface{}, now time.Time) map[string]mpinIPFailureState {
	result := make(map[string]mpinIPFailureState)
	rawMap, ok := raw["mpinIpFailures"].(map[string]interface{})
	if !ok {
		return result
	}
	for k, entry := range rawMap {
		m, ok := entry.(map[string]interface{})
		if !ok {
			continue
		}
		st := mpinIPFailureState{
			count:        asInt64(m["count"]),
			stage:        asInt64(m["stage"]),
			lockedUntil:  asTimePtr(m["lockedUntil"]),
			lastFailedAt: asTimePtr(m["lastFailedAt"]),
		}
		if st.lockedUntil != nil && now.After(*st.lockedUntil) {
			st.lockedUntil = nil
		}
		if st.lockedUntil == nil && (st.lastFailedAt == nil || now.Sub(*st.lastFailedAt) > mpinQuietResetWindow) {
			continue
		}
		result[k] = st
	}
	return result
}

func serializeMPINIPFailures(states map[string]mpinIPFailureState) map[string]interface{} {
	for len(states) > mpinMaxIPTracked {
		var oldestKey string
		var oldestTime time.Time
		first := true
		for k, st := range states {
			t := time.Time{}
			if st.lastFailedAt != nil {
				t = *st.lastFailedAt
			}
			if first || t.Before(oldestTime) {
				oldestKey = k
				oldestTime = t
				first = false
			}
		}
		delete(states, oldestKey)
	}

	out := make(map[string]interface{}, len(states))
	for k, st := range states {
		m := map[string]interface{}{
			"count": st.count,
			"stage": st.stage,
		}
		if st.lockedUntil != nil {
			m["lockedUntil"] = *st.lockedUntil
		}
		if st.lastFailedAt != nil {
			m["lastFailedAt"] = *st.lastFailedAt
		}
		out[k] = m
	}
	return out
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

// POST /api/v1/auth/mpin-login (Public - IP + Per-Account Anti-Enumeration & Transactional Lockout)
func MPINLogin(c *gin.Context) {
	ctx := c.Request.Context()
	now := time.Now().UTC()
	clientIP := c.ClientIP()
	ipHash := hashClientIP(clientIP)
	if !allowMPINLoginIP(ctx, ipHash, now) {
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

	if !allowMPINLoginPair(ctx, ipHash, userID, now) {
		c.JSON(http.StatusTooManyRequests, gin.H{
			"error": genericMPINLockedError,
		})
		return
	}

	iter := config.FirestoreClient.Collection("users").Where("userId", "==", userID).Limit(1).Documents(ctx)
	initialSnap, err := iter.Next()
	if err == iterator.Done {
		runDummyMPINCheck(mpin)
		c.JSON(http.StatusUnauthorized, gin.H{"error": genericMPINError})
		return
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Database error"})
		return
	}

	userRef := initialSnap.Ref
	secretRef := config.FirestoreClient.Collection("user_secrets").Doc(userRef.ID)

	var (
		outcome    mpinOutcome
		loggedUser models.User
	)

	txErr := config.FirestoreClient.RunTransaction(ctx, func(ctx context.Context, tx *firestore.Transaction) error {
		outcome = mpinOutcomeNone
		loggedUser = models.User{}

		userSnap, err := tx.Get(userRef)
		if err != nil {
			if status.Code(err) == codes.NotFound {
				outcome = mpinOutcomeGenericFail
				return nil
			}
			return err
		}

		var user models.User
		if err := userSnap.DataTo(&user); err != nil {
			return err
		}

		rawUser := userSnap.Data()
		mpinEnabled := user.MPINEnabled
		if _, hasFlag := rawUser["mpinEnabled"]; !hasFlag && user.HasMPIN {
			mpinEnabled = true
		}
		if !user.HasMPIN || !mpinEnabled {
			outcome = mpinOutcomeGenericFail
			return nil
		}

		secretSnap, err := tx.Get(secretRef)
		secretExists := true
		var secret models.UserSecret
		rawSecret := map[string]interface{}{}
		if err != nil {
			if status.Code(err) == codes.NotFound {
				secretExists = false
			} else {
				return err
			}
		} else if secretSnap.Exists() {
			rawSecret = secretSnap.Data()
			_ = secretSnap.DataTo(&secret)
		} else {
			secretExists = false
		}

		storedHash := secret.MPINHash
		fromLegacy := false
		if storedHash == "" && user.MPINHash != "" {
			storedHash = user.MPINHash
			fromLegacy = true
		}
		if storedHash == "" {
			outcome = mpinOutcomeGenericFail
			return nil
		}

		ipStates := parseMPINIPFailures(rawSecret, now)
		ipState := ipStates[ipHash]
		if ipState.lockedUntil != nil && now.Before(*ipState.lockedUntil) {
			outcome = mpinOutcomeLocked
			return nil
		}
		if secret.MPINLockedUntil != nil && now.Before(*secret.MPINLockedUntil) {
			outcome = mpinOutcomeLocked
			return nil
		}

		if err := bcrypt.CompareHashAndPassword([]byte(storedHash), []byte(mpin)); err != nil {
			triggeredLock := false

			// 1. Per-(Account + IP hash) progressive cooldown (prevents single-IP lockout DoS)
			if ipState.lastFailedAt != nil && now.Sub(*ipState.lastFailedAt) > mpinQuietResetWindow {
				ipState.count = 0
				ipState.stage = 0
			}
			ipState.count++
			ipState.lastFailedAt = &now
			ipState.lockedUntil = nil
			if ipState.stage == 0 && ipState.count >= 5 {
				t := now.Add(15 * time.Minute)
				ipState.lockedUntil = &t
				ipState.stage = 1
				triggeredLock = true
			} else if ipState.stage == 1 && ipState.count >= 8 {
				t := now.Add(30 * time.Minute)
				ipState.lockedUntil = &t
				ipState.stage = 2
				triggeredLock = true
			} else if ipState.stage >= 2 && (ipState.count-8) > 0 && (ipState.count-8)%2 == 0 {
				t := now.Add(1 * time.Hour)
				ipState.lockedUntil = &t
				ipState.stage = 3
				triggeredLock = true
			}
			ipStates[ipHash] = ipState

			// 2. Global per-account cap (prevents distributed multi-IP brute force on 6-digit PIN)
			globalAttempts := secret.FailedMPINAttempts
			globalStage := secret.MPINLockStage
			lastGlobal := asTimePtr(rawSecret["mpinLastFailedAt"])
			if lastGlobal != nil && now.Sub(*lastGlobal) > mpinQuietResetWindow {
				globalAttempts = 0
				globalStage = 0
			}
			globalAttempts++
			var globalLockedUntil *time.Time
			if globalStage == 0 && globalAttempts >= 12 {
				t := now.Add(15 * time.Minute)
				globalLockedUntil = &t
				globalStage = 1
				triggeredLock = true
			} else if globalStage == 1 && globalAttempts >= 20 {
				t := now.Add(30 * time.Minute)
				globalLockedUntil = &t
				globalStage = 2
				triggeredLock = true
			} else if globalStage >= 2 && (globalAttempts-20) > 0 && (globalAttempts-20)%6 == 0 {
				t := now.Add(1 * time.Hour)
				globalLockedUntil = &t
				globalStage = 3
				triggeredLock = true
			}

			serializedIPs := serializeMPINIPFailures(ipStates)
			if secretExists {
				updates := []firestore.Update{
					{Path: "failedMpinAttempts", Value: globalAttempts},
					{Path: "mpinLockStage", Value: globalStage},
					{Path: "mpinLastFailedAt", Value: now},
					{Path: "mpinIpFailures", Value: serializedIPs},
					{Path: "updatedAt", Value: now},
				}
				if globalLockedUntil != nil {
					updates = append(updates, firestore.Update{Path: "mpinLockedUntil", Value: *globalLockedUntil})
				} else {
					updates = append(updates, firestore.Update{Path: "mpinLockedUntil", Value: firestore.Delete})
				}
				if err := tx.Update(secretRef, updates); err != nil {
					return err
				}
			} else {
				newSecret := map[string]interface{}{
					"failedMpinAttempts": globalAttempts,
					"mpinLockStage":      globalStage,
					"mpinLastFailedAt":   now,
					"mpinIpFailures":     serializedIPs,
					"updatedAt":          now,
				}
				if globalLockedUntil != nil {
					newSecret["mpinLockedUntil"] = *globalLockedUntil
				}
				if err := tx.Set(secretRef, newSecret); err != nil {
					return err
				}
			}

			if triggeredLock {
				outcome = mpinOutcomeLocked
			} else {
				outcome = mpinOutcomeInvalid
			}
			// Return nil so Firestore commits failure counters
			return nil
		}

		// Valid MPIN: reset global counters + this IP's entry; migrate legacy hash if present
		_, hasIPFailure := ipStates[ipHash]
		_, hadRawIPMap := rawSecret["mpinIpFailures"]
		_, hasLastFailed := rawSecret["mpinLastFailedAt"]
		delete(ipStates, ipHash)

		shouldClean := fromLegacy ||
			secret.FailedMPINAttempts > 0 ||
			secret.MPINLockStage > 0 ||
			secret.MPINLockedUntil != nil ||
			hasIPFailure ||
			hasLastFailed ||
			(hadRawIPMap && len(ipStates) == 0)

		if shouldClean {
			if secretExists {
				updates := []firestore.Update{
					{Path: "failedMpinAttempts", Value: 0},
					{Path: "mpinLockStage", Value: 0},
					{Path: "mpinLockedUntil", Value: firestore.Delete},
					{Path: "mpinLastFailedAt", Value: firestore.Delete},
					{Path: "updatedAt", Value: now},
				}
				if fromLegacy {
					updates = append(updates, firestore.Update{Path: "mpinHash", Value: storedHash})
				}
				if len(ipStates) == 0 {
					updates = append(updates, firestore.Update{Path: "mpinIpFailures", Value: firestore.Delete})
				} else {
					updates = append(updates, firestore.Update{Path: "mpinIpFailures", Value: serializeMPINIPFailures(ipStates)})
				}
				if err := tx.Update(secretRef, updates); err != nil {
					return err
				}
			} else {
				if err := tx.Set(secretRef, map[string]interface{}{
					"mpinHash":           storedHash,
					"failedMpinAttempts": 0,
					"mpinLockStage":      0,
					"updatedAt":          now,
				}); err != nil {
					return err
				}
			}
		}

		if fromLegacy {
			if err := tx.Update(userRef, []firestore.Update{
				{Path: "mpinHash", Value: firestore.Delete},
			}); err != nil {
				return err
			}
		}

		// Reveal suspension status only after caller proves knowledge of valid MPIN
		if user.IsBlocked || !user.IsActive {
			outcome = mpinOutcomeSuspended
			return nil
		}

		loggedUser = user
		outcome = mpinOutcomeSuccess
		return nil
	})
	if txErr != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Database error"})
		return
	}

	switch outcome {
	case mpinOutcomeGenericFail:
		runDummyMPINCheck(mpin)
		c.JSON(http.StatusUnauthorized, gin.H{"error": genericMPINError})
		return
	case mpinOutcomeInvalid:
		c.JSON(http.StatusUnauthorized, gin.H{"error": genericMPINError})
		return
	case mpinOutcomeLocked:
		c.JSON(http.StatusTooManyRequests, gin.H{
			"error": genericMPINLockedError,
			"code":  "MPIN_LOCKED",
		})
		return
	case mpinOutcomeSuspended:
		c.JSON(http.StatusForbidden, gin.H{
			"error":        suspendedSupportMessage,
			"code":         "ACCOUNT_SUSPENDED",
			"supportEmail": models.SupportEmail,
		})
		return
	case mpinOutcomeSuccess:
		customToken, err := config.FirebaseAuth.CustomToken(ctx, loggedUser.UID)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to generate login token"})
			return
		}
		c.JSON(http.StatusOK, gin.H{
			"customToken": customToken,
			"user": gin.H{
				"uid":               loggedUser.UID,
				"userId":            loggedUser.UserID,
				"username":          loggedUser.Username,
				"isProfileComplete": loggedUser.IsProfileComplete,
				"isBlocked":         loggedUser.IsBlocked,
			},
		})
		return
	default:
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Unable to complete login"})
		return
	}
}

// POST /api/v1/user/complete-onboarding (Protected - Single-Use Transactional Profile Lock)
func CompleteOnboarding(c *gin.Context) {
	uid := c.GetString("uid")
	if uid == "" {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Unauthorized"})
		return
	}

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

	avatarUrl := strings.TrimSpace(req.AvatarUrl)
	if avatarUrl != "" && !isValidPartyImageKitURL(avatarUrl) {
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

	ctx := c.Request.Context()
	docRef := config.FirestoreClient.Collection("users").Doc(uid)
	existingSnap, err := docRef.Get(ctx)
	if err != nil {
		if status.Code(err) == codes.NotFound {
			c.JSON(http.StatusNotFound, gin.H{"error": "User record not found. Please login again."})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Database error"})
		return
	}

	var existingUser models.User
	if err := existingSnap.DataTo(&existingUser); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to read user profile"})
		return
	}
	if existingUser.IsBlocked || !existingUser.IsActive {
		c.JSON(http.StatusForbidden, gin.H{
			"error":        suspendedSupportMessage,
			"code":         "ACCOUNT_SUSPENDED",
			"supportEmail": models.SupportEmail,
		})
		return
	}
	if existingUser.IsProfileComplete {
		c.JSON(http.StatusConflict, gin.H{
			"error": "Profile setup is already completed. Use Profile Settings to make changes.",
			"code":  "PROFILE_ALREADY_COMPLETE",
		})
		return
	}

	// Reverse-geocode outside the Firestore transaction
	hasCoords := false
	var lat, lng float64
	var city, country string
	if req.Lat != nil && req.Lng != nil && hasValidCoords(*req.Lat, *req.Lng) {
		hasCoords = true
		lat, lng = *req.Lat, *req.Lng
		city, country = reverseGeocode(ctx, lat, lng)
	}

	var (
		updatedUser models.User
		errStatus   int
		errCode     string
		errMsg      string
	)

	txErr := config.FirestoreClient.RunTransaction(ctx, func(ctx context.Context, tx *firestore.Transaction) error {
		errStatus = 0
		errCode = ""
		errMsg = ""

		snap, err := tx.Get(docRef)
		if err != nil {
			if status.Code(err) == codes.NotFound {
				errStatus = http.StatusNotFound
				errMsg = "User record not found. Please login again."
				return nil
			}
			return err
		}

		var curUser models.User
		if err := snap.DataTo(&curUser); err != nil {
			return err
		}
		if curUser.IsBlocked || !curUser.IsActive {
			errStatus = http.StatusForbidden
			errCode = "ACCOUNT_SUSPENDED"
			errMsg = suspendedSupportMessage
			return nil
		}
		if curUser.IsProfileComplete {
			errStatus = http.StatusConflict
			errCode = "PROFILE_ALREADY_COMPLETE"
			errMsg = "Profile setup is already completed. Use Profile Settings to make changes."
			return nil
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

		curUser.Username = username
		curUser.Gender = gender
		curUser.BirthYear = req.BirthYear
		curUser.AvatarUrl = avatarUrl
		curUser.IsProfileComplete = true
		curUser.UpdatedAt = now

		if hasCoords {
			updates = append(updates,
				firestore.Update{Path: "lat", Value: lat},
				firestore.Update{Path: "lng", Value: lng},
			)
			curUser.Lat = lat
			curUser.Lng = lng
			if city != "" {
				updates = append(updates, firestore.Update{Path: "city", Value: city})
				curUser.City = city
			}
			if country != "" {
				updates = append(updates, firestore.Update{Path: "country", Value: country})
				curUser.Country = country
			}
		}

		if err := tx.Update(docRef, updates); err != nil {
			return err
		}
		updatedUser = curUser
		return nil
	})
	if txErr != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to complete onboarding"})
		return
	}
	if errStatus != 0 {
		resp := gin.H{"error": errMsg}
		if errCode != "" {
			resp["code"] = errCode
		}
		if errCode == "ACCOUNT_SUSPENDED" {
			resp["supportEmail"] = models.SupportEmail
		}
		c.JSON(errStatus, resp)
		return
	}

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

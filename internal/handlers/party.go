package handlers

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"cloud.google.com/go/firestore"
	"github.com/gin-gonic/gin"
	"github.com/rsavnani18/vibelive-server/internal/config"
	"github.com/rsavnani18/vibelive-server/internal/models"
	"google.golang.org/api/iterator"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const (
	partyZegoTokenTTLSeconds  = int64(7200)
	partyMaxChatTrimBatch     = 200
	partyMaxNearbyResults     = 200
	partyMaxSeatDiffCap       = int64(18)
	partyGhostSeatEvictMs     = int64(25_000)
	partyJoinStaleCheckWindow = 35 * time.Second

	partySeatEventWeight = int64(10)
	partyGameEventWeight = int64(25)
	partyGiftEventWeight = int64(20)
)

func hasValidCoords(lat, lng float64) bool {
	return !math.IsNaN(lat) && !math.IsInf(lat, 0) &&
		!math.IsNaN(lng) && !math.IsInf(lng, 0) &&
		lat >= -90 && lat <= 90 &&
		lng >= -180 && lng <= 180 &&
		!(lat == 0 && lng == 0)
}

func haversineKm(lat1, lng1, lat2, lng2 float64) float64 {
	const earthRadiusKm = 6371.0
	dLat := (lat2 - lat1) * math.Pi / 180.0
	dLng := (lng2 - lng1) * math.Pi / 180.0
	rLat1 := lat1 * math.Pi / 180.0
	rLat2 := lat2 * math.Pi / 180.0

	a := math.Sin(dLat/2)*math.Sin(dLat/2) +
		math.Cos(rLat1)*math.Cos(rLat2)*math.Sin(dLng/2)*math.Sin(dLng/2)
	c := 2 * math.Atan2(math.Sqrt(a), math.Sqrt(1-a))
	return earthRadiusKm * c
}

func isValidPartyImageKitURL(rawURL string) bool {
	cleaned := strings.TrimSpace(rawURL)
	endpoint := strings.TrimRight(config.ImageKit.URLEndpoint, "/")
	if cleaned == "" || endpoint == "" {
		return false
	}
	if !strings.HasPrefix(cleaned, endpoint+"/") {
		return false
	}
	parsed, err := url.Parse(cleaned)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil {
		return false
	}
	return true
}

func generatePartySessionID() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func normalizePartyAvatar(user *models.User) string {
	avatar := strings.TrimSpace(user.AvatarUrl)
	if avatar != "" {
		return avatar
	}
	if strings.EqualFold(strings.TrimSpace(user.Gender), "female") {
		return models.DefaultFemaleAvatar
	}
	return models.DefaultMaleAvatar
}

func buildPartyProfileSnapshot(user *models.User, sessionID string, nowMs int64) models.PartyProfileSnapshot {
	return models.PartyProfileSnapshot{
		UID:        user.UID,
		UserID:     user.UserID,
		Username:   sanitizeDisplayText(user.Username),
		AvatarUrl:  normalizePartyAvatar(user),
		Gender:     strings.ToLower(strings.TrimSpace(user.Gender)),
		RichLevel:  user.RichLevel,
		CharmLevel: user.CharmLevel,
		SessionID:  sessionID,
		UpdatedAt:  nowMs,
	}
}

func buildPartyPresenceState(snap models.PartyProfileSnapshot, role string, onlineAt int64) models.PartyPresenceState {
	return models.PartyPresenceState{
		UID:        snap.UID,
		UserID:     snap.UserID,
		Username:   snap.Username,
		AvatarUrl:  snap.AvatarUrl,
		Gender:     snap.Gender,
		RichLevel:  snap.RichLevel,
		CharmLevel: snap.CharmLevel,
		Role:       role,
		OnlineAt:   onlineAt,
	}
}

func buildOwnerSeatState(snap models.PartyProfileSnapshot, joinedAt int64) models.PartySeatState {
	return models.PartySeatState{
		SeatNumber:   1,
		UID:          snap.UID,
		UserID:       snap.UserID,
		Username:     snap.Username,
		AvatarUrl:    snap.AvatarUrl,
		Gender:       snap.Gender,
		RichLevel:    snap.RichLevel,
		CharmLevel:   snap.CharmLevel,
		IsOwner:      true,
		Muted:        false,
		MutedByOwner: false,
		Locked:       false,
		GiftCount:    0,
		JoinedAt:     joinedAt,
	}
}

func buildEmptySeatState(seatNumber int) models.PartySeatState {
	return models.PartySeatState{
		SeatNumber:   seatNumber,
		Muted:        false,
		MutedByOwner: false,
		Locked:       false,
		GiftCount:    0,
	}
}

func buildInitialSeatsMap(layout int, ownerSnap models.PartyProfileSnapshot, nowMs int64) map[string]models.PartySeatState {
	seats := make(map[string]models.PartySeatState, layout)
	seats["seat_1"] = buildOwnerSeatState(ownerSnap, nowMs)
	for i := 2; i <= layout; i++ {
		seats[fmt.Sprintf("seat_%d", i)] = buildEmptySeatState(i)
	}
	return seats
}

func buildPartyGeoDoc(roomID string, owner *models.User, isActive bool, now time.Time) models.PartyRoomGeo {
	hasLoc := hasValidCoords(owner.Lat, owner.Lng)
	geo := models.PartyRoomGeo{
		RoomID:      roomID,
		OwnerUID:    owner.UID,
		IsActive:    isActive,
		HasLocation: hasLoc,
		UpdatedAt:   now,
	}
	if hasLoc {
		geo.Lat = owner.Lat
		geo.Lng = owner.Lng
	}
	return geo
}

func computePartyActivityScore(seatEvents, gameEvents, giftEvents, giftCoinsTotal int64) int64 {
	return seatEvents*partySeatEventWeight +
		gameEvents*partyGameEventWeight +
		giftEvents*partyGiftEventWeight +
		giftCoinsTotal/10
}

func countSeatOccupancyDiffs(prev, next []models.PartySeatedAvatar) int64 {
	prevSet := make(map[string]struct{}, len(prev))
	for _, s := range prev {
		if s.UID != "" && s.SeatNumber >= 1 {
			prevSet[fmt.Sprintf("%d:%s", s.SeatNumber, s.UID)] = struct{}{}
		}
	}

	nextSet := make(map[string]struct{}, len(next))
	for _, s := range next {
		if s.UID != "" && s.SeatNumber >= 1 {
			nextSet[fmt.Sprintf("%d:%s", s.SeatNumber, s.UID)] = struct{}{}
		}
	}

	var diffs int64
	for k := range prevSet {
		if _, ok := nextSet[k]; !ok {
			diffs++
		}
	}
	for k := range nextSet {
		if _, ok := prevSet[k]; !ok {
			diffs++
		}
	}
	if diffs > partyMaxSeatDiffCap {
		return partyMaxSeatDiffCap
	}
	return diffs
}

func isPartyRoomStale(room *models.PartyRoom, now time.Time) bool {
	staleAfter := models.PartyHeartbeatStaleAfter + models.PartyOwnerOfflineGrace
	var refTime time.Time
	switch {
	case room.LastHeartbeatAt != nil && !room.LastHeartbeatAt.IsZero():
		refTime = *room.LastHeartbeatAt
	case room.StartedAt != nil && !room.StartedAt.IsZero():
		refTime = *room.StartedAt
	case !room.UpdatedAt.IsZero():
		refTime = room.UpdatedAt
	case !room.CreatedAt.IsZero():
		refTime = room.CreatedAt
	default:
		// Legacy/corrupt doc with no timestamps should be treated as stale
		return true
	}
	return now.Sub(refTime) > staleAfter
}

func closePartyRoom(ctx context.Context, roomID, reason string, forceRTDBCleanup bool) (bool, error) {
	now := time.Now().UTC()
	nowMs := now.UnixMilli()

	roomRef := config.FirestoreClient.Collection("party_rooms").Doc(roomID)
	geoRef := config.FirestoreClient.Collection("party_room_geo").Doc(roomID)

	var (
		roomExists bool
		closedNow  bool
	)

	err := config.FirestoreClient.RunTransaction(ctx, func(ctx context.Context, tx *firestore.Transaction) error {
		roomExists = false
		closedNow = false

		snap, err := tx.Get(roomRef)
		if err != nil {
			if status.Code(err) == codes.NotFound {
				return nil
			}
			return err
		}
		if !snap.Exists() {
			return nil
		}
		roomExists = true

		var room models.PartyRoom
		if err := snap.DataTo(&room); err != nil {
			return err
		}

		if room.IsActive {
			if err := tx.Update(roomRef, []firestore.Update{
				{Path: "isActive", Value: false},
				{Path: "endedAt", Value: now},
				{Path: "memberCount", Value: 0},
				{Path: "seatedCount", Value: 0},
				{Path: "seatedAvatars", Value: []models.PartySeatedAvatar{}},
				{Path: "hasActiveGame", Value: false},
				{Path: "updatedAt", Value: now},
			}); err != nil {
				return err
			}
			if err := tx.Set(geoRef, map[string]interface{}{
				"roomId":    roomID,
				"ownerUid":  room.OwnerUID,
				"isActive":  false,
				"updatedAt": now,
			}, firestore.MergeAll); err != nil {
				return err
			}
			closedNow = true
		}
		return nil
	})
	if err != nil {
		return false, err
	}

	if roomExists && (closedNow || forceRTDBCleanup) && config.RealtimeDBClient != nil {
		cleanup := map[string]interface{}{
			"meta/isActive":  false,
			"meta/endedAt":   nowMs,
			"ownerStatus":    nil,
			"presence":       nil,
			"profiles":       nil,
			"seats":          nil,
			"user_seat":      nil,
			"seat_missing":   nil,
			"seat_reactions": nil,
			"gift_events":    nil,
			"chat":           nil,
			"chat_rate":      nil,
		}
		if err := config.RealtimeDBClient.NewRef("party_rooms/"+roomID).Update(ctx, cleanup); err != nil {
			log.Printf("closePartyRoom RTDB cleanup failed (roomId=%s, reason=%s): %v\n", roomID, reason, err)
		}
	}

	return closedNow, nil
}

func trimOldPartyChat(ctx context.Context, roomID string, nowMs int64) {
	if config.RealtimeDBClient == nil {
		return
	}
	cutoffMs := nowMs - models.PartyChatRetentionMs
	chatRef := config.RealtimeDBClient.NewRef("party_rooms/" + roomID + "/chat")

	nodes, err := chatRef.OrderByChild("createdAt").EndAt(cutoffMs).LimitToFirst(partyMaxChatTrimBatch).GetOrdered(ctx)
	if err != nil {
		log.Printf("trimOldPartyChat query failed (roomId=%s): %v\n", roomID, err)
		return
	}
	if len(nodes) == 0 {
		return
	}

	deletes := make(map[string]interface{}, len(nodes))
	for _, n := range nodes {
		deletes[n.Key()] = nil
	}
	if err := chatRef.Update(ctx, deletes); err != nil {
		log.Printf("trimOldPartyChat delete failed (roomId=%s): %v\n", roomID, err)
	}
}

func evaluateAndCloseIfStale(ctx context.Context, room *models.PartyRoom, now time.Time) (closed bool, remainingMs int64, reason string) {
	nowMs := now.UnixMilli()
	staleAfter := models.PartyHeartbeatStaleAfter + models.PartyOwnerOfflineGrace

	var ownerStatus models.PartyOwnerStatus
	var rtdbLastHeartbeatMs int64

	if config.RealtimeDBClient != nil {
		baseRef := config.RealtimeDBClient.NewRef("party_rooms/" + room.RoomID)
		_ = baseRef.Child("ownerStatus").Get(ctx, &ownerStatus)
		_ = baseRef.Child("meta/lastHeartbeatAt").Get(ctx, &rtdbLastHeartbeatMs)
	}

	// 1. Explicit owner disconnect grace period (from RTDB onDisconnect)
	if ownerStatus.SessionID == room.SessionID && !ownerStatus.Online && ownerStatus.OfflineAt > 0 {
		elapsedMs := nowMs - ownerStatus.OfflineAt
		graceMs := models.PartyOwnerOfflineGrace.Milliseconds()
		if elapsedMs >= graceMs {
			_, err := closePartyRoom(ctx, room.RoomID, "owner_offline_grace_expired", true)
			if err != nil {
				log.Printf("evaluateAndCloseIfStale close failed (roomId=%s): %v\n", room.RoomID, err)
				return false, 0, ""
			}
			return true, 0, "owner_offline"
		}
		return false, graceMs - elapsedMs, ""
	}

	// 2. Fallback heartbeat expiry (covers sudden device power loss / dropped onDisconnect / legacy docs)
	newestHB := time.Time{}
	if room.LastHeartbeatAt != nil && !room.LastHeartbeatAt.IsZero() {
		newestHB = *room.LastHeartbeatAt
	}
	if rtdbLastHeartbeatMs > 0 {
		rtdbHB := time.UnixMilli(rtdbLastHeartbeatMs).UTC()
		if rtdbHB.After(newestHB) {
			newestHB = rtdbHB
		}
	}
	if newestHB.IsZero() && room.StartedAt != nil && !room.StartedAt.IsZero() {
		newestHB = *room.StartedAt
	}
	if newestHB.IsZero() && !room.UpdatedAt.IsZero() {
		newestHB = room.UpdatedAt
	}
	if newestHB.IsZero() && !room.CreatedAt.IsZero() {
		newestHB = room.CreatedAt
	}

	if newestHB.IsZero() || now.Sub(newestHB) > staleAfter {
		_, err := closePartyRoom(ctx, room.RoomID, "heartbeat_expired", true)
		if err != nil {
			log.Printf("evaluateAndCloseIfStale heartbeat close failed (roomId=%s): %v\n", room.RoomID, err)
			return false, 0, ""
		}
		return true, 0, "heartbeat_expired"
	}

	return false, 0, ""
}

func resolveOrRotateZegoKey(ctx context.Context, roomID string, pinnedAppID uint32, allowRotate bool) (uint32, string, bool, error) {
	if secret, ok := config.Zego.SecretByAppID(pinnedAppID); ok {
		return pinnedAppID, secret, false, nil
	}
	if !allowRotate || !config.Zego.Configured {
		return 0, "", false, fmt.Errorf("zego key unavailable for pinned appId %d", pinnedAppID)
	}

	now := time.Now().UTC()
	_, err := config.FirestoreClient.Collection("party_rooms").Doc(roomID).Update(ctx, []firestore.Update{
		{Path: "zegoAppId", Value: config.Zego.AppID},
		{Path: "updatedAt", Value: now},
	})
	if err != nil {
		return 0, "", false, err
	}
	if config.RealtimeDBClient != nil {
		_ = config.RealtimeDBClient.NewRef("party_rooms/"+roomID+"/meta/zegoAppId").Set(ctx, config.Zego.AppID)
	}
	return config.Zego.AppID, config.Zego.ServerSecret, true, nil
}

// POST /api/v1/party/draft (Protected - Save/update user's single room draft without starting)
func SavePartyDraft(c *gin.Context) {
	if config.FirestoreClient == nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Database service unavailable"})
		return
	}

	_, user, ok := loadActiveUserForSettings(c)
	if !ok {
		return
	}
	if !user.IsProfileComplete || !nineDigitUserIDRegex.MatchString(user.UserID) {
		c.JSON(http.StatusForbidden, gin.H{"error": "Please complete your profile first."})
		return
	}

	var req struct {
		ThumbnailUrl string `json:"thumbnailUrl"`
		SeatLayout   int    `json:"seatLayout"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid room setup payload"})
		return
	}

	if req.SeatLayout != 0 && req.SeatLayout != models.PartyLayoutSix && req.SeatLayout != models.PartyLayoutNine {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Seat layout must be 6 or 9"})
		return
	}

	thumb := strings.TrimSpace(req.ThumbnailUrl)
	if thumb != "" && !isValidPartyImageKitURL(thumb) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid party thumbnail URL"})
		return
	}

	roomID := user.UserID
	ctx := c.Request.Context()
	now := time.Now().UTC()

	roomRef := config.FirestoreClient.Collection("party_rooms").Doc(roomID)
	geoRef := config.FirestoreClient.Collection("party_room_geo").Doc(roomID)

	var (
		savedRoom   models.PartyRoom
		errMsg      string
		errStatus   int
		errCode     string
		ownerAvatar = normalizePartyAvatar(user)
		cleanName   = sanitizeDisplayText(user.Username)
		cleanGender = strings.ToLower(strings.TrimSpace(user.Gender))
	)

	txErr := config.FirestoreClient.RunTransaction(ctx, func(ctx context.Context, tx *firestore.Transaction) error {
		errMsg = ""
		errStatus = 0
		errCode = ""

		snap, err := tx.Get(roomRef)
		exists := true
		var existing models.PartyRoom
		if err != nil {
			if status.Code(err) == codes.NotFound {
				exists = false
			} else {
				return err
			}
		} else if snap.Exists() {
			if err := snap.DataTo(&existing); err != nil {
				return err
			}
			if existing.OwnerUID != "" && existing.OwnerUID != user.UID {
				errStatus = http.StatusForbidden
				errMsg = "You do not own this party room."
				return nil
			}
		} else {
			exists = false
		}

		layout := req.SeatLayout
		if layout == 0 {
			if exists && (existing.SeatLayout == models.PartyLayoutSix || existing.SeatLayout == models.PartyLayoutNine) {
				layout = existing.SeatLayout
			} else {
				layout = models.PartyLayoutSix
			}
		}

		finalThumb := thumb
		if finalThumb == "" && exists {
			finalThumb = strings.TrimSpace(existing.ThumbnailUrl)
		}
		if finalThumb == "" {
			errStatus = http.StatusBadRequest
			errMsg = "Please upload a party room thumbnail image."
			return nil
		}

		if exists && existing.IsActive && !isPartyRoomStale(&existing, now) && layout != existing.SeatLayout {
			errStatus = http.StatusConflict
			errCode = "ROOM_ACTIVE_LAYOUT_LOCKED"
			errMsg = "End your live party room before changing seat layout."
			return nil
		}

		if exists {
			existing.OwnerUID = user.UID
			existing.OwnerUserID = user.UserID
			existing.OwnerUsername = cleanName
			existing.OwnerAvatarUrl = ownerAvatar
			existing.OwnerGender = cleanGender
			existing.OwnerRichLevel = user.RichLevel
			existing.OwnerCharmLevel = user.CharmLevel
			existing.ThumbnailUrl = finalThumb
			existing.SeatLayout = layout
			existing.UpdatedAt = now
			if existing.IsActive && isPartyRoomStale(&existing, now) {
				existing.IsActive = false
				existing.EndedAt = &now
				existing.MemberCount = 0
				existing.SeatedCount = 0
				existing.SeatedAvatars = []models.PartySeatedAvatar{}
			}
			savedRoom = existing
		} else {
			savedRoom = models.PartyRoom{
				RoomID:          roomID,
				OwnerUID:        user.UID,
				OwnerUserID:     user.UserID,
				OwnerUsername:   cleanName,
				OwnerAvatarUrl:  ownerAvatar,
				OwnerGender:     cleanGender,
				OwnerRichLevel:  user.RichLevel,
				OwnerCharmLevel: user.CharmLevel,
				ThumbnailUrl:    finalThumb,
				SeatLayout:      layout,
				IsActive:        false,
				SeatedAvatars:   []models.PartySeatedAvatar{},
				LastActivityAt:  now,
				CreatedAt:       now,
				UpdatedAt:       now,
			}
		}

		if err := tx.Set(roomRef, savedRoom); err != nil {
			return err
		}
		if err := tx.Set(geoRef, buildPartyGeoDoc(roomID, user, savedRoom.IsActive, now)); err != nil {
			return err
		}
		return nil
	})
	if txErr != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to save party room setup"})
		return
	}
	if errStatus != 0 {
		resp := gin.H{"error": errMsg}
		if errCode != "" {
			resp["code"] = errCode
		}
		c.JSON(errStatus, resp)
		return
	}

	if savedRoom.IsActive && config.RealtimeDBClient != nil {
		_ = config.RealtimeDBClient.NewRef("party_rooms/"+roomID+"/meta").Update(ctx, map[string]interface{}{
			"thumbnailUrl":   savedRoom.ThumbnailUrl,
			"ownerUsername":  savedRoom.OwnerUsername,
			"ownerAvatarUrl": savedRoom.OwnerAvatarUrl,
		})
	}

	c.JSON(http.StatusOK, gin.H{
		"room": savedRoom,
	})
}

// POST /api/v1/party/start (Protected - Start or seamlessly resume owner's single party room)
func StartPartyRoom(c *gin.Context) {
	if config.FirestoreClient == nil || config.RealtimeDBClient == nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Database services unavailable"})
		return
	}
	if !config.Zego.Configured {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Voice service is not configured"})
		return
	}

	_, user, ok := loadActiveUserForSettings(c)
	if !ok {
		return
	}
	if !user.IsProfileComplete || !nineDigitUserIDRegex.MatchString(user.UserID) {
		c.JSON(http.StatusForbidden, gin.H{"error": "Please complete your profile before starting a party room."})
		return
	}

	var req struct {
		ThumbnailUrl string `json:"thumbnailUrl"`
		SeatLayout   int    `json:"seatLayout"`
	}
	_ = c.ShouldBindJSON(&req)

	if req.SeatLayout != 0 && req.SeatLayout != models.PartyLayoutSix && req.SeatLayout != models.PartyLayoutNine {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Seat layout must be 6 or 9"})
		return
	}

	reqThumb := strings.TrimSpace(req.ThumbnailUrl)
	if reqThumb != "" && !isValidPartyImageKitURL(reqThumb) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid party thumbnail URL"})
		return
	}

	newSessionID, err := generatePartySessionID()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to create room session"})
		return
	}

	roomID := user.UserID
	ctx := c.Request.Context()
	now := time.Now().UTC()
	nowMs := now.UnixMilli()

	roomRef := config.FirestoreClient.Collection("party_rooms").Doc(roomID)
	geoRef := config.FirestoreClient.Collection("party_room_geo").Doc(roomID)

	ownerAvatar := normalizePartyAvatar(user)
	cleanName := sanitizeDisplayText(user.Username)
	cleanGender := strings.ToLower(strings.TrimSpace(user.Gender))

	var (
		savedRoom models.PartyRoom
		resumed   bool
		errStatus int
		errMsg    string
		errCode   string
	)

	txErr := config.FirestoreClient.RunTransaction(ctx, func(ctx context.Context, tx *firestore.Transaction) error {
		resumed = false
		errStatus = 0
		errMsg = ""
		errCode = ""

		snap, err := tx.Get(roomRef)
		exists := true
		var existing models.PartyRoom
		if err != nil {
			if status.Code(err) == codes.NotFound {
				exists = false
			} else {
				return err
			}
		} else if snap.Exists() {
			if err := snap.DataTo(&existing); err != nil {
				return err
			}
			if existing.OwnerUID != "" && existing.OwnerUID != user.UID {
				errStatus = http.StatusForbidden
				errMsg = "You do not own this party room."
				return nil
			}
		} else {
			exists = false
		}

		finalThumb := reqThumb
		if finalThumb == "" && exists {
			finalThumb = strings.TrimSpace(existing.ThumbnailUrl)
		}
		if finalThumb == "" {
			errStatus = http.StatusBadRequest
			errMsg = "Party thumbnail image is required."
			return nil
		}

		// Resume cleanly if room is already live and heartbeat isn't stale
		if exists && existing.IsActive && existing.SessionID != "" && !isPartyRoomStale(&existing, now) {
			if req.SeatLayout != 0 && req.SeatLayout != existing.SeatLayout {
				errStatus = http.StatusConflict
				errCode = "ROOM_ACTIVE_LAYOUT_LOCKED"
				errMsg = "End your live party room before changing seat layout."
				return nil
			}

			existing.OwnerUID = user.UID
			existing.OwnerUserID = user.UserID
			existing.OwnerUsername = cleanName
			existing.OwnerAvatarUrl = ownerAvatar
			existing.OwnerGender = cleanGender
			existing.OwnerRichLevel = user.RichLevel
			existing.OwnerCharmLevel = user.CharmLevel
			existing.ThumbnailUrl = finalThumb
			existing.LastHeartbeatAt = &now
			existing.UpdatedAt = now
			if existing.SeatedAvatars == nil {
				existing.SeatedAvatars = []models.PartySeatedAvatar{}
			}
			if existing.ZegoAppID == 0 {
				existing.ZegoAppID = config.Zego.AppID
			}
			savedRoom = existing
			resumed = true
		} else {
			layout := req.SeatLayout
			if layout == 0 {
				if exists && (existing.SeatLayout == models.PartyLayoutSix || existing.SeatLayout == models.PartyLayoutNine) {
					layout = existing.SeatLayout
				} else {
					layout = models.PartyLayoutSix
				}
			}

			createdAt := now
			if exists && !existing.CreatedAt.IsZero() {
				createdAt = existing.CreatedAt
			}

			ownerPreview := []models.PartySeatedAvatar{
				{
					SeatNumber: 1,
					UID:        user.UID,
					AvatarUrl:  ownerAvatar,
					IsOwner:    true,
				},
			}

			savedRoom = models.PartyRoom{
				RoomID:          roomID,
				OwnerUID:        user.UID,
				OwnerUserID:     user.UserID,
				OwnerUsername:   cleanName,
				OwnerAvatarUrl:  ownerAvatar,
				OwnerGender:     cleanGender,
				OwnerRichLevel:  user.RichLevel,
				OwnerCharmLevel: user.CharmLevel,
				ThumbnailUrl:    finalThumb,
				SeatLayout:      layout,
				IsActive:        true,
				SessionID:       newSessionID,
				ZegoAppID:       config.Zego.AppID,
				MemberCount:     1,
				SeatedCount:     1,
				SeatedAvatars:   ownerPreview,
				ActivityScore:   0,
				SeatEventCount:  0,
				GameEventCount:  0,
				HasActiveGame:   false,
				GiftCoinsTotal:  0,
				GiftEventCount:  0,
				LastActivityAt:  now,
				StartedAt:       &now,
				EndedAt:         nil,
				LastHeartbeatAt: &now,
				CreatedAt:       createdAt,
				UpdatedAt:       now,
			}
		}

		if err := tx.Set(roomRef, savedRoom); err != nil {
			return err
		}
		if err := tx.Set(geoRef, buildPartyGeoDoc(roomID, user, true, now)); err != nil {
			return err
		}
		return nil
	})
	if txErr != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to start party room"})
		return
	}
	if errStatus != 0 {
		resp := gin.H{"error": errMsg}
		if errCode != "" {
			resp["code"] = errCode
		}
		c.JSON(errStatus, resp)
		return
	}

	ownerSnap := buildPartyProfileSnapshot(user, savedRoom.SessionID, nowMs)
	roomRTDBRef := config.RealtimeDBClient.NewRef("party_rooms/" + roomID)

	var (
		zegoAppID  uint32
		zegoSecret string
	)

	if !resumed {
		zegoAppID = config.Zego.AppID
		zegoSecret = config.Zego.ServerSecret
		savedRoom.ZegoAppID = zegoAppID

		startedAtMs := nowMs
		if savedRoom.StartedAt != nil {
			startedAtMs = savedRoom.StartedAt.UnixMilli()
		}
		rtdbPayload := map[string]interface{}{
			"meta": models.PartyRTMeta{
				RoomID:          savedRoom.RoomID,
				OwnerUID:        savedRoom.OwnerUID,
				OwnerUserID:     savedRoom.OwnerUserID,
				OwnerUsername:   savedRoom.OwnerUsername,
				OwnerAvatarUrl:  savedRoom.OwnerAvatarUrl,
				ThumbnailUrl:    savedRoom.ThumbnailUrl,
				SeatLayout:      savedRoom.SeatLayout,
				ZegoAppID:       savedRoom.ZegoAppID,
				IsActive:        true,
				SessionID:       savedRoom.SessionID,
				StartedAt:       startedAtMs,
				EndedAt:         0,
				LastHeartbeatAt: nowMs,
			},
			"ownerStatus": models.PartyOwnerStatus{
				Online:    true,
				LastSeen:  nowMs,
				OfflineAt: 0,
				SessionID: savedRoom.SessionID,
			},
			"profiles": map[string]models.PartyProfileSnapshot{
				user.UID: ownerSnap,
			},
			"presence": map[string]models.PartyPresenceState{
				user.UID: buildPartyPresenceState(ownerSnap, "owner", nowMs),
			},
			"user_seat": map[string]string{
				user.UID: "seat_1",
			},
			"seats": buildInitialSeatsMap(savedRoom.SeatLayout, ownerSnap, nowMs),
		}

		if err := roomRTDBRef.Set(ctx, rtdbPayload); err != nil {
			log.Printf("StartPartyRoom RTDB Set failed (roomId=%s): %v\n", roomID, err)
			_, _ = closePartyRoom(ctx, roomID, "rtdb_init_failed", false)
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to initialize realtime room state"})
			return
		}
	} else {
		var zErr error
		zegoAppID, zegoSecret, _, zErr = resolveOrRotateZegoKey(ctx, roomID, savedRoom.ZegoAppID, true)
		if zErr != nil {
			log.Printf("StartPartyRoom Zego key error (roomId=%s): %v\n", roomID, zErr)
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Voice token service unavailable"})
			return
		}
		savedRoom.ZegoAppID = zegoAppID

		var seat1 models.PartySeatState
		if err := roomRTDBRef.Child("seats/seat_1").Get(ctx, &seat1); err != nil {
			log.Printf("StartPartyRoom RTDB seat_1 read failed (roomId=%s): %v\n", roomID, err)
			c.JSON(http.StatusServiceUnavailable, gin.H{"error": "Unable to read live room state"})
			return
		}

		updates := map[string]interface{}{
			"meta/isActive":        true,
			"meta/ownerUsername":   savedRoom.OwnerUsername,
			"meta/ownerAvatarUrl":  savedRoom.OwnerAvatarUrl,
			"meta/thumbnailUrl":    savedRoom.ThumbnailUrl,
			"meta/zegoAppId":       savedRoom.ZegoAppID,
			"meta/lastHeartbeatAt": nowMs,
			"ownerStatus": models.PartyOwnerStatus{
				Online:    true,
				LastSeen:  nowMs,
				OfflineAt: 0,
				SessionID: savedRoom.SessionID,
			},
			"profiles/" + user.UID:  ownerSnap,
			"presence/" + user.UID:  buildPartyPresenceState(ownerSnap, "owner", nowMs),
			"user_seat/" + user.UID: "seat_1",
		}
		if seat1.UID != user.UID {
			updates["seats/seat_1"] = buildOwnerSeatState(ownerSnap, nowMs)
		} else {
			updates["seats/seat_1/userId"] = ownerSnap.UserID
			updates["seats/seat_1/username"] = ownerSnap.Username
			updates["seats/seat_1/avatarUrl"] = ownerSnap.AvatarUrl
			updates["seats/seat_1/gender"] = ownerSnap.Gender
			updates["seats/seat_1/richLevel"] = ownerSnap.RichLevel
			updates["seats/seat_1/charmLevel"] = ownerSnap.CharmLevel
			updates["seats/seat_1/isOwner"] = true
		}
		if err := roomRTDBRef.Update(ctx, updates); err != nil {
			log.Printf("StartPartyRoom RTDB resume update failed (roomId=%s): %v\n", roomID, err)
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to resume realtime room state"})
			return
		}
	}

	token, err := generatePartyZegoToken(zegoAppID, user.UID, savedRoom.RoomID, zegoSecret, partyZegoTokenTTLSeconds)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to generate voice token"})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"room":    savedRoom,
		"resumed": resumed,
		"zego": gin.H{
			"appId":  zegoAppID,
			"token":  token,
			"userId": user.UID,
			"roomId": savedRoom.RoomID,
		},
		"serverTimeMs": nowMs,
	})
}

// POST /api/v1/party/token (Protected - Writes authoritative RTDB profile snapshot & returns room-scoped Zego token)
func GetPartyToken(c *gin.Context) {
	if config.FirestoreClient == nil || config.RealtimeDBClient == nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Database services unavailable"})
		return
	}

	_, user, ok := loadActiveUserForSettings(c)
	if !ok {
		return
	}
	if !user.IsProfileComplete {
		c.JSON(http.StatusForbidden, gin.H{"error": "Please complete your profile first."})
		return
	}

	var req struct {
		RoomID string `json:"roomId" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Valid roomId is required"})
		return
	}
	roomID := strings.TrimSpace(req.RoomID)
	if !nineDigitUserIDRegex.MatchString(roomID) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid room ID"})
		return
	}

	ctx := c.Request.Context()
	now := time.Now().UTC()
	nowMs := now.UnixMilli()

	roomSnap, err := config.FirestoreClient.Collection("party_rooms").Doc(roomID).Get(ctx)
	if err != nil {
		if status.Code(err) == codes.NotFound {
			c.JSON(http.StatusNotFound, gin.H{"error": "Party room not found", "code": "ROOM_NOT_FOUND"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Database error"})
		return
	}

	var room models.PartyRoom
	if err := roomSnap.DataTo(&room); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to read party room"})
		return
	}

	if !room.IsActive || room.SessionID == "" {
		c.JSON(http.StatusGone, gin.H{"error": "This party room has ended.", "code": "ROOM_ENDED"})
		return
	}

	isOwner := room.OwnerUID == user.UID
	if !isOwner {
		blocked, err := isEitherBlocked(ctx, user.UID, room.OwnerUID)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to verify room permissions"})
			return
		}
		if blocked {
			c.JSON(http.StatusForbidden, gin.H{"error": "You cannot join this party room."})
			return
		}

		// Check RTDB ownerStatus & heartbeat promptly whenever heartbeat is >35s old
		if room.LastHeartbeatAt == nil || now.Sub(*room.LastHeartbeatAt) > partyJoinStaleCheckWindow || isPartyRoomStale(&room, now) {
			closed, _, _ := evaluateAndCloseIfStale(ctx, &room, now)
			if closed {
				c.JSON(http.StatusGone, gin.H{"error": "This party room has ended.", "code": "ROOM_ENDED"})
				return
			}
		}
	}

	zegoAppID, zegoSecret, _, err := resolveOrRotateZegoKey(ctx, roomID, room.ZegoAppID, isOwner)
	if err != nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{
			"error": "Voice server configuration changed. Please wait for the host to reconnect.",
			"code":  "ZEGO_KEY_ROTATED",
		})
		return
	}
	room.ZegoAppID = zegoAppID

	profileSnap := buildPartyProfileSnapshot(user, room.SessionID, nowMs)
	if err := config.RealtimeDBClient.NewRef("party_rooms/"+roomID+"/profiles/"+user.UID).Set(ctx, profileSnap); err != nil {
		log.Printf("GetPartyToken RTDB profile snapshot failed (roomId=%s, uid=%s): %v\n", roomID, user.UID, err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to prepare room session"})
		return
	}

	token, err := generatePartyZegoToken(zegoAppID, user.UID, room.RoomID, zegoSecret, partyZegoTokenTTLSeconds)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to generate voice token"})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"room": room,
		"zego": gin.H{
			"appId":  zegoAppID,
			"token":  token,
			"userId": user.UID,
			"roomId": room.RoomID,
		},
		"serverTimeMs": nowMs,
	})
}

// POST /api/v1/party/end (Protected - Owner only)
func EndPartyRoom(c *gin.Context) {
	if config.FirestoreClient == nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Database service unavailable"})
		return
	}

	_, user, ok := loadActiveUserForSettings(c)
	if !ok {
		return
	}

	var req struct {
		RoomID string `json:"roomId"`
	}
	_ = c.ShouldBindJSON(&req)

	roomID := strings.TrimSpace(req.RoomID)
	if roomID == "" {
		roomID = user.UserID
	}
	if !nineDigitUserIDRegex.MatchString(roomID) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid room ID"})
		return
	}

	ctx := c.Request.Context()
	roomSnap, err := config.FirestoreClient.Collection("party_rooms").Doc(roomID).Get(ctx)
	if err != nil {
		if status.Code(err) == codes.NotFound {
			c.JSON(http.StatusOK, gin.H{"ended": true, "roomId": roomID})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Database error"})
		return
	}

	var room models.PartyRoom
	if err := roomSnap.DataTo(&room); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to read party room"})
		return
	}
	if room.OwnerUID != user.UID {
		c.JSON(http.StatusForbidden, gin.H{"error": "Only the room owner can end this party room."})
		return
	}

	if _, err := closePartyRoom(ctx, roomID, "owner_ended", true); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to end party room"})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"ended":  true,
		"roomId": roomID,
	})
}

// POST /api/v1/party/heartbeat (Protected - Owner only, serverless-safe sync, ghost seat cleanup & ephemeral chat trim)
func PartyHeartbeat(c *gin.Context) {
	if config.FirestoreClient == nil || config.RealtimeDBClient == nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Database services unavailable"})
		return
	}

	_, user, ok := loadActiveUserForSettings(c)
	if !ok {
		return
	}

	var req struct {
		RoomID    string `json:"roomId"`
		SessionID string `json:"sessionId"`
	}
	_ = c.ShouldBindJSON(&req)

	roomID := strings.TrimSpace(req.RoomID)
	if roomID == "" {
		roomID = user.UserID
	}
	if !nineDigitUserIDRegex.MatchString(roomID) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid room ID"})
		return
	}
	if roomID != user.UserID {
		c.JSON(http.StatusForbidden, gin.H{"error": "Only the room owner can send heartbeats."})
		return
	}

	ctx := c.Request.Context()
	now := time.Now().UTC()
	nowMs := now.UnixMilli()

	roomRTDBRef := config.RealtimeDBClient.NewRef("party_rooms/" + roomID)

	var presenceMap map[string]models.PartyPresenceState
	if err := roomRTDBRef.Child("presence").Get(ctx, &presenceMap); err != nil {
		log.Printf("PartyHeartbeat RTDB presence read failed (roomId=%s): %v\n", roomID, err)
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "Unable to read live room presence"})
		return
	}

	var seatsMap map[string]models.PartySeatState
	if err := roomRTDBRef.Child("seats").Get(ctx, &seatsMap); err != nil {
		log.Printf("PartyHeartbeat RTDB seats read failed (roomId=%s): %v\n", roomID, err)
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "Unable to read live room seats"})
		return
	}

	var seatMissingMap map[string]int64
	_ = roomRTDBRef.Child("seat_missing").Get(ctx, &seatMissingMap)

	onlineUIDs := make(map[string]bool, len(presenceMap))
	memberCount := 0
	for uid, p := range presenceMap {
		if uid != "" && p.UID != "" {
			onlineUIDs[uid] = true
			memberCount++
		}
	}
	if memberCount < 1 {
		memberCount = 1
	}

	// Auto-evict ghost seated guests (disconnected >25s across consecutive heartbeats without harming 1-2s network blips)
	ghostUpdates := make(map[string]interface{})
	activeSeatedGuests := make(map[string]bool)
	for seatKey, seat := range seatsMap {
		if seat.UID == "" || seat.UID == user.UID || seat.SeatNumber < 2 {
			continue
		}
		activeSeatedGuests[seat.UID] = true
		if onlineUIDs[seat.UID] {
			if _, wasMissing := seatMissingMap[seat.UID]; wasMissing {
				ghostUpdates["seat_missing/"+seat.UID] = nil
			}
			continue
		}

		firstMissingMs := seatMissingMap[seat.UID]
		if firstMissingMs <= 0 {
			ghostUpdates["seat_missing/"+seat.UID] = nowMs
			continue
		}
		if nowMs-firstMissingMs >= partyGhostSeatEvictMs {
			ghostUpdates["seats/"+seatKey] = map[string]interface{}{
				"seatNumber": seat.SeatNumber,
				"locked":     seat.Locked,
				"giftCount":  0,
			}
			ghostUpdates["user_seat/"+seat.UID] = nil
			ghostUpdates["seat_missing/"+seat.UID] = nil
			ghostUpdates["seat_reactions/"+seatKey] = nil
			seatsMap[seatKey] = models.PartySeatState{
				SeatNumber: seat.SeatNumber,
				Locked:     seat.Locked,
				GiftCount:  0,
			}
		}
	}
	for missingUID := range seatMissingMap {
		if !activeSeatedGuests[missingUID] {
			ghostUpdates["seat_missing/"+missingUID] = nil
		}
	}

	roomRef := config.FirestoreClient.Collection("party_rooms").Doc(roomID)
	geoRef := config.FirestoreClient.Collection("party_room_geo").Doc(roomID)

	var (
		errStatus     int
		errMsg        string
		errCode       string
		sessionID     string
		seatedCount   int
		activityScore int64
	)

	txErr := config.FirestoreClient.RunTransaction(ctx, func(ctx context.Context, tx *firestore.Transaction) error {
		errStatus = 0
		errMsg = ""
		errCode = ""

		snap, err := tx.Get(roomRef)
		if err != nil {
			if status.Code(err) == codes.NotFound {
				errStatus = http.StatusNotFound
				errCode = "ROOM_NOT_FOUND"
				errMsg = "Party room not found"
				return nil
			}
			return err
		}

		var room models.PartyRoom
		if err := snap.DataTo(&room); err != nil {
			return err
		}
		if room.OwnerUID != user.UID {
			errStatus = http.StatusForbidden
			errMsg = "Only the room owner can send heartbeats."
			return nil
		}
		if !room.IsActive || room.SessionID == "" {
			errStatus = http.StatusGone
			errCode = "ROOM_ENDED"
			errMsg = "This party room has ended."
			return nil
		}
		if req.SessionID != "" && req.SessionID != room.SessionID {
			errStatus = http.StatusConflict
			errCode = "SESSION_MISMATCH"
			errMsg = "Party room session has changed."
			return nil
		}

		sessionID = room.SessionID
		layout := room.SeatLayout
		if layout != models.PartyLayoutNine {
			layout = models.PartyLayoutSix
		}

		seatedAvatars := make([]models.PartySeatedAvatar, 0, layout)
		for _, seat := range seatsMap {
			if seat.UID == "" || seat.SeatNumber < 1 || seat.SeatNumber > layout {
				continue
			}
			seatedAvatars = append(seatedAvatars, models.PartySeatedAvatar{
				SeatNumber: seat.SeatNumber,
				UID:        seat.UID,
				AvatarUrl:  seat.AvatarUrl,
				IsOwner:    seat.IsOwner || seat.UID == room.OwnerUID,
			})
		}
		sort.Slice(seatedAvatars, func(i, j int) bool {
			return seatedAvatars[i].SeatNumber < seatedAvatars[j].SeatNumber
		})

		seatedCount = len(seatedAvatars)
		seatDiffs := countSeatOccupancyDiffs(room.SeatedAvatars, seatedAvatars)
		nextSeatEvents := room.SeatEventCount + seatDiffs
		activityScore = computePartyActivityScore(nextSeatEvents, room.GameEventCount, room.GiftEventCount, room.GiftCoinsTotal)

		lastActivityAt := room.LastActivityAt
		if seatDiffs > 0 || memberCount != room.MemberCount || lastActivityAt.IsZero() {
			lastActivityAt = now
		}

		if err := tx.Update(roomRef, []firestore.Update{
			{Path: "memberCount", Value: memberCount},
			{Path: "seatedCount", Value: seatedCount},
			{Path: "seatedAvatars", Value: seatedAvatars},
			{Path: "seatEventCount", Value: nextSeatEvents},
			{Path: "activityScore", Value: activityScore},
			{Path: "lastActivityAt", Value: lastActivityAt},
			{Path: "lastHeartbeatAt", Value: now},
			{Path: "updatedAt", Value: now},
		}); err != nil {
			return err
		}

		if err := tx.Set(geoRef, buildPartyGeoDoc(roomID, user, true, now)); err != nil {
			return err
		}
		return nil
	})
	if txErr != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to update room heartbeat"})
		return
	}
	if errStatus != 0 {
		resp := gin.H{"error": errMsg}
		if errCode != "" {
			resp["code"] = errCode
		}
		c.JSON(errStatus, resp)
		return
	}

	rtdbUpdates := map[string]interface{}{
		"meta/lastHeartbeatAt": nowMs,
		"ownerStatus": models.PartyOwnerStatus{
			Online:    true,
			LastSeen:  nowMs,
			OfflineAt: 0,
			SessionID: sessionID,
		},
	}
	for k, v := range ghostUpdates {
		rtdbUpdates[k] = v
	}
	_ = roomRTDBRef.Update(ctx, rtdbUpdates)

	trimOldPartyChat(ctx, roomID, nowMs)
	trimOldPartyGiftEvents(ctx, roomID, nowMs)

	c.JSON(http.StatusOK, gin.H{
		"ok":            true,
		"memberCount":   memberCount,
		"seatedCount":   seatedCount,
		"activityScore": activityScore,
		"serverTimeMs":  nowMs,
	})
}

// POST /api/v1/party/verify-or-close (Protected - On-demand timestamp check for offline owner cleanup)
func VerifyOrClosePartyRoom(c *gin.Context) {
	if config.FirestoreClient == nil || config.RealtimeDBClient == nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Database services unavailable"})
		return
	}

	_, _, ok := loadActiveUserForSettings(c)
	if !ok {
		return
	}

	var req struct {
		RoomID string `json:"roomId" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Valid roomId is required"})
		return
	}
	roomID := strings.TrimSpace(req.RoomID)
	if !nineDigitUserIDRegex.MatchString(roomID) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid room ID"})
		return
	}

	ctx := c.Request.Context()
	now := time.Now().UTC()

	snap, err := config.FirestoreClient.Collection("party_rooms").Doc(roomID).Get(ctx)
	if err != nil {
		if status.Code(err) == codes.NotFound {
			c.JSON(http.StatusOK, gin.H{"roomId": roomID, "isActive": false, "closedNow": false})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Database error"})
		return
	}

	var room models.PartyRoom
	if err := snap.DataTo(&room); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to read party room"})
		return
	}

	if !room.IsActive {
		c.JSON(http.StatusOK, gin.H{"roomId": roomID, "isActive": false, "closedNow": false})
		return
	}

	closed, remainingMs, reason := evaluateAndCloseIfStale(ctx, &room, now)
	resp := gin.H{
		"roomId":       roomID,
		"isActive":     !closed,
		"closedNow":    closed,
		"serverTimeMs": now.UnixMilli(),
	}
	if remainingMs > 0 {
		resp["remainingMs"] = remainingMs
	}
	if reason != "" {
		resp["reason"] = reason
	}
	c.JSON(http.StatusOK, resp)
}

// POST /api/v1/party/rotate-zego (Protected - Owner only, re-pins active room to current ZEGO_APP_ID)
func RotatePartyZego(c *gin.Context) {
	if config.FirestoreClient == nil || config.RealtimeDBClient == nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Database services unavailable"})
		return
	}
	if !config.Zego.Configured {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "ZegoCloud not configured"})
		return
	}

	_, user, ok := loadActiveUserForSettings(c)
	if !ok {
		return
	}

	var req struct {
		RoomID string `json:"roomId"`
	}
	_ = c.ShouldBindJSON(&req)
	roomID := strings.TrimSpace(req.RoomID)
	if roomID == "" {
		roomID = user.UserID
	}
	if !nineDigitUserIDRegex.MatchString(roomID) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid room ID"})
		return
	}

	ctx := c.Request.Context()
	now := time.Now().UTC()

	snap, err := config.FirestoreClient.Collection("party_rooms").Doc(roomID).Get(ctx)
	if err != nil {
		if status.Code(err) == codes.NotFound {
			c.JSON(http.StatusNotFound, gin.H{"error": "Party room not found"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Database error"})
		return
	}

	var room models.PartyRoom
	if err := snap.DataTo(&room); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to read party room"})
		return
	}
	if room.OwnerUID != user.UID {
		c.JSON(http.StatusForbidden, gin.H{"error": "Only the room owner can rotate voice keys."})
		return
	}
	if !room.IsActive {
		c.JSON(http.StatusGone, gin.H{"error": "This party room has ended.", "code": "ROOM_ENDED"})
		return
	}

	if _, err := config.FirestoreClient.Collection("party_rooms").Doc(roomID).Update(ctx, []firestore.Update{
		{Path: "zegoAppId", Value: config.Zego.AppID},
		{Path: "updatedAt", Value: now},
	}); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to update room voice config"})
		return
	}
	_ = config.RealtimeDBClient.NewRef("party_rooms/"+roomID+"/meta/zegoAppId").Set(ctx, config.Zego.AppID)

	token, err := generatePartyZegoToken(config.Zego.AppID, user.UID, roomID, config.Zego.ServerSecret, partyZegoTokenTTLSeconds)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to generate voice token"})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"zego": gin.H{
			"appId":  config.Zego.AppID,
			"token":  token,
			"userId": user.UID,
			"roomId": roomID,
		},
		"serverTimeMs": now.UnixMilli(),
	})
}

// GET /api/v1/party/nearby (Protected - Returns strictly sorted live roomIds; zero lat/lng/city/distance exposed)
func GetNearbyPartyRooms(c *gin.Context) {
	if config.FirestoreClient == nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Database service unavailable"})
		return
	}

	_, user, ok := loadActiveUserForSettings(c)
	if !ok {
		return
	}

	ctx := c.Request.Context()
	now := time.Now().UTC()
	staleAfter := models.PartyHeartbeatStaleAfter + models.PartyOwnerOfflineGrace
	hasCallerLoc := hasValidCoords(user.Lat, user.Lng)

	// Filter out rooms hosted by users the caller has blocked (max 10 docs)
	blockedOwners := make(map[string]bool)
	if bDocs, bErr := config.FirestoreClient.Collection("users").Doc(user.UID).
		Collection("blocked_users").Limit(maxBlockedUsers).Documents(ctx).GetAll(); bErr == nil {
		for _, d := range bDocs {
			if d != nil && d.Ref != nil {
				blockedOwners[d.Ref.ID] = true
			}
		}
	}

	iter := config.FirestoreClient.Collection("party_room_geo").
		Where("isActive", "==", true).
		Limit(partyMaxNearbyResults).
		Documents(ctx)
	defer iter.Stop()

	type geoEntry struct {
		roomID      string
		hasLocation bool
		distanceKm  float64
		updatedAt   time.Time
	}

	entries := make([]geoEntry, 0, 32)
	for {
		doc, err := iter.Next()
		if err == iterator.Done {
			break
		}
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to load nearby rooms"})
			return
		}
		var geo models.PartyRoomGeo
		if err := doc.DataTo(&geo); err != nil || geo.RoomID == "" {
			continue
		}
		if geo.OwnerUID != "" && blockedOwners[geo.OwnerUID] {
			continue
		}
		// Skip stale dead rooms whose owner heartbeat expired
		if geo.UpdatedAt.IsZero() || now.Sub(geo.UpdatedAt) > staleAfter {
			continue
		}

		entry := geoEntry{
			roomID:      geo.RoomID,
			hasLocation: geo.HasLocation && hasValidCoords(geo.Lat, geo.Lng),
			updatedAt:   geo.UpdatedAt,
		}
		if hasCallerLoc && entry.hasLocation {
			entry.distanceKm = haversineKm(user.Lat, user.Lng, geo.Lat, geo.Lng)
		}
		entries = append(entries, entry)
	}

	sort.Slice(entries, func(i, j int) bool {
		if hasCallerLoc {
			if entries[i].hasLocation != entries[j].hasLocation {
				return entries[i].hasLocation
			}
			if entries[i].hasLocation && entries[j].hasLocation {
				if entries[i].distanceKm != entries[j].distanceKm {
					return entries[i].distanceKm < entries[j].distanceKm
				}
			}
		}
		return entries[i].updatedAt.After(entries[j].updatedAt)
	})

	roomIDs := make([]string, 0, len(entries))
	for _, e := range entries {
		roomIDs = append(roomIDs, e.roomID)
	}

	c.JSON(http.StatusOK, gin.H{
		"roomIds":           roomIDs,
		"hasCallerLocation": hasCallerLoc,
		"serverTimeMs":      now.UnixMilli(),
	})
}

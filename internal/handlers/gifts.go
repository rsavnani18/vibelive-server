package handlers

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"cloud.google.com/go/firestore"
	"firebase.google.com/go/v4/db"
	"github.com/gin-gonic/gin"
	"github.com/rsavnani18/vibelive-server/internal/config"
	"github.com/rsavnani18/vibelive-server/internal/ledger"
	"github.com/rsavnani18/vibelive-server/internal/levels"
	"github.com/rsavnani18/vibelive-server/internal/models"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const (
	partyGiftMaxRecipients  = 8
	partyGiftEventRetention = int64(2 * 60 * 1000)
	partyGiftMaxTrimBatch   = 120
)

type PartyGiftCatalogItem struct {
	ID        string  `json:"id"`
	Name      string  `json:"name"`
	Format    string  `json:"format"` // "svga" | "mp4"
	ThumbURL  string  `json:"thumbUrl"`
	MediaURL  string  `json:"mediaUrl"`
	SoundURL  string  `json:"soundUrl,omitempty"`
	Diamonds  int64   `json:"diamonds"`
	Opacity   float64 `json:"opacity"`
	BlendMode string  `json:"blendMode"` // "normal" | "screen"
	Fit       string  `json:"fit"`       // "cover" | "contain"
}

type PartyGiftEvent struct {
	EventID         string   `json:"eventId"`
	SessionID       string   `json:"sessionId"`
	GiftID          string   `json:"giftId"`
	GiftName        string   `json:"giftName"`
	Format          string   `json:"format"`
	ThumbURL        string   `json:"thumbUrl"`
	MediaURL        string   `json:"mediaUrl"`
	SoundURL        string   `json:"soundUrl,omitempty"`
	Diamonds        int64    `json:"diamonds"`
	TotalDiamonds   int64    `json:"totalDiamonds"`
	Opacity         float64  `json:"opacity"`
	BlendMode       string   `json:"blendMode"`
	Fit             string   `json:"fit"`
	SenderUID       string   `json:"senderUid"`
	SenderName      string   `json:"senderName"`
	SenderAvatarURL string   `json:"senderAvatarUrl"`
	RecipientUIDs   []string `json:"recipientUids"`
	RecipientNames  []string `json:"recipientNames"`
	RecipientCount  int      `json:"recipientCount"`
	CreatedAt       int64    `json:"createdAt"`
}

// Authoritative server-side Gift Catalog (CDN-hosted assets, no category/premium tags)
var partyGiftCatalog = []PartyGiftCatalogItem{
	{
		ID:        "starry_love",
		Name:      "Starry Love",
		Format:    "svga",
		ThumbURL:  "https://ik.imagekit.io/sifi5k0yk6/vibelive/gifts-cdn/starry%20love/starry-love-thumbnail.webp?updatedAt=1797760052596",
		MediaURL:  "https://ik.imagekit.io/sifi5k0yk6/vibelive/gifts-cdn/starry%20love/starry-love.svga?updatedAt=1797760070152",
		SoundURL:  "https://ik.imagekit.io/sifi5k0yk6/vibelive/gifts-cdn/starry%20love/starry-love-sound.mp3?updatedAt=1797760060896",
		Diamonds:  7000,
		Opacity:   1.0,
		BlendMode: "normal",
		Fit:       "contain",
	},
	{
		ID:        "sky_love",
		Name:      "Sky Love",
		Format:    "svga",
		ThumbURL:  "https://ik.imagekit.io/sifi5k0yk6/vibelive/gifts-cdn/sky%20love/sky-love-thumbnail.webp?updatedAt=1797759985163",
		MediaURL:  "https://ik.imagekit.io/sifi5k0yk6/vibelive/gifts-cdn/sky%20love/sky-love.svga?updatedAt=1797760003412",
		SoundURL:  "https://ik.imagekit.io/sifi5k0yk6/vibelive/gifts-cdn/sky%20love/sky-love-sound.mp3?updatedAt=1797760002435",
		Diamonds:  7000,
		Opacity:   1.0,
		BlendMode: "normal",
		Fit:       "contain",
	},
	{
		ID:        "heart_hunter",
		Name:      "Heart Hunter",
		Format:    "mp4",
		ThumbURL:  "https://ik.imagekit.io/sifi5k0yk6/vibelive/gifts-cdn/mp4/heart-hunter-thumbnail.webp",
		MediaURL:  "https://ik.imagekit.io/sifi5k0yk6/vibelive/gifts-cdn/mp4/heart-hunter.mp4?updatedAt=1797763529950",
		Diamonds:  15000,
		Opacity:   0.82,
		BlendMode: "normal",
		Fit:       "cover",
	},
}

func findPartyGift(id string) (PartyGiftCatalogItem, bool) {
	cleanID := strings.TrimSpace(id)
	for _, g := range partyGiftCatalog {
		if g.ID == cleanID {
			return g, true
		}
	}
	return PartyGiftCatalogItem{}, false
}

func generateGiftEventID() string {
	b := make([]byte, 12)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("gf_%d", time.Now().UTC().UnixNano())
	}
	return "gf_" + hex.EncodeToString(b)
}

func sanitizeGiftRefID(raw string) string {
	cleaned := strings.TrimSpace(raw)
	cleaned = strings.ReplaceAll(cleaned, "/", "_")
	if len(cleaned) > 64 {
		cleaned = cleaned[:64]
	}
	return cleaned
}

func readFirestoreInt64(data map[string]interface{}, key string) int64 {
	if data == nil {
		return 0
	}
	raw, ok := data[key]
	if !ok || raw == nil {
		return 0
	}
	switch v := raw.(type) {
	case int64:
		return v
	case int:
		return int64(v)
	case float64:
		return int64(v)
	default:
		return 0
	}
}

func trimOldPartyGiftEvents(ctx context.Context, roomID string, nowMs int64) {
	if config.RealtimeDBClient == nil {
		return
	}
	cutoffMs := nowMs - partyGiftEventRetention
	eventsRef := config.RealtimeDBClient.NewRef("party_rooms/" + roomID + "/gift_events")

	nodes, err := eventsRef.OrderByChild("createdAt").EndAt(cutoffMs).LimitToFirst(partyGiftMaxTrimBatch).GetOrdered(ctx)
	if err != nil || len(nodes) == 0 {
		return
	}

	deletes := make(map[string]interface{}, len(nodes))
	for _, n := range nodes {
		deletes[n.Key()] = nil
	}
	if err := eventsRef.Update(ctx, deletes); err != nil {
		log.Printf("trimOldPartyGiftEvents delete failed (roomId=%s): %v\n", roomID, err)
	}
}

// GET /api/v1/gifts/catalog (Protected - Returns authoritative gift catalog & caller's live wallet balance)
func GetGiftCatalog(c *gin.Context) {
	_, user, ok := loadActiveUserForSettings(c)
	if !ok {
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"gifts":         partyGiftCatalog,
		"walletBalance": user.WalletBalance,
	})
}

// POST /api/v1/party/gift/send (Protected - Atomic diamonds debit, beans credit, 1 animation event & per-recipient chat messages)
func SendPartyGift(c *gin.Context) {
	if config.FirestoreClient == nil || config.RealtimeDBClient == nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Database services unavailable"})
		return
	}

	_, sender, ok := loadActiveUserForSettings(c)
	if !ok {
		return
	}
	if !sender.IsProfileComplete {
		c.JSON(http.StatusForbidden, gin.H{"error": "Please complete your profile first."})
		return
	}

	var req struct {
		RoomID        string   `json:"roomId" binding:"required"`
		GiftID        string   `json:"giftId" binding:"required"`
		RecipientUIDs []string `json:"recipientUids" binding:"required"`
		RequestID     string   `json:"requestId"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid gift request"})
		return
	}

	roomID := strings.TrimSpace(req.RoomID)
	if !nineDigitUserIDRegex.MatchString(roomID) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid room ID"})
		return
	}

	gift, exists := findPartyGift(req.GiftID)
	if !exists || gift.Diamonds <= 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Selected gift is unavailable"})
		return
	}

	// Deduplicate recipients and strictly forbid self-gifting
	uniqueUIDs := make([]string, 0, len(req.RecipientUIDs))
	seenUID := make(map[string]bool, len(req.RecipientUIDs))
	for _, rawUID := range req.RecipientUIDs {
		uid := strings.TrimSpace(rawUID)
		if uid == "" {
			continue
		}
		if uid == sender.UID {
			c.JSON(http.StatusBadRequest, gin.H{"error": "You cannot send a gift to yourself."})
			return
		}
		if !seenUID[uid] {
			seenUID[uid] = true
			uniqueUIDs = append(uniqueUIDs, uid)
		}
	}

	if len(uniqueUIDs) == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Select at least one seated user to send a gift."})
		return
	}
	if len(uniqueUIDs) > partyGiftMaxRecipients {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Too many recipients selected."})
		return
	}

	ctx := c.Request.Context()
	roomRTDBRef := config.RealtimeDBClient.NewRef("party_rooms/" + roomID)

	var seatsMap map[string]models.PartySeatState
	if err := roomRTDBRef.Child("seats").Get(ctx, &seatsMap); err != nil {
		log.Printf("SendPartyGift RTDB seats read failed (roomId=%s): %v\n", roomID, err)
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "Unable to verify seated users"})
		return
	}

	type seatedRecipient struct {
		UID        string
		UserID     string
		Username   string
		SeatKey    string
		SeatNumber int
		NewCharm   int
	}

	uidToSeat := make(map[string]seatedRecipient, len(seatsMap))
	for seatKey, seat := range seatsMap {
		if seat.UID == "" || seat.SeatNumber < 1 {
			continue
		}
		uidToSeat[seat.UID] = seatedRecipient{
			UID:        seat.UID,
			UserID:     seat.UserID,
			Username:   sanitizeDisplayText(seat.Username),
			SeatKey:    seatKey,
			SeatNumber: seat.SeatNumber,
		}
	}

	recipients := make([]seatedRecipient, 0, len(uniqueUIDs))
	for _, uid := range uniqueUIDs {
		rec, seated := uidToSeat[uid]
		if !seated {
			c.JSON(http.StatusConflict, gin.H{
				"error": "One or more selected users are no longer seated.",
				"code":  "RECIPIENT_NOT_SEATED",
			})
			return
		}
		if rec.Username == "" {
			rec.Username = "User"
		}
		recipients = append(recipients, rec)
	}

	totalCost := gift.Diamonds * int64(len(recipients))
	cleanRef := sanitizeGiftRefID(req.RequestID)
	if cleanRef == "" {
		cleanRef = generateGiftEventID()
	}

	senderName := sanitizeDisplayText(sender.Username)
	if senderName == "" {
		senderName = "User"
	}
	senderAvatar := normalizePartyAvatar(sender)

	recipientUIDs := make([]string, len(recipients))
	recipientNames := make([]string, len(recipients))
	for i, rec := range recipients {
		recipientUIDs[i] = rec.UID
		recipientNames[i] = rec.Username
	}
	recipientSummary := strings.Join(recipientNames, ", ")

	roomRef := config.FirestoreClient.Collection("party_rooms").Doc(roomID)
	senderRef := config.FirestoreClient.Collection("users").Doc(sender.UID)
	refDocRef := senderRef.Collection("ledger_refs").Doc("gift_" + cleanRef)

	var (
		errDuplicate    = errors.New("duplicate_gift_request")
		errRoomInactive = errors.New("room_inactive")
		errUserMissing  = errors.New("recipient_missing")
		finalWallet     int64
		finalRichLevel  int
		activeSessionID string
		now             time.Time
	)

	txErr := config.FirestoreClient.RunTransaction(ctx, func(ctx context.Context, tx *firestore.Transaction) error {
		// 1. ALL READS FIRST
		refSnap, rErr := tx.Get(refDocRef)
		if rErr == nil && refSnap.Exists() {
			return errDuplicate
		}
		if rErr != nil && status.Code(rErr) != codes.NotFound {
			return rErr
		}

		roomSnap, err := tx.Get(roomRef)
		if err != nil {
			if status.Code(err) == codes.NotFound {
				return errRoomInactive
			}
			return err
		}
		var room models.PartyRoom
		if err := roomSnap.DataTo(&room); err != nil {
			return err
		}
		if !room.IsActive || room.SessionID == "" {
			return errRoomInactive
		}

		senderSnap, err := tx.Get(senderRef)
		if err != nil {
			return err
		}
		senderData := senderSnap.Data()
		currentWallet := readFirestoreInt64(senderData, "walletBalance")
		if currentWallet < totalCost {
			return ledger.ErrInsufficientDiamonds
		}
		currentSentCoins := readFirestoreInt64(senderData, "totalSentCoins")

		recRefs := make([]*firestore.DocumentRef, len(recipients))
		recSnaps := make([]*firestore.DocumentSnapshot, len(recipients))
		for i, rec := range recipients {
			recRefs[i] = config.FirestoreClient.Collection("users").Doc(rec.UID)
			snap, sErr := tx.Get(recRefs[i])
			if sErr != nil {
				if status.Code(sErr) == codes.NotFound {
					return errUserMissing
				}
				return sErr
			}
			recSnaps[i] = snap
		}

		// 2. ALL WRITES
		now = time.Now().UTC()
		nextWallet := currentWallet - totalCost
		nextSentCoins := currentSentCoins + totalCost
		nextRichLevel := levels.CalculateLevel(nextSentCoins)

		senderLedgerRef := senderRef.Collection("diamond_ledger").NewDoc()
		senderEntry := ledger.LedgerEntry{
			ID:           senderLedgerRef.ID,
			Direction:    "debit",
			Type:         ledger.DiamondTxGiftSent,
			Title:        fmt.Sprintf("Sent %s", gift.Name),
			Subtitle:     fmt.Sprintf("To %s", recipientSummary),
			Amount:       totalCost,
			BalanceAfter: nextWallet,
			ReferenceID:  cleanRef,
			Meta: map[string]string{
				"roomId":         roomID,
				"giftId":         gift.ID,
				"giftName":       gift.Name,
				"recipientCount": fmt.Sprintf("%d", len(recipients)),
				"recipients":     recipientSummary,
			},
			CreatedAt: now,
		}
		if err := tx.Set(senderLedgerRef, senderEntry); err != nil {
			return err
		}
		if err := tx.Set(refDocRef, map[string]interface{}{
			"ledgerId":  senderLedgerRef.ID,
			"type":      ledger.DiamondTxGiftSent,
			"roomId":    roomID,
			"giftId":    gift.ID,
			"createdAt": now,
		}); err != nil {
			return err
		}
		if err := tx.Update(senderRef, []firestore.Update{
			{Path: "walletBalance", Value: nextWallet},
			{Path: "totalSentCoins", Value: nextSentCoins},
			{Path: "richLevel", Value: nextRichLevel},
			{Path: "updatedAt", Value: now},
		}); err != nil {
			return err
		}

		for i := range recipients {
			recData := recSnaps[i].Data()
			curBeans := readFirestoreInt64(recData, "earningsBalance")
			curReceived := readFirestoreInt64(recData, "totalReceivedCoins")
			nextBeans := curBeans + gift.Diamonds
			nextReceived := curReceived + gift.Diamonds
			nextCharm := levels.CalculateLevel(nextReceived)
			recipients[i].NewCharm = nextCharm

			if dbUser, ok := recData["username"].(string); ok && strings.TrimSpace(dbUser) != "" {
				recipients[i].Username = sanitizeDisplayText(dbUser)
			}

			beanLedgerRef := recRefs[i].Collection("bean_ledger").NewDoc()
			beanEntry := ledger.LedgerEntry{
				ID:           beanLedgerRef.ID,
				Direction:    "credit",
				Type:         ledger.BeanTxGiftReceived,
				Title:        fmt.Sprintf("Gift Received: %s", gift.Name),
				Subtitle:     fmt.Sprintf("From %s (ID: %s)", senderName, sender.UserID),
				Amount:       gift.Diamonds,
				BalanceAfter: nextBeans,
				ReferenceID:  cleanRef,
				Meta: map[string]string{
					"roomId":         roomID,
					"giftId":         gift.ID,
					"giftName":       gift.Name,
					"senderUsername": senderName,
					"senderUserId":   sender.UserID,
				},
				CreatedAt: now,
			}
			if err := tx.Set(beanLedgerRef, beanEntry); err != nil {
				return err
			}
			if err := tx.Update(recRefs[i], []firestore.Update{
				{Path: "earningsBalance", Value: nextBeans},
				{Path: "totalReceivedCoins", Value: nextReceived},
				{Path: "charmLevel", Value: nextCharm},
				{Path: "updatedAt", Value: now},
			}); err != nil {
				return err
			}
		}

		nextGiftCoinsTotal := room.GiftCoinsTotal + totalCost
		nextGiftEventCount := room.GiftEventCount + 1
		nextActivityScore := computePartyActivityScore(
			room.SeatEventCount,
			room.GameEventCount,
			nextGiftEventCount,
			nextGiftCoinsTotal,
		)
		if err := tx.Update(roomRef, []firestore.Update{
			{Path: "giftCoinsTotal", Value: nextGiftCoinsTotal},
			{Path: "giftEventCount", Value: nextGiftEventCount},
			{Path: "activityScore", Value: nextActivityScore},
			{Path: "lastActivityAt", Value: now},
			{Path: "updatedAt", Value: now},
		}); err != nil {
			return err
		}

		finalWallet = nextWallet
		finalRichLevel = nextRichLevel
		activeSessionID = room.SessionID
		return nil
	})

	if txErr != nil {
		switch {
		case errors.Is(txErr, ledger.ErrInsufficientDiamonds):
			c.JSON(http.StatusBadRequest, gin.H{
				"error": "Insufficient diamond balance.",
				"code":  "INSUFFICIENT_DIAMONDS",
			})
		case errors.Is(txErr, errDuplicate):
			c.JSON(http.StatusConflict, gin.H{
				"error": "Gift already processed.",
				"code":  "DUPLICATE_REQUEST",
			})
		case errors.Is(txErr, errRoomInactive):
			c.JSON(http.StatusGone, gin.H{
				"error": "This party room has ended.",
				"code":  "ROOM_ENDED",
			})
		case errors.Is(txErr, errUserMissing):
			c.JSON(http.StatusNotFound, gin.H{"error": "Recipient account not found."})
		default:
			log.Printf("SendPartyGift transaction failed (roomId=%s, sender=%s): %v\n", roomID, sender.UID, txErr)
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to send gift. Please try again."})
		}
		return
	}

	nowMs := now.UnixMilli()

	// Refresh names from authoritative Firestore snapshots
	for i, rec := range recipients {
		recipientNames[i] = rec.Username
	}

	// 1. Atomically increment each recipient's seat giftCount ONLY if the same user is still on that seat
	for _, rec := range recipients {
		targetRec := rec
		seatRef := roomRTDBRef.Child("seats/" + targetRec.SeatKey)
		if err := seatRef.Transaction(ctx, func(tn db.TransactionNode) (interface{}, error) {
			var seat map[string]interface{}
			if err := tn.Unmarshal(&seat); err != nil || seat == nil {
				return nil, nil
			}
			curUID, _ := seat["uid"].(string)
			if curUID != targetRec.UID {
				return seat, nil
			}
			curGift := readFirestoreInt64(seat, "giftCount")
			seat["giftCount"] = curGift + gift.Diamonds
			seat["charmLevel"] = targetRec.NewCharm
			return seat, nil
		}); err != nil {
			log.Printf("SendPartyGift seat giftCount tx failed (roomId=%s, seat=%s): %v\n", roomID, targetRec.SeatKey, err)
		}
	}

	// Keep RTDB profile snapshot levels in sync
	levelUpdates := map[string]interface{}{
		"profiles/" + sender.UID + "/richLevel": finalRichLevel,
	}
	if senderSeat, seated := uidToSeat[sender.UID]; seated {
		levelUpdates["seats/"+senderSeat.SeatKey+"/richLevel"] = finalRichLevel
	}
	for _, rec := range recipients {
		levelUpdates["profiles/"+rec.UID+"/charmLevel"] = rec.NewCharm
	}
	_ = roomRTDBRef.Update(ctx, levelUpdates)

	// 2. Broadcast ONE animation event for the room (even when multiple recipients are selected)
	eventID := generateGiftEventID()
	giftEvent := PartyGiftEvent{
		EventID:         eventID,
		SessionID:       activeSessionID,
		GiftID:          gift.ID,
		GiftName:        gift.Name,
		Format:          gift.Format,
		ThumbURL:        gift.ThumbURL,
		MediaURL:        gift.MediaURL,
		SoundURL:        gift.SoundURL,
		Diamonds:        gift.Diamonds,
		TotalDiamonds:   totalCost,
		Opacity:         gift.Opacity,
		BlendMode:       gift.BlendMode,
		Fit:             gift.Fit,
		SenderUID:       sender.UID,
		SenderName:      senderName,
		SenderAvatarURL: senderAvatar,
		RecipientUIDs:   recipientUIDs,
		RecipientNames:  recipientNames,
		RecipientCount:  len(recipients),
		CreatedAt:       nowMs,
	}
	if _, err := roomRTDBRef.Child("gift_events").Push(ctx, giftEvent); err != nil {
		log.Printf("SendPartyGift RTDB gift_events push failed (roomId=%s): %v\n", roomID, err)
	}

	// 3. Push SEPARATE chat messages for each recipient
	chatRef := roomRTDBRef.Child("chat")
	for i, rec := range recipients {
		chatMsg := models.PartyChatMessage{
			Type:            "gift",
			SessionID:       activeSessionID,
			SenderUID:       sender.UID,
			SenderUserID:    sender.UserID,
			SenderName:      senderName,
			SenderRichLevel: finalRichLevel,
			Text:            fmt.Sprintf("%s sent %s to %s", senderName, gift.Name, rec.Username),
			GiftName:        gift.Name,
			GiftCount:       1,
			GiftCoins:       gift.Diamonds,
			TargetName:      rec.Username,
			CreatedAt:       nowMs + int64(i),
		}
		if _, err := chatRef.Push(ctx, chatMsg); err != nil {
			log.Printf("SendPartyGift RTDB chat push failed (roomId=%s, target=%s): %v\n", roomID, rec.UID, err)
		}
	}

	c.JSON(http.StatusOK, gin.H{
		"ok":             true,
		"eventId":        eventID,
		"giftId":         gift.ID,
		"giftName":       gift.Name,
		"totalCost":      totalCost,
		"walletBalance":  finalWallet,
		"richLevel":      finalRichLevel,
		"recipientUids":  recipientUIDs,
		"recipientNames": recipientNames,
		"serverTimeMs":   nowMs,
	})
}

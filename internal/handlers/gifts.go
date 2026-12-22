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
	"sync"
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
	partyGiftEventRetention = int64(60 * 1000) // Auto-clear stale active gift after 60s on heartbeat
)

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

// trimOldPartyGiftEvents clears the single live gift slot if it is older than 60s.
func trimOldPartyGiftEvents(ctx context.Context, roomID string, nowMs int64) {
	if config.RealtimeDBClient == nil {
		return
	}
	curRef := config.RealtimeDBClient.NewRef("party_rooms/" + roomID + "/gift_events/current")
	var cur PartyGiftEvent
	if err := curRef.Get(ctx, &cur); err != nil || cur.EventID == "" {
		return
	}
	if cur.CreatedAt > 0 && nowMs-cur.CreatedAt > partyGiftEventRetention {
		if err := curRef.Set(ctx, nil); err != nil {
			log.Printf("trimOldPartyGiftEvents clear failed (roomId=%s): %v\n", roomID, err)
		}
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

// POST /api/v1/party/gift/send (Protected - Atomic diamonds debit, beans credit, Gift Wall & Star Fans update, instant RTDB broadcast)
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
		recGiftRefs := make([]*firestore.DocumentRef, len(recipients))
		recGiftCounts := make([]int64, len(recipients))
		recFanRefs := make([]*firestore.DocumentRef, len(recipients))
		recFanDiamonds := make([]int64, len(recipients))
		recFanGifts := make([]int64, len(recipients))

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

			// Read recipient's existing gift wall counter for this gift
			recGiftRefs[i] = recRefs[i].Collection("received_gifts").Doc(gift.ID)
			if gSnap, gErr := tx.Get(recGiftRefs[i]); gErr == nil && gSnap.Exists() {
				recGiftCounts[i] = readFirestoreInt64(gSnap.Data(), "count")
			} else if gErr != nil && status.Code(gErr) != codes.NotFound {
				return gErr
			}

			// Read recipient's existing Star Fan record for this sender
			recFanRefs[i] = recRefs[i].Collection("star_fans").Doc(sender.UID)
			if fSnap, fErr := tx.Get(recFanRefs[i]); fErr == nil && fSnap.Exists() {
				fData := fSnap.Data()
				recFanDiamonds[i] = readFirestoreInt64(fData, "totalDiamonds")
				recFanGifts[i] = readFirestoreInt64(fData, "giftsCount")
			} else if fErr != nil && status.Code(fErr) != codes.NotFound {
				return fErr
			}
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

			// Update Gift Wall count (thumbnail + total count only)
			if err := tx.Set(recGiftRefs[i], map[string]interface{}{
				"giftId":    gift.ID,
				"name":      gift.Name,
				"imageUrl":  gift.ThumbURL,
				"count":     recGiftCounts[i] + 1,
				"updatedAt": now,
			}, firestore.MergeAll); err != nil {
				return err
			}

			// Update Star Fans contributor total diamonds sent by this sender
			if err := tx.Set(recFanRefs[i], map[string]interface{}{
				"uid":           sender.UID,
				"username":      senderName,
				"avatarUrl":     senderAvatar,
				"richLevel":     nextRichLevel,
				"totalDiamonds": recFanDiamonds[i] + gift.Diamonds,
				"giftsCount":    recFanGifts[i] + 1,
				"updatedAt":     now,
			}, firestore.MergeAll); err != nil {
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

	nowMs := time.Now().UTC().UnixMilli()
	for i, rec := range recipients {
		recipientNames[i] = rec.Username
	}

	// 1. BROADCAST LIVE GIFT FIRST with RTDB native server timestamp
	eventID := generateGiftEventID()
	giftEventPayload := map[string]interface{}{
		"eventId":         eventID,
		"sessionId":       activeSessionID,
		"giftId":          gift.ID,
		"giftName":        gift.Name,
		"format":          gift.Format,
		"thumbUrl":        gift.ThumbURL,
		"mediaUrl":        gift.MediaURL,
		"diamonds":        gift.Diamonds,
		"totalDiamonds":   totalCost,
		"opacity":         gift.Opacity,
		"blendMode":       gift.BlendMode,
		"fit":             gift.Fit,
		"senderUid":       sender.UID,
		"senderName":      senderName,
		"senderAvatarUrl": senderAvatar,
		"recipientUids":   recipientUIDs,
		"recipientNames":  recipientNames,
		"recipientCount":  len(recipients),
		"createdAt":       map[string]interface{}{".sv": "timestamp"},
	}
	if gift.SoundURL != "" {
		giftEventPayload["soundUrl"] = gift.SoundURL
	}

	if err := roomRTDBRef.Child("gift_events/current").Set(ctx, giftEventPayload); err != nil {
		log.Printf("SendPartyGift RTDB gift_events/current set failed (roomId=%s): %v\n", roomID, err)
	}

	// 2. Run seat counters, level sync, and chat pushes concurrently
	var wg sync.WaitGroup

	for _, rec := range recipients {
		targetRec := rec
		wg.Add(1)
		go func() {
			defer wg.Done()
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
		}()
	}

	wg.Add(1)
	go func() {
		defer wg.Done()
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
	}()

	wg.Add(1)
	go func() {
		defer wg.Done()
		chatRef := roomRTDBRef.Child("chat")
		for _, rec := range recipients {
			chatPayload := map[string]interface{}{
				"type":            "gift",
				"sessionId":       activeSessionID,
				"senderUid":       sender.UID,
				"senderUserId":    sender.UserID,
				"senderName":      senderName,
				"senderRichLevel": finalRichLevel,
				"text":            fmt.Sprintf("%s sent %s to %s", senderName, gift.Name, rec.Username),
				"giftName":        gift.Name,
				"giftCount":       1,
				"giftCoins":       gift.Diamonds,
				"targetName":      rec.Username,
				"createdAt":       map[string]interface{}{".sv": "timestamp"},
			}
			if _, err := chatRef.Push(ctx, chatPayload); err != nil {
				log.Printf("SendPartyGift RTDB chat push failed (roomId=%s, target=%s): %v\n", roomID, rec.UID, err)
			}
		}
	}()

	wg.Wait()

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

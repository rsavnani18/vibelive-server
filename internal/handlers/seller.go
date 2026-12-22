package handlers

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"cloud.google.com/go/firestore"
	"github.com/gin-gonic/gin"
	"github.com/rsavnani18/vibelive-server/internal/config"
	"github.com/rsavnani18/vibelive-server/internal/ledger"
	"github.com/rsavnani18/vibelive-server/internal/levels"
	"github.com/rsavnani18/vibelive-server/internal/models"
	"github.com/rsavnani18/vibelive-server/internal/notifications"
	"google.golang.org/api/iterator"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const (
	sellersCollection      = "sellers"
	sellerMaxTransfer      = int64(50_000_000) // 5 Crore max per transfer
	sellerTransferPerMin   = 25
	systemMessagesRTDBRoot = "system_messages"
	systemInboxRTDBRoot    = "system_inbox"
)

var sellerRateTracker = make(map[string]ipRateEntry)

type SellerProfileDoc struct {
	UID              string    `firestore:"uid" json:"uid"`
	UserID           string    `firestore:"userId" json:"userId"`
	Username         string    `firestore:"username" json:"username"`
	AvatarUrl        string    `firestore:"avatarUrl" json:"avatarUrl"`
	IsSeller         bool      `firestore:"isSeller" json:"isSeller"`
	SellerBalance    int64     `firestore:"sellerBalance" json:"sellerBalance"`
	TotalTransferred int64     `firestore:"totalTransferred" json:"totalTransferred"`
	TransferCount    int64     `firestore:"transferCount" json:"transferCount"`
	CreatedAt        time.Time `firestore:"createdAt" json:"createdAt"`
	UpdatedAt        time.Time `firestore:"updatedAt" json:"updatedAt"`
}

type SellerLedgerEntry struct {
	ID                 string    `firestore:"-" json:"id"`
	Direction          string    `firestore:"direction" json:"direction"` // "debit"
	Type               string    `firestore:"type" json:"type"`           // "seller_transfer"
	RecipientUID       string    `firestore:"recipientUid" json:"recipientUid"`
	RecipientUserID    string    `firestore:"recipientUserId" json:"recipientUserId"`
	RecipientUsername  string    `firestore:"recipientUsername" json:"recipientUsername"`
	RecipientAvatarUrl string    `firestore:"recipientAvatarUrl" json:"recipientAvatarUrl"`
	RecipientGender    string    `firestore:"recipientGender" json:"recipientGender"`
	RecipientRichLevel int       `firestore:"recipientRichLevel" json:"recipientRichLevel"`
	Amount             int64     `firestore:"amount" json:"amount"`
	BalanceAfter       int64     `firestore:"balanceAfter" json:"balanceAfter"`
	IsSelfTransfer     bool      `firestore:"isSelfTransfer" json:"isSelfTransfer"`
	ReferenceID        string    `firestore:"referenceId,omitempty" json:"referenceId,omitempty"`
	CreatedAt          time.Time `firestore:"createdAt" json:"createdAt"`
}

// SellerSearchUserResult strictly omits walletBalance & earningsBalance so seller can never view target's balance.
type SellerSearchUserResult struct {
	UID        string            `json:"uid"`
	UserID     string            `json:"userId"`
	Username   string            `json:"username"`
	AvatarUrl  string            `json:"avatarUrl"`
	Gender     string            `json:"gender"`
	Age        int               `json:"age"`
	RichLevel  int               `json:"richLevel"`
	CharmLevel int               `json:"charmLevel"`
	LevelType  string            `json:"levelType"`
	Level      int               `json:"level"`
	BadgeStyle levels.BadgeStyle `json:"badgeStyle"`
	IsSelf     bool              `json:"isSelf"`
}

type SystemMessagePayload struct {
	ID              string `json:"id"`
	Type            string `json:"type"` // "seller_credit"
	Title           string `json:"title"`
	Text            string `json:"text"`
	Amount          int64  `json:"amount,omitempty"`
	SenderName      string `json:"senderName,omitempty"`
	SenderUserID    string `json:"senderUserId,omitempty"`
	SenderAvatarUrl string `json:"senderAvatarUrl,omitempty"`
	CreatedAt       int64  `json:"createdAt"`
}

type SystemInboxPayload struct {
	LastMessage   string `json:"lastMessage"`
	LastMessageAt int64  `json:"lastMessageAt"`
	UnreadCount   int    `json:"unreadCount"`
}

func readSellerFlagFromMap(data map[string]interface{}) bool {
	if data == nil {
		return false
	}
	if v, ok := data["isSeller"].(bool); ok {
		return v
	}
	if v, ok := data["IsSeller"].(bool); ok {
		return v
	}
	return false
}

// readSellerBalanceFromMap reads `sellerBalance` (and gracefully falls back to `SellerBalance` if set manually in Console).
func readSellerBalanceFromMap(data map[string]interface{}) (int64, bool) {
	if data == nil {
		return 0, false
	}
	if _, hasLower := data["sellerBalance"]; hasLower {
		_, hasUpper := data["SellerBalance"]
		return readFirestoreInt64(data, "sellerBalance"), hasUpper
	}
	if _, hasUpper := data["SellerBalance"]; hasUpper {
		return readFirestoreInt64(data, "SellerBalance"), true
	}
	return 0, false
}

// loadActiveSeller verifies the caller is active, unblocked, and has isSeller == true.
func loadActiveSeller(c *gin.Context) (*firestore.DocumentRef, *models.User, int64, bool) {
	uid := c.GetString("uid")
	if uid == "" {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Unauthorized"})
		return nil, nil, 0, false
	}

	docRef := config.FirestoreClient.Collection("users").Doc(uid)
	snap, err := docRef.Get(c.Request.Context())
	if err != nil {
		if status.Code(err) == codes.NotFound {
			c.JSON(http.StatusNotFound, gin.H{"error": "User not found"})
			return nil, nil, 0, false
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Database error"})
		return nil, nil, 0, false
	}

	var user models.User
	if err := snap.DataTo(&user); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to parse user profile"})
		return nil, nil, 0, false
	}
	if user.UID == "" {
		user.UID = snap.Ref.ID
	}

	if user.IsBlocked || !user.IsActive {
		c.JSON(http.StatusForbidden, gin.H{
			"error":        suspendedSupportMessage,
			"code":         "ACCOUNT_SUSPENDED",
			"supportEmail": models.SupportEmail,
		})
		return nil, nil, 0, false
	}

	rawData := snap.Data()
	if !readSellerFlagFromMap(rawData) {
		c.JSON(http.StatusForbidden, gin.H{
			"error": "Seller access is not enabled for this account.",
			"code":  "NOT_A_SELLER",
		})
		return nil, nil, 0, false
	}

	sellerBal, _ := readSellerBalanceFromMap(rawData)
	user.IsSeller = true
	user.SellerBalance = sellerBal
	return docRef, &user, sellerBal, true
}

// ensureSellerProfileDoc creates or syncs `sellers/{uid}` whenever an authorized seller accesses their wallet.
func ensureSellerProfileDoc(ctx context.Context, user *models.User, sellerBalance int64) {
	if config.FirestoreClient == nil || user == nil || user.UID == "" {
		return
	}
	sellerRef := config.FirestoreClient.Collection(sellersCollection).Doc(user.UID)
	now := time.Now().UTC()

	snap, err := sellerRef.Get(ctx)
	if err != nil && status.Code(err) != codes.NotFound {
		return
	}

	if snap == nil || !snap.Exists() {
		doc := SellerProfileDoc{
			UID:              user.UID,
			UserID:           user.UserID,
			Username:         sanitizeDisplayText(user.Username),
			AvatarUrl:        user.AvatarUrl,
			IsSeller:         true,
			SellerBalance:    sellerBalance,
			TotalTransferred: 0,
			TransferCount:    0,
			CreatedAt:        now,
			UpdatedAt:        now,
		}
		_, _ = sellerRef.Set(ctx, doc)
		return
	}

	_, _ = sellerRef.Update(ctx, []firestore.Update{
		{Path: "userId", Value: user.UserID},
		{Path: "username", Value: sanitizeDisplayText(user.Username)},
		{Path: "avatarUrl", Value: user.AvatarUrl},
		{Path: "isSeller", Value: true},
		{Path: "sellerBalance", Value: sellerBalance},
		{Path: "updatedAt", Value: now},
	})
}

func pushSystemMessageAndNotify(
	ctx context.Context,
	recipientUID string,
	seller *models.User,
	amount int64,
	messageText string,
) {
	sellerName := sanitizeDisplayText(seller.Username)
	if sellerName == "" {
		sellerName = "Official Seller"
	}
	sellerAvatar := normalizePartyAvatar(seller)

	// 1. Save permanent System Message + increment system_inbox unreadCount in RTDB
	if config.RealtimeDBClient != nil {
		nowMs := time.Now().UTC().UnixMilli()
		sysMsgsRef := config.RealtimeDBClient.NewRef(systemMessagesRTDBRoot + "/" + recipientUID)
		if newMsgRef, err := sysMsgsRef.Push(ctx, nil); err == nil {
			payload := SystemMessagePayload{
				ID:              newMsgRef.Key,
				Type:            "seller_credit",
				Title:           "Official Diamonds Recharge",
				Text:            messageText,
				Amount:          amount,
				SenderName:      sellerName,
				SenderUserID:    seller.UserID,
				SenderAvatarUrl: sellerAvatar,
				CreatedAt:       nowMs,
			}
			if setErr := newMsgRef.Set(ctx, payload); setErr != nil {
				log.Printf("pushSystemMessage set failed (uid=%s): %v\n", recipientUID, setErr)
			}
		} else {
			log.Printf("pushSystemMessage push failed (uid=%s): %v\n", recipientUID, err)
		}

		inboxRef := config.RealtimeDBClient.NewRef(systemInboxRTDBRoot + "/" + recipientUID)
		var existing SystemInboxPayload
		_ = inboxRef.Get(ctx, &existing)

		nextInbox := SystemInboxPayload{
			LastMessage:   messageText,
			LastMessageAt: nowMs,
			UnreadCount:   existing.UnreadCount + 1,
		}
		if err := inboxRef.Set(ctx, nextInbox); err != nil {
			log.Printf("pushSystemMessage inbox update failed (uid=%s): %v\n", recipientUID, err)
		}
	}

	// 2. Send FCM push notification synchronously (safe for Vercel serverless)
	notifications.SendSellerDiamondCreditSync(ctx, recipientUID, sellerName, sellerAvatar, messageText, amount)
}

// GET /api/v1/seller/ledger?limit=20&cursor=... (Protected - Seller Only)
func GetSellerLedger(c *gin.Context) {
	if config.FirestoreClient == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "Database service unavailable"})
		return
	}

	_, seller, sellerBal, ok := loadActiveSeller(c)
	if !ok {
		return
	}

	ctx := c.Request.Context()
	ensureSellerProfileDoc(ctx, seller, sellerBal)

	limit := parseChunkLimit(c.Query("limit"))
	cursorStr := strings.TrimSpace(c.Query("cursor"))

	colRef := config.FirestoreClient.Collection(sellersCollection).Doc(seller.UID).Collection("ledger")
	q := colRef.OrderBy("createdAt", firestore.Desc)

	if cursorStr != "" {
		parsed, err := time.Parse(time.RFC3339Nano, cursorStr)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid cursor"})
			return
		}
		q = q.StartAfter(parsed)
	}

	docs, err := q.Limit(limit + 1).Documents(ctx).GetAll()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Unable to load seller ledger"})
		return
	}

	hasMore := len(docs) > limit
	if hasMore {
		docs = docs[:limit]
	}

	items := make([]SellerLedgerEntry, 0, len(docs))
	nextCursor := ""
	for _, d := range docs {
		var entry SellerLedgerEntry
		if err := d.DataTo(&entry); err != nil {
			continue
		}
		entry.ID = d.Ref.ID
		items = append(items, entry)
		if !entry.CreatedAt.IsZero() {
			nextCursor = entry.CreatedAt.UTC().Format(time.RFC3339Nano)
		}
	}
	if !hasMore {
		nextCursor = ""
	}

	c.JSON(http.StatusOK, gin.H{
		"isSeller":      true,
		"sellerBalance": sellerBal,
		"items":         items,
		"nextCursor":    nextCursor,
		"hasMore":       hasMore,
	})
}

// GET /api/v1/seller/search?userId=123456789 (Protected - Seller Only, Never exposes target balance)
func SellerSearchUser(c *gin.Context) {
	if config.FirestoreClient == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "Database service unavailable"})
		return
	}

	_, seller, _, ok := loadActiveSeller(c)
	if !ok {
		return
	}

	userID := strings.TrimSpace(c.Query("userId"))
	if !nineDigitUserIDRegex.MatchString(userID) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "User ID must be exactly 9 numeric digits"})
		return
	}

	ctx := c.Request.Context()
	iter := config.FirestoreClient.Collection("users").
		Where("userId", "==", userID).
		Limit(1).
		Documents(ctx)
	defer iter.Stop()

	docSnap, err := iter.Next()
	if err == iterator.Done {
		c.JSON(http.StatusOK, gin.H{
			"found": false,
			"user":  nil,
		})
		return
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to search user"})
		return
	}

	var target models.User
	if err := docSnap.DataTo(&target); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to parse user profile"})
		return
	}
	if target.UID == "" {
		target.UID = docSnap.Ref.ID
	}

	if target.IsBlocked || !target.IsActive || !target.IsProfileComplete {
		c.JSON(http.StatusOK, gin.H{
			"found": false,
			"user":  nil,
		})
		return
	}

	card := buildUserCard(target, false, false)

	c.JSON(http.StatusOK, gin.H{
		"found": true,
		"user": SellerSearchUserResult{
			UID:        card.UID,
			UserID:     card.UserID,
			Username:   card.Username,
			AvatarUrl:  card.AvatarUrl,
			Gender:     card.Gender,
			Age:        card.Age,
			RichLevel:  target.RichLevel,
			CharmLevel: target.CharmLevel,
			LevelType:  card.LevelType,
			Level:      card.Level,
			BadgeStyle: card.BadgeStyle,
			IsSelf:     target.UID == seller.UID,
		},
	})
}

// POST /api/v1/seller/transfer (Protected - Atomic SellerBalance debit -> Target Diamonds credit + System Message + FCM)
func SellerTransferDiamonds(c *gin.Context) {
	if config.FirestoreClient == nil || config.RealtimeDBClient == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "Database services unavailable"})
		return
	}

	_, seller, _, ok := loadActiveSeller(c)
	if !ok {
		return
	}
	if !seller.IsProfileComplete {
		c.JSON(http.StatusForbidden, gin.H{"error": "Please complete your profile first."})
		return
	}

	ctx := c.Request.Context()
	if !allowDistributedRateLimit(ctx, "seller_tx", seller.UID, sellerTransferPerMin, time.Minute, time.Now().UTC(), sellerRateTracker) {
		c.JSON(http.StatusTooManyRequests, gin.H{"error": "Too many transfers. Please wait a moment."})
		return
	}

	var req struct {
		TargetUserID string `json:"targetUserId" binding:"required"`
		Amount       int64  `json:"amount" binding:"required"`
		RequestID    string `json:"requestId"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Valid 9-digit User ID and positive diamond amount are required"})
		return
	}

	targetUserID := strings.TrimSpace(req.TargetUserID)
	if !nineDigitUserIDRegex.MatchString(targetUserID) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "User ID must be exactly 9 numeric digits"})
		return
	}
	if req.Amount <= 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Amount must be greater than zero"})
		return
	}
	if req.Amount > sellerMaxTransfer {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Maximum transfer per transaction is 5,00,00,000 diamonds"})
		return
	}

	// Resolve target user by 9-digit User ID (self-transfer allowed!)
	targetUser, err := resolveUserByUIDOrUserID(ctx, targetUserID)
	if err != nil {
		if err == errTargetUserNotFound {
			c.JSON(http.StatusNotFound, gin.H{"error": "User not found"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Unable to verify recipient"})
		return
	}
	if targetUser.IsBlocked || !targetUser.IsActive || !targetUser.IsProfileComplete {
		c.JSON(http.StatusForbidden, gin.H{"error": "This user account is unavailable"})
		return
	}

	cleanRef := sanitizeGiftRefID(req.RequestID)
	if cleanRef == "" {
		cleanRef = generateGiftEventID()
	}

	isSelf := targetUser.UID == seller.UID
	sellerUserRef := config.FirestoreClient.Collection("users").Doc(seller.UID)
	targetUserRef := config.FirestoreClient.Collection("users").Doc(targetUser.UID)
	sellerDocRef := config.FirestoreClient.Collection(sellersCollection).Doc(seller.UID)
	sellerLedgerRef := sellerDocRef.Collection("ledger").NewDoc()
	targetDiamondLedgerRef := targetUserRef.Collection("diamond_ledger").NewDoc()
	refDocRef := sellerUserRef.Collection("ledger_refs").Doc("seller_" + cleanRef)

	sellerName := sanitizeDisplayText(seller.Username)
	if sellerName == "" {
		sellerName = "Official Seller"
	}

	var (
		errNotSeller            = errors.New("not_a_seller")
		errInsufficientSeller   = errors.New("insufficient_seller_balance")
		errDuplicateTransfer    = errors.New("duplicate_seller_transfer")
		errTargetUnavailable    = errors.New("target_unavailable")
		finalSellerBalance      int64
		createdSellerLedgerItem SellerLedgerEntry
	)

	txErr := config.FirestoreClient.RunTransaction(ctx, func(ctx context.Context, tx *firestore.Transaction) error {
		// 1. ALL READS FIRST
		refSnap, rErr := tx.Get(refDocRef)
		if rErr == nil && refSnap.Exists() {
			return errDuplicateTransfer
		}
		if rErr != nil && status.Code(rErr) != codes.NotFound {
			return rErr
		}

		sellerUserSnap, err := tx.Get(sellerUserRef)
		if err != nil {
			return err
		}
		sellerData := sellerUserSnap.Data()
		if !readSellerFlagFromMap(sellerData) {
			return errNotSeller
		}
		curSellerBal, hasLegacyUpperBal := readSellerBalanceFromMap(sellerData)
		if curSellerBal < req.Amount {
			return errInsufficientSeller
		}

		var targetData map[string]interface{}
		if isSelf {
			targetData = sellerData
		} else {
			targetSnap, tErr := tx.Get(targetUserRef)
			if tErr != nil {
				if status.Code(tErr) == codes.NotFound {
					return errTargetUnavailable
				}
				return tErr
			}
			targetData = targetSnap.Data()
			if blk, _ := targetData["isBlocked"].(bool); blk {
				return errTargetUnavailable
			}
			if act, ok := targetData["isActive"].(bool); ok && !act {
				return errTargetUnavailable
			}
		}

		sellerDocSnap, sErr := tx.Get(sellerDocRef)
		var existingSellerDoc SellerProfileDoc
		sellerDocExists := false
		if sErr == nil && sellerDocSnap.Exists() {
			_ = sellerDocSnap.DataTo(&existingSellerDoc)
			sellerDocExists = true
		} else if sErr != nil && status.Code(sErr) != codes.NotFound {
			return sErr
		}

		// 2. ALL WRITES
		now := time.Now().UTC()
		nextSellerBal := curSellerBal - req.Amount
		curTargetWallet := readFirestoreInt64(targetData, "walletBalance")
		nextTargetWallet := curTargetWallet + req.Amount

		if isSelf {
			updates := []firestore.Update{
				{Path: "sellerBalance", Value: nextSellerBal},
				{Path: "walletBalance", Value: nextTargetWallet},
				{Path: "updatedAt", Value: now},
			}
			if hasLegacyUpperBal {
				updates = append(updates, firestore.Update{Path: "SellerBalance", Value: firestore.Delete})
			}
			if err := tx.Update(sellerUserRef, updates); err != nil {
				return err
			}
		} else {
			sellerUpdates := []firestore.Update{
				{Path: "sellerBalance", Value: nextSellerBal},
				{Path: "updatedAt", Value: now},
			}
			if hasLegacyUpperBal {
				sellerUpdates = append(sellerUpdates, firestore.Update{Path: "SellerBalance", Value: firestore.Delete})
			}
			if err := tx.Update(sellerUserRef, sellerUpdates); err != nil {
				return err
			}
			// Strictly credit ONLY walletBalance (Diamonds), NEVER earningsBalance (Beans)
			if err := tx.Update(targetUserRef, []firestore.Update{
				{Path: "walletBalance", Value: nextTargetWallet},
				{Path: "updatedAt", Value: now},
			}); err != nil {
				return err
			}
		}

		createdAtSeller := now
		if sellerDocExists && !existingSellerDoc.CreatedAt.IsZero() {
			createdAtSeller = existingSellerDoc.CreatedAt
		}
		nextSellerDoc := SellerProfileDoc{
			UID:              seller.UID,
			UserID:           seller.UserID,
			Username:         sellerName,
			AvatarUrl:        seller.AvatarUrl,
			IsSeller:         true,
			SellerBalance:    nextSellerBal,
			TotalTransferred: existingSellerDoc.TotalTransferred + req.Amount,
			TransferCount:    existingSellerDoc.TransferCount + 1,
			CreatedAt:        createdAtSeller,
			UpdatedAt:        now,
		}
		if err := tx.Set(sellerDocRef, nextSellerDoc); err != nil {
			return err
		}

		recUsername := sanitizeDisplayText(targetUser.Username)
		if recUsername == "" {
			recUsername = "User"
		}

		sellerEntry := SellerLedgerEntry{
			ID:                 sellerLedgerRef.ID,
			Direction:          "debit",
			Type:               "seller_transfer",
			RecipientUID:       targetUser.UID,
			RecipientUserID:    targetUser.UserID,
			RecipientUsername:  recUsername,
			RecipientAvatarUrl: normalizePartyAvatar(targetUser),
			RecipientGender:    strings.ToLower(strings.TrimSpace(targetUser.Gender)),
			RecipientRichLevel: targetUser.RichLevel,
			Amount:             req.Amount,
			BalanceAfter:       nextSellerBal,
			IsSelfTransfer:     isSelf,
			ReferenceID:        cleanRef,
			CreatedAt:          now,
		}
		if err := tx.Set(sellerLedgerRef, sellerEntry); err != nil {
			return err
		}

		diamondEntry := ledger.LedgerEntry{
			ID:           targetDiamondLedgerRef.ID,
			Direction:    "credit",
			Type:         ledger.DiamondTxSellerCredit,
			Title:        "Official Diamonds Recharge",
			Subtitle:     fmt.Sprintf("From Official Diamonds Seller %s", sellerName),
			Amount:       req.Amount,
			BalanceAfter: nextTargetWallet,
			ReferenceID:  cleanRef,
			Meta: map[string]string{
				"sellerUid":      seller.UID,
				"sellerUserId":   seller.UserID,
				"sellerUsername": sellerName,
			},
			CreatedAt: now,
		}
		if err := tx.Set(targetDiamondLedgerRef, diamondEntry); err != nil {
			return err
		}

		if err := tx.Set(refDocRef, map[string]interface{}{
			"sellerLedgerId": sellerLedgerRef.ID,
			"targetUid":      targetUser.UID,
			"targetUserId":   targetUser.UserID,
			"amount":         req.Amount,
			"createdAt":      now,
		}); err != nil {
			return err
		}

		finalSellerBalance = nextSellerBal
		createdSellerLedgerItem = sellerEntry
		return nil
	})

	if txErr != nil {
		switch {
		case errors.Is(txErr, errNotSeller):
			c.JSON(http.StatusForbidden, gin.H{"error": "Seller access is not enabled for this account.", "code": "NOT_A_SELLER"})
		case errors.Is(txErr, errInsufficientSeller):
			c.JSON(http.StatusBadRequest, gin.H{"error": "Insufficient Seller Balance.", "code": "INSUFFICIENT_SELLER_BALANCE"})
		case errors.Is(txErr, errDuplicateTransfer):
			c.JSON(http.StatusConflict, gin.H{"error": "Transfer already processed.", "code": "DUPLICATE_REQUEST"})
		case errors.Is(txErr, errTargetUnavailable):
			c.JSON(http.StatusForbidden, gin.H{"error": "Recipient account is unavailable."})
		default:
			log.Printf("SellerTransferDiamonds tx failed (seller=%s, target=%s): %v\n", seller.UID, targetUserID, txErr)
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Transfer failed. Please try again."})
		}
		return
	}

	// Exact notification & System Message text: "Received 5,000 diamonds from Official Diamonds Seller KING"
	noticeText := fmt.Sprintf("Received %s diamonds from Official Diamonds Seller %s", formatRaceNumber(req.Amount), sellerName)
	pushSystemMessageAndNotify(ctx, targetUser.UID, seller, req.Amount, noticeText)

	c.JSON(http.StatusOK, gin.H{
		"ok":            true,
		"sellerBalance": finalSellerBalance,
		"entry":         createdSellerLedgerItem,
		"message":       noticeText,
	})
}

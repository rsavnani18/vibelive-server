package handlers

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"cloud.google.com/go/firestore"
	"github.com/gin-gonic/gin"
	"github.com/rsavnani18/vibelive-server/internal/config"
	"github.com/rsavnani18/vibelive-server/internal/models"
	"github.com/rsavnani18/vibelive-server/internal/notifications"
	"google.golang.org/api/iterator"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const maxDirectMessageLength = 1000

type SendDirectMessageRequest struct {
	ToUID     string `json:"toUid"`
	ToUserID  string `json:"toUserId"`
	Text      string `json:"text"`
	ClientMsg string `json:"clientMsgId"`
}

type DMMessagePayload struct {
	ID          string `json:"id"`
	ChatID      string `json:"chatId"`
	SenderUID   string `json:"senderUid"`
	SenderID    string `json:"senderUserId"`
	ReceiverUID string `json:"receiverUid"`
	Text        string `json:"text"`
	CreatedAt   int64  `json:"createdAt"`
	ClientMsgID string `json:"clientMsgId,omitempty"`
}

type DMInboxItem struct {
	ChatID        string `json:"chatId"`
	PeerUID       string `json:"peerUid"`
	PeerUserID    string `json:"peerUserId"`
	PeerUsername  string `json:"peerUsername"`
	PeerAvatarUrl string `json:"peerAvatarUrl"`
	PeerGender    string `json:"peerGender"`
	PeerRichLevel int    `json:"peerRichLevel"`
	PeerCharmLvl  int    `json:"peerCharmLevel"`
	LastMessage   string `json:"lastMessage"`
	LastSenderUID string `json:"lastSenderUid"`
	LastMessageAt int64  `json:"lastMessageAt"`
	UnreadCount   int    `json:"unreadCount"`
}

func buildDeterministicChatID(uidA, uidB string) string {
	if uidA < uidB {
		return uidA + "_" + uidB
	}
	return uidB + "_" + uidA
}

func resolveUserByUIDOrUserID(ctx context.Context, identifier string) (*models.User, error) {
	clean := strings.TrimSpace(identifier)
	if clean == "" {
		return nil, errTargetUserNotFound
	}

	var docSnap *firestore.DocumentSnapshot
	var err error

	if nineDigitUserIDRegex.MatchString(clean) {
		iter := config.FirestoreClient.Collection("users").
			Where("userId", "==", clean).
			Limit(1).
			Documents(ctx)
		defer iter.Stop()

		docSnap, err = iter.Next()
		if err == iterator.Done {
			return nil, errTargetUserNotFound
		}
		if err != nil {
			return nil, err
		}
	} else {
		docSnap, err = config.FirestoreClient.Collection("users").Doc(clean).Get(ctx)
		if err != nil {
			if status.Code(err) == codes.NotFound {
				return nil, errTargetUserNotFound
			}
			return nil, err
		}
	}

	var user models.User
	if err := docSnap.DataTo(&user); err != nil {
		return nil, err
	}
	if user.UID == "" {
		user.UID = docSnap.Ref.ID
	}
	return &user, nil
}

func isBlockedBetweenUsers(ctx context.Context, uidA, uidB string) (bool, error) {
	docAB, err := config.FirestoreClient.Collection("users").Doc(uidA).Collection("blocked").Doc(uidB).Get(ctx)
	if err == nil && docAB.Exists() {
		return true, nil
	}
	if err != nil && status.Code(err) != codes.NotFound {
		return false, err
	}

	docBA, err := config.FirestoreClient.Collection("users").Doc(uidB).Collection("blocked").Doc(uidA).Get(ctx)
	if err == nil && docBA.Exists() {
		return true, nil
	}
	if err != nil && status.Code(err) != codes.NotFound {
		return false, err
	}

	return false, nil
}

// POST /api/v1/messages/send
func SendDirectMessage(c *gin.Context) {
	if config.FirestoreClient == nil || config.RealtimeDBClient == nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Database services unavailable"})
		return
	}

	senderUID := strings.TrimSpace(c.GetString("uid"))
	if senderUID == "" {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Unauthorized"})
		return
	}

	var req SendDirectMessageRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid request payload"})
		return
	}

	cleanText := sanitizeDisplayText(req.Text)
	if cleanText == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Message cannot be empty"})
		return
	}
	if len([]rune(cleanText)) > maxDirectMessageLength {
		c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("Message cannot exceed %d characters", maxDirectMessageLength)})
		return
	}

	targetIdentifier := strings.TrimSpace(req.ToUID)
	if targetIdentifier == "" {
		targetIdentifier = strings.TrimSpace(req.ToUserID)
	}
	if targetIdentifier == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Recipient is required"})
		return
	}

	ctx := c.Request.Context()

	sender, err := resolveUserByUIDOrUserID(ctx, senderUID)
	if err != nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Sender account not found"})
		return
	}
	if sender.IsBlocked {
		c.JSON(http.StatusForbidden, gin.H{"error": suspendedSupportMessage})
		return
	}

	recipient, err := resolveUserByUIDOrUserID(ctx, targetIdentifier)
	if err != nil {
		if err == errTargetUserNotFound {
			c.JSON(http.StatusNotFound, gin.H{"error": "Recipient not found"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to verify recipient"})
		return
	}

	if recipient.UID == sender.UID {
		c.JSON(http.StatusBadRequest, gin.H{"error": "You cannot message yourself"})
		return
	}
	if recipient.IsBlocked {
		c.JSON(http.StatusForbidden, gin.H{"error": "This user is unavailable"})
		return
	}

	blocked, err := isBlockedBetweenUsers(ctx, sender.UID, recipient.UID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to verify chat permissions"})
		return
	}
	if blocked {
		c.JSON(http.StatusForbidden, gin.H{"error": "Messaging is blocked between you and this user"})
		return
	}

	nowMs := time.Now().UnixMilli()
	chatID := buildDeterministicChatID(sender.UID, recipient.UID)

	chatMessagesRef := config.RealtimeDBClient.NewRef("dm_messages/" + chatID)
	newMsgRef, err := chatMessagesRef.Push(ctx, nil)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to allocate message"})
		return
	}

	msgPayload := DMMessagePayload{
		ID:          newMsgRef.Key,
		ChatID:      chatID,
		SenderUID:   sender.UID,
		SenderID:    sender.UserID,
		ReceiverUID: recipient.UID,
		Text:        cleanText,
		CreatedAt:   nowMs,
		ClientMsgID: strings.TrimSpace(req.ClientMsg),
	}

	if err := newMsgRef.Set(ctx, msgPayload); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to deliver message"})
		return
	}

	// Update Sender Inbox (unreadCount = 0)
	senderInboxRef := config.RealtimeDBClient.NewRef("dm_inbox/" + sender.UID + "/" + recipient.UID)
	senderInbox := DMInboxItem{
		ChatID:        chatID,
		PeerUID:       recipient.UID,
		PeerUserID:    recipient.UserID,
		PeerUsername:  recipient.Username,
		PeerAvatarUrl: recipient.AvatarUrl,
		PeerGender:    recipient.Gender,
		PeerRichLevel: recipient.RichLevel,
		PeerCharmLvl:  recipient.CharmLevel,
		LastMessage:   cleanText,
		LastSenderUID: sender.UID,
		LastMessageAt: nowMs,
		UnreadCount:   0,
	}
	_ = senderInboxRef.Set(ctx, senderInbox)

	// Update Recipient Inbox (increment unreadCount)
	recipientInboxRef := config.RealtimeDBClient.NewRef("dm_inbox/" + recipient.UID + "/" + sender.UID)
	var existingRecipientInbox DMInboxItem
	_ = recipientInboxRef.Get(ctx, &existingRecipientInbox)

	recipientInbox := DMInboxItem{
		ChatID:        chatID,
		PeerUID:       sender.UID,
		PeerUserID:    sender.UserID,
		PeerUsername:  sender.Username,
		PeerAvatarUrl: sender.AvatarUrl,
		PeerGender:    sender.Gender,
		PeerRichLevel: sender.RichLevel,
		PeerCharmLvl:  sender.CharmLevel,
		LastMessage:   cleanText,
		LastSenderUID: sender.UID,
		LastMessageAt: nowMs,
		UnreadCount:   existingRecipientInbox.UnreadCount + 1,
	}
	_ = recipientInboxRef.Set(ctx, recipientInbox)

	// Trigger non-blocking FCM push notification (Web + Android APK)
	go notifications.SendNewMessage(
		recipient.UID,
		sender.UserID,
		sender.Username,
		sender.AvatarUrl,
		cleanText,
	)

	c.JSON(http.StatusOK, gin.H{
		"message": msgPayload,
		"chatId":  chatID,
	})
}

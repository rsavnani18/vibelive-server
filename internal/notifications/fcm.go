package notifications

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log"
	"strings"
	"time"

	"firebase.google.com/go/v4/messaging"
	"github.com/rsavnani18/vibelive-server/internal/config"
	"google.golang.org/api/iterator"
)

const (
	ChannelMessages     = "messages"
	ChannelLiveActivity = "live_activity"
	ChannelRewards      = "rewards"
	DefaultWebAppIcon   = "/vibe-live.webp"
)

type PushPayload struct {
	Type      string            // "direct_message" | "follower_online" | "party_live" | "daily_reward" | "game_win"
	Title     string            // Notification title
	Body      string            // Notification body
	Route     string            // Deep-link path inside app e.g. "/messages?to=47785313"
	ImageURL  string            // Optional HTTPS avatar or banner image
	ChannelID string            // Android notification channel ID
	Data      map[string]string // Extra metadata
}

type storedTokenDoc struct {
	docID string
	token string
}

// HashToken creates a deterministic Firestore document ID for an FCM token
func HashToken(token string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(token)))
	return hex.EncodeToString(sum[:16])
}

// SendToUser sends a push notification to all active devices (Web + Android) of a single user
func SendToUser(ctx context.Context, targetUID string, payload PushPayload) {
	if config.FirestoreClient == nil || config.FirebaseMessaging == nil {
		log.Printf("[FCM] skipped: Firestore or FirebaseMessaging not initialized")
		return
	}
	uid := strings.TrimSpace(targetUID)
	if uid == "" {
		return
	}

	iter := config.FirestoreClient.Collection("users").Doc(uid).Collection("fcm_tokens").Documents(ctx)
	defer iter.Stop()

	var devices []storedTokenDoc
	for {
		doc, err := iter.Next()
		if err == iterator.Done {
			break
		}
		if err != nil {
			log.Printf("[FCM] token read error for %s: %v", uid, err)
			return
		}
		rawToken, _ := doc.Data()["token"].(string)
		if trimmed := strings.TrimSpace(rawToken); trimmed != "" {
			devices = append(devices, storedTokenDoc{
				docID: doc.Ref.ID,
				token: trimmed,
			})
		}
	}

	if len(devices) == 0 {
		log.Printf("[FCM] no registered tokens found for user %s", uid)
		return
	}

	sendMulticastAndCleanup(ctx, uid, devices, payload)
}

// SendToUsers broadcasts a push notification to multiple users (e.g., all followers)
func SendToUsers(ctx context.Context, targetUIDs []string, payload PushPayload) {
	for _, uid := range targetUIDs {
		SendToUser(ctx, uid, payload)
	}
}

func isDeadTokenError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "unregistered") ||
		strings.Contains(msg, "not-registered") ||
		strings.Contains(msg, "invalid-registration-token")
}

func sanitizeHTTPSImage(raw string) string {
	clean := strings.TrimSpace(raw)
	if strings.HasPrefix(clean, "https://") {
		return clean
	}
	return ""
}

func sendMulticastAndCleanup(ctx context.Context, ownerUID string, devices []storedTokenDoc, payload PushPayload) {
	channelID := payload.ChannelID
	if channelID == "" {
		channelID = ChannelMessages
	}
	route := payload.Route
	if route == "" {
		route = "/home"
	}

	validImage := sanitizeHTTPSImage(payload.ImageURL)

	dataMap := map[string]string{
		"type":  payload.Type,
		"route": route,
		"title": payload.Title,
		"body":  payload.Body,
	}
	if validImage != "" {
		dataMap["image"] = validImage
	}
	for k, v := range payload.Data {
		dataMap[k] = v
	}

	tokens := make([]string, 0, len(devices))
	for _, d := range devices {
		tokens = append(tokens, d.token)
	}

	notif := &messaging.Notification{
		Title: payload.Title,
		Body:  payload.Body,
	}
	if validImage != "" {
		notif.ImageURL = validImage
	}

	webIcon := DefaultWebAppIcon
	if validImage != "" {
		webIcon = validImage
	}

	msg := &messaging.MulticastMessage{
		Tokens:       tokens,
		Notification: notif,
		Data:         dataMap,
		Android: &messaging.AndroidConfig{
			Priority: "high",
			Notification: &messaging.AndroidNotification{
				ChannelID: channelID,
				Color:     "#ff2e93",
				Icon:      "ic_stat_notification",
				Sound:     "default",
				Tag:       payload.Type,
			},
		},
		Webpush: &messaging.WebpushConfig{
			Headers: map[string]string{
				"Urgency": "high",
			},
			Notification: &messaging.WebpushNotification{
				Title: payload.Title,
				Body:  payload.Body,
				Icon:  webIcon,
				Badge: DefaultWebAppIcon,
				Tag:   payload.Type,
			},
		},
	}

	batchResp, err := config.FirebaseMessaging.SendEachForMulticast(ctx, msg)
	if err != nil {
		log.Printf("[FCM] multicast failed for %s: %v", ownerUID, err)
		return
	}

	log.Printf("[FCM] sent to %s: success=%d failure=%d", ownerUID, batchResp.SuccessCount, batchResp.FailureCount)

	// Log errors & prune expired or uninstalled device tokens
	if batchResp.FailureCount > 0 {
		for idx, resp := range batchResp.Responses {
			if resp.Success || resp.Error == nil {
				continue
			}
			log.Printf("[FCM] device error for %s: %v", ownerUID, resp.Error)
			if isDeadTokenError(resp.Error) {
				_, _ = config.FirestoreClient.Collection("users").
					Doc(ownerUID).
					Collection("fcm_tokens").
					Doc(devices[idx].docID).
					Delete(ctx)
			}
		}
	}
}

// ============================================================================
// REUSABLE FEATURE HELPERS (Phase 2 -> Phase 5)
// ============================================================================

// 1. Phase 2: Direct Message Notification
func SendNewMessage(recipientUID, senderUserID, senderName, senderAvatar, previewText string) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()

	cleanPreview := strings.TrimSpace(previewText)
	if len([]rune(cleanPreview)) > 110 {
		cleanPreview = string([]rune(cleanPreview)[:107]) + "..."
	}

	SendToUser(ctx, recipientUID, PushPayload{
		Type:      "direct_message",
		Title:     senderName,
		Body:      cleanPreview,
		Route:     "/messages?to=" + senderUserID,
		ImageURL:  senderAvatar,
		ChannelID: ChannelMessages,
		Data: map[string]string{
			"senderUserId": senderUserID,
		},
	})
}

// 2. Future: Followed User Came Online
func SendFollowerOnline(followerUIDs []string, hostUserID, hostName, hostAvatar string) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	SendToUsers(ctx, followerUIDs, PushPayload{
		Type:      "follower_online",
		Title:     hostName + " is online now",
		Body:      "Tap to view profile or say hi on VibeLive.",
		Route:     "/u/" + hostUserID,
		ImageURL:  hostAvatar,
		ChannelID: ChannelLiveActivity,
	})
}

// 3. Future: Party Room Started
func SendPartyRoomLive(followerUIDs []string, roomID, hostName, roomTitle, hostAvatar string) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	body := fmt.Sprintf("%s started a live party room. Join now!", hostName)
	if strings.TrimSpace(roomTitle) != "" {
		body = fmt.Sprintf("%s is live: %s", hostName, roomTitle)
	}

	SendToUsers(ctx, followerUIDs, PushPayload{
		Type:      "party_live",
		Title:     "Live Party Room",
		Body:      body,
		Route:     "/home?roomId=" + roomID,
		ImageURL:  hostAvatar,
		ChannelID: ChannelLiveActivity,
	})
}

// 4. Future: 12:00 AM Daily Reward Claim Reminder
func SendDailyRewardReminder(targetUIDs []string) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	SendToUsers(ctx, targetUIDs, PushPayload{
		Type:      "daily_reward",
		Title:     "Daily Reward Ready!",
		Body:      "Your daily check-in reward is unlocked. Claim it now on VibeLive.",
		Route:     "/profile",
		ChannelID: ChannelRewards,
	})
}

// 5. Phase 5: Game Win Reward Notification
func SendGameWinReward(winnerUID, gameName string, rewardAmount int64, currencyLabel string) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()

	SendToUser(ctx, winnerUID, PushPayload{
		Type:      "game_win",
		Title:     fmt.Sprintf("You won %d %s!", rewardAmount, currencyLabel),
		Body:      fmt.Sprintf("Congratulations on your win in %s. Rewards added to your balance.", gameName),
		Route:     "/profile/my-wallet-balance",
		ChannelID: ChannelRewards,
	})
}

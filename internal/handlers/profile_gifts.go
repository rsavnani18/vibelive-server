package handlers

import (
	"context"
	"net/http"
	"strings"

	"cloud.google.com/go/firestore"
	"github.com/gin-gonic/gin"
	"github.com/rsavnani18/vibelive-server/internal/config"
	"github.com/rsavnani18/vibelive-server/internal/levels"
	"github.com/rsavnani18/vibelive-server/internal/models"
	"google.golang.org/api/iterator"
)

type StarFanEntry struct {
	Rank          int               `json:"rank"`
	Username      string            `json:"username"`
	AvatarUrl     string            `json:"avatarUrl"`
	RichLevel     int               `json:"richLevel"`
	RichBadge     levels.BadgeStyle `json:"richBadge"`
	TotalDiamonds int64             `json:"totalDiamonds"`
}

func resolveProfileTargetByUserID(ctx context.Context, caller *models.User, rawParam string) (models.User, bool, int, string) {
	if caller == nil {
		return models.User{}, false, http.StatusUnauthorized, "Unauthorized"
	}
	param := strings.TrimSpace(rawParam)
	if param == "" || strings.EqualFold(param, "me") || param == caller.UserID {
		return *caller, true, http.StatusOK, ""
	}
	if !nineDigitUserIDRegex.MatchString(param) {
		return models.User{}, false, http.StatusBadRequest, "Invalid 9-digit User ID"
	}

	iter := config.FirestoreClient.Collection("users").
		Where("userId", "==", param).
		Limit(1).
		Documents(ctx)
	defer iter.Stop()

	docSnap, err := iter.Next()
	if err == iterator.Done {
		return models.User{}, false, http.StatusNotFound, "User not found"
	}
	if err != nil {
		return models.User{}, false, http.StatusInternalServerError, "Failed to load user profile"
	}

	var target models.User
	if err := docSnap.DataTo(&target); err != nil {
		return models.User{}, false, http.StatusInternalServerError, "Failed to parse user profile"
	}
	if target.UID == caller.UID {
		return target, true, http.StatusOK, ""
	}
	if target.IsBlocked || !target.IsActive || !target.IsProfileComplete {
		return models.User{}, false, http.StatusNotFound, "User not found"
	}

	blocked, err := isEitherBlocked(ctx, caller.UID, target.UID)
	if err != nil {
		return models.User{}, false, http.StatusInternalServerError, "Failed to verify profile access"
	}
	if blocked {
		return models.User{}, false, http.StatusForbidden, "This profile is unavailable."
	}

	return target, false, http.StatusOK, ""
}

// GET /api/v1/users/profile/:userId/gifts (Protected - Full Gift Received Wall for self or another user)
func GetUserGiftWall(c *gin.Context) {
	_, caller, ok := loadActiveUserForSettings(c)
	if !ok {
		return
	}

	ctx := c.Request.Context()
	target, isSelf, statusCode, errMsg := resolveProfileTargetByUserID(ctx, caller, c.Param("userId"))
	if statusCode != http.StatusOK {
		c.JSON(statusCode, gin.H{"error": errMsg})
		return
	}

	docs, err := config.FirestoreClient.
		Collection("users").Doc(target.UID).
		Collection("received_gifts").
		OrderBy("count", firestore.Desc).
		Limit(100).
		Documents(ctx).GetAll()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to load received gifts"})
		return
	}

	gifts := make([]PublicGiftItem, 0, len(docs))
	var totalGiftCount int64

	for _, snap := range docs {
		if snap == nil || !snap.Exists() {
			continue
		}
		gd := snap.Data()
		cnt := readFirestoreInt64(gd, "count")
		if cnt <= 0 {
			continue
		}

		giftID := snap.Ref.ID
		name, _ := gd["name"].(string)
		img, _ := gd["imageUrl"].(string)

		// Prefer live CDN thumbnail & name from catalog if present
		if catGift, found := findPartyGift(giftID); found {
			if strings.TrimSpace(catGift.Name) != "" {
				name = catGift.Name
			}
			if strings.TrimSpace(catGift.ThumbURL) != "" {
				img = catGift.ThumbURL
			}
		}
		if strings.TrimSpace(name) == "" {
			name = "Gift"
		}

		totalGiftCount += cnt
		gifts = append(gifts, PublicGiftItem{
			ID:       giftID,
			Name:     name,
			ImageUrl: img,
			Count:    cnt,
		})
	}

	c.JSON(http.StatusOK, gin.H{
		"isSelf":         isSelf,
		"username":       target.Username,
		"avatarUrl":      target.AvatarUrl,
		"totalGiftCount": totalGiftCount,
		"gifts":          gifts,
	})
}

// GET /api/v1/users/profile/:userId/star-fans (Protected - Top Gifters Ranking, strictly without sender userId)
func GetUserStarFans(c *gin.Context) {
	_, caller, ok := loadActiveUserForSettings(c)
	if !ok {
		return
	}

	ctx := c.Request.Context()
	target, isSelf, statusCode, errMsg := resolveProfileTargetByUserID(ctx, caller, c.Param("userId"))
	if statusCode != http.StatusOK {
		c.JSON(statusCode, gin.H{"error": errMsg})
		return
	}

	docs, err := config.FirestoreClient.
		Collection("users").Doc(target.UID).
		Collection("star_fans").
		OrderBy("totalDiamonds", firestore.Desc).
		Limit(50).
		Documents(ctx).GetAll()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to load Star Fans"})
		return
	}

	type rawFan struct {
		uid           string
		username      string
		avatarUrl     string
		richLevel     int
		totalDiamonds int64
	}

	rawList := make([]rawFan, 0, len(docs))
	userRefs := make([]*firestore.DocumentRef, 0, len(docs))

	for _, snap := range docs {
		if snap == nil || !snap.Exists() {
			continue
		}
		fd := snap.Data()
		totalDiamonds := readFirestoreInt64(fd, "totalDiamonds")
		if totalDiamonds <= 0 {
			continue
		}
		senderUID := snap.Ref.ID
		username, _ := fd["username"].(string)
		avatarUrl, _ := fd["avatarUrl"].(string)
		richLevel := int(readFirestoreInt64(fd, "richLevel"))

		rawList = append(rawList, rawFan{
			uid:           senderUID,
			username:      username,
			avatarUrl:     avatarUrl,
			richLevel:     richLevel,
			totalDiamonds: totalDiamonds,
		})
		userRefs = append(userRefs, config.FirestoreClient.Collection("users").Doc(senderUID))
	}

	// Refresh latest username, avatar & richLevel in 1 batch read
	if len(userRefs) > 0 {
		if userSnaps, gErr := config.FirestoreClient.GetAll(ctx, userRefs); gErr == nil {
			for i, uSnap := range userSnaps {
				if uSnap == nil || !uSnap.Exists() {
					continue
				}
				ud := uSnap.Data()
				if uName, ok := ud["username"].(string); ok && strings.TrimSpace(uName) != "" {
					rawList[i].username = sanitizeDisplayText(uName)
				}
				if uAvatar, ok := ud["avatarUrl"].(string); ok && strings.TrimSpace(uAvatar) != "" {
					rawList[i].avatarUrl = strings.TrimSpace(uAvatar)
				}
				rawList[i].richLevel = int(readFirestoreInt64(ud, "richLevel"))
			}
		}
	}

	fans := make([]StarFanEntry, 0, len(rawList))
	var totalDiamonds int64

	for idx, f := range rawList {
		name := strings.TrimSpace(f.username)
		if name == "" {
			name = "User"
		}
		totalDiamonds += f.totalDiamonds
		fans = append(fans, StarFanEntry{
			Rank:          idx + 1,
			Username:      name,
			AvatarUrl:     f.avatarUrl,
			RichLevel:     f.richLevel,
			RichBadge:     levels.GetRichBadgeStyle(f.richLevel),
			TotalDiamonds: f.totalDiamonds,
		})
	}

	c.JSON(http.StatusOK, gin.H{
		"isSelf":        isSelf,
		"username":      target.Username,
		"avatarUrl":     target.AvatarUrl,
		"totalDiamonds": totalDiamonds,
		"fans":          fans,
	})
}

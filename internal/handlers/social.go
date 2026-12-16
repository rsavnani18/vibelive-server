package handlers

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"cloud.google.com/go/firestore"
	"github.com/gin-gonic/gin"
	"github.com/rsavnani18/vibelive-server/internal/config"
	"github.com/rsavnani18/vibelive-server/internal/levels"
	"github.com/rsavnani18/vibelive-server/internal/models"
	"google.golang.org/api/iterator"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const maxBlockedUsers = 10

var nineDigitUserIDRegex = regexp.MustCompile(`^\d{9}$`)

var (
	errTargetUserNotFound = errors.New("target user not found")
	errTargetUserBlocked  = errors.New("target user is unavailable")
	errCurrentUserBlocked = errors.New("your account is suspended")
	errUsersAreBlocked    = errors.New("interaction blocked between users")
	errBlockLimitReached  = errors.New("maximum 10 blocked users reached")
)

type SearchUserResult struct {
	UID         string            `json:"uid"`
	UserID      string            `json:"userId"`
	Username    string            `json:"username"`
	AvatarUrl   string            `json:"avatarUrl"`
	Gender      string            `json:"gender"`
	Age         int               `json:"age"`
	LevelType   string            `json:"levelType"` // "charm" for female, "rich" for male
	Level       int               `json:"level"`
	BadgeStyle  levels.BadgeStyle `json:"badgeStyle"`
	IsFollowing bool              `json:"isFollowing"`
	IsSelf      bool              `json:"isSelf"`
}

type SocialUserCard struct {
	UID         string            `json:"uid"`
	UserID      string            `json:"userId"`
	Username    string            `json:"username"`
	AvatarUrl   string            `json:"avatarUrl"`
	Gender      string            `json:"gender"`
	Age         int               `json:"age"`
	LevelType   string            `json:"levelType"`
	Level       int               `json:"level"`
	BadgeStyle  levels.BadgeStyle `json:"badgeStyle"`
	IsFollowing bool              `json:"isFollowing"`
	IsFriend    bool              `json:"isFriend"`
}

type PublicGiftItem struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	ImageUrl string `json:"imageUrl"`
	Count    int64  `json:"count"`
}

type PublicUserProfile struct {
	UID            string            `json:"uid"`
	UserID         string            `json:"userId"`
	Username       string            `json:"username"`
	AvatarUrl      string            `json:"avatarUrl"`
	Gender         string            `json:"gender"`
	Age            int               `json:"age"`
	Bio            string            `json:"bio"`
	Country        string            `json:"country"`
	RichLevel      int               `json:"richLevel"`
	CharmLevel     int               `json:"charmLevel"`
	RichBadge      levels.BadgeStyle `json:"richBadge"`
	CharmBadge     levels.BadgeStyle `json:"charmBadge"`
	PrimaryBadge   levels.BadgeStyle `json:"primaryBadge"` // Charm for female, Rich for male
	FriendsCount   int64             `json:"friendsCount"`
	FollowingCount int64             `json:"followingCount"`
	FollowerCount  int64             `json:"followerCount"`
	FrameId        string            `json:"frameId"`
	IsFollowing    bool              `json:"isFollowing"`
	IsFriend       bool              `json:"isFriend"`
	ReceivedGifts  []PublicGiftItem  `json:"receivedGifts"`
}

func buildUserCard(target models.User, isFollowing, isFriend bool) SocialUserCard {
	gender := strings.ToLower(strings.TrimSpace(target.Gender))
	levelType := "rich"
	level := target.RichLevel
	badge := levels.GetRichBadgeStyle(level)

	if gender == "female" {
		levelType = "charm"
		level = target.CharmLevel
		badge = levels.GetCharmBadgeStyle(level)
	}

	age := 0
	if target.BirthYear >= 1920 {
		age = time.Now().UTC().Year() - target.BirthYear
	}

	return SocialUserCard{
		UID:         target.UID,
		UserID:      target.UserID,
		Username:    target.Username,
		AvatarUrl:   target.AvatarUrl,
		Gender:      gender,
		Age:         age,
		LevelType:   levelType,
		Level:       level,
		BadgeStyle:  badge,
		IsFollowing: isFollowing,
		IsFriend:    isFriend,
	}
}

func isEitherBlocked(ctx context.Context, uidA, uidB string) (bool, error) {
	if uidA == "" || uidB == "" || uidA == uidB {
		return false, nil
	}
	refs := []*firestore.DocumentRef{
		config.FirestoreClient.Collection("users").Doc(uidA).Collection("blocked_users").Doc(uidB),
		config.FirestoreClient.Collection("users").Doc(uidB).Collection("blocked_users").Doc(uidA),
	}
	snaps, err := config.FirestoreClient.GetAll(ctx, refs)
	if err != nil {
		return false, err
	}
	for _, s := range snaps {
		if s != nil && s.Exists() {
			return true, nil
		}
	}
	return false, nil
}

// GET /api/v1/users/search?userId=123456789 (Protected)
func SearchUserByID(c *gin.Context) {
	_, caller, ok := loadActiveUserForSettings(c)
	if !ok {
		return
	}
	currentUID := caller.UID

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

	if target.IsBlocked || !target.IsActive || !target.IsProfileComplete {
		c.JSON(http.StatusOK, gin.H{
			"found": false,
			"user":  nil,
		})
		return
	}

	isSelf := target.UID == currentUID
	isFollowing := false

	if !isSelf {
		blocked, err := isEitherBlocked(ctx, currentUID, target.UID)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to verify user availability"})
			return
		}
		if blocked {
			c.JSON(http.StatusOK, gin.H{
				"found": false,
				"user":  nil,
			})
			return
		}

		followSnap, err := config.FirestoreClient.
			Collection("users").Doc(currentUID).
			Collection("following").Doc(target.UID).
			Get(ctx)
		if err == nil && followSnap.Exists() {
			isFollowing = true
		} else if err != nil && status.Code(err) != codes.NotFound {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to check follow status"})
			return
		}
	}

	card := buildUserCard(target, isFollowing, false)

	c.JSON(http.StatusOK, gin.H{
		"found": true,
		"user": SearchUserResult{
			UID:         card.UID,
			UserID:      card.UserID,
			Username:    card.Username,
			AvatarUrl:   card.AvatarUrl,
			Gender:      card.Gender,
			Age:         card.Age,
			LevelType:   card.LevelType,
			Level:       card.Level,
			BadgeStyle:  card.BadgeStyle,
			IsFollowing: isFollowing,
			IsSelf:      isSelf,
		},
	})
}

// GET /api/v1/users/profile/:userId (Protected - Privacy-Filtered Public Profile)
func GetPublicUserProfile(c *gin.Context) {
	_, caller, ok := loadActiveUserForSettings(c)
	if !ok {
		return
	}
	currentUID := caller.UID

	userID := strings.TrimSpace(c.Param("userId"))
	if !nineDigitUserIDRegex.MatchString(userID) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid 9-digit User ID"})
		return
	}

	ctx := c.Request.Context()
	iter := config.FirestoreClient.Collection("users").
		Where("userId", "==", userID).
		Limit(1).
		Documents(ctx)

	docSnap, err := iter.Next()
	if err == iterator.Done {
		c.JSON(http.StatusNotFound, gin.H{"error": "User not found"})
		return
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to load user profile"})
		return
	}

	var target models.User
	if err := docSnap.DataTo(&target); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to parse user profile"})
		return
	}

	if target.UID == currentUID {
		c.JSON(http.StatusOK, gin.H{
			"isSelf": true,
			"userId": target.UserID,
		})
		return
	}

	if target.IsBlocked || !target.IsActive || !target.IsProfileComplete {
		c.JSON(http.StatusNotFound, gin.H{"error": "User not found"})
		return
	}

	blocked, err := isEitherBlocked(ctx, currentUID, target.UID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to verify profile access"})
		return
	}
	if blocked {
		c.JSON(http.StatusForbidden, gin.H{
			"error": "This profile is unavailable.",
			"code":  "PROFILE_BLOCKED",
		})
		return
	}

	currentUserRef := config.FirestoreClient.Collection("users").Doc(currentUID)
	relSnaps, err := config.FirestoreClient.GetAll(ctx, []*firestore.DocumentRef{
		currentUserRef.Collection("following").Doc(target.UID),
		currentUserRef.Collection("friends").Doc(target.UID),
	})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to check relationship status"})
		return
	}

	isFollowing := len(relSnaps) > 0 && relSnaps[0] != nil && relSnaps[0].Exists()
	isFriend := len(relSnaps) > 1 && relSnaps[1] != nil && relSnaps[1].Exists()

	// Fetch top 8 received gifts for public Gift Wall preview
	receivedGifts := make([]PublicGiftItem, 0)
	giftDocs, gErr := config.FirestoreClient.
		Collection("users").Doc(target.UID).
		Collection("received_gifts").
		OrderBy("count", firestore.Desc).
		Limit(8).
		Documents(ctx).GetAll()
	if gErr == nil {
		for _, gs := range giftDocs {
			if gs == nil || !gs.Exists() {
				continue
			}
			gd := gs.Data()
			cnt, _ := gd["count"].(int64)
			if cnt <= 0 {
				continue
			}
			name, _ := gd["name"].(string)
			if name == "" {
				name = "Gift"
			}
			img, _ := gd["imageUrl"].(string)
			receivedGifts = append(receivedGifts, PublicGiftItem{
				ID:       gs.Ref.ID,
				Name:     name,
				ImageUrl: img,
				Count:    cnt,
			})
		}
	}

	gender := strings.ToLower(strings.TrimSpace(target.Gender))
	richBadge := levels.GetRichBadgeStyle(target.RichLevel)
	charmBadge := levels.GetCharmBadgeStyle(target.CharmLevel)
	primaryBadge := richBadge
	if gender == "female" {
		primaryBadge = charmBadge
	}

	age := 0
	if target.BirthYear >= 1920 {
		age = time.Now().UTC().Year() - target.BirthYear
	}

	frameID := ""
	if rawFrame, ok := docSnap.Data()["frameId"].(string); ok {
		frameID = rawFrame
	}

	c.JSON(http.StatusOK, gin.H{
		"isSelf": false,
		"profile": PublicUserProfile{
			UID:            target.UID,
			UserID:         target.UserID,
			Username:       target.Username,
			AvatarUrl:      target.AvatarUrl,
			Gender:         gender,
			Age:            age,
			Bio:            target.Bio,
			Country:        target.Country, // City & GPS coordinates strictly omitted
			RichLevel:      target.RichLevel,
			CharmLevel:     target.CharmLevel,
			RichBadge:      richBadge,
			CharmBadge:     charmBadge,
			PrimaryBadge:   primaryBadge,
			FriendsCount:   target.FriendsCount,
			FollowingCount: target.FollowingCount,
			FollowerCount:  target.FollowerCount,
			FrameId:        frameID,
			IsFollowing:    isFollowing,
			IsFriend:       isFriend,
			ReceivedGifts:  receivedGifts,
		},
	})
}

// POST /api/v1/users/:uid/follow (Protected - Atomic Follow + Mutual Friend Sync)
func FollowUser(c *gin.Context) {
	currentUID := c.GetString("uid")
	targetUID := strings.TrimSpace(c.Param("uid"))

	if currentUID == "" {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Unauthorized"})
		return
	}
	if targetUID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Target user UID is required"})
		return
	}
	if targetUID == currentUID {
		c.JSON(http.StatusBadRequest, gin.H{"error": "You cannot follow yourself"})
		return
	}

	ctx := c.Request.Context()
	currentUserRef := config.FirestoreClient.Collection("users").Doc(currentUID)
	targetUserRef := config.FirestoreClient.Collection("users").Doc(targetUID)

	myBlockRef := currentUserRef.Collection("blocked_users").Doc(targetUID)
	theirBlockRef := targetUserRef.Collection("blocked_users").Doc(currentUID)

	followingRef := currentUserRef.Collection("following").Doc(targetUID)
	followerRef := targetUserRef.Collection("followers").Doc(currentUID)
	reverseFollowingRef := targetUserRef.Collection("following").Doc(currentUID)

	myFriendRef := currentUserRef.Collection("friends").Doc(targetUID)
	targetFriendRef := targetUserRef.Collection("friends").Doc(currentUID)

	becameMutual := false

	err := config.FirestoreClient.RunTransaction(ctx, func(ctx context.Context, tx *firestore.Transaction) error {
		currentSnap, err := tx.Get(currentUserRef)
		if err != nil {
			return err
		}
		var current models.User
		if err := currentSnap.DataTo(&current); err != nil {
			return err
		}
		if current.IsBlocked || !current.IsActive {
			return errCurrentUserBlocked
		}

		targetSnap, err := tx.Get(targetUserRef)
		if err != nil {
			if status.Code(err) == codes.NotFound {
				return errTargetUserNotFound
			}
			return err
		}

		var target models.User
		if err := targetSnap.DataTo(&target); err != nil {
			return err
		}
		if target.IsBlocked || !target.IsActive || !target.IsProfileComplete {
			return errTargetUserBlocked
		}

		if b1, bErr := tx.Get(myBlockRef); bErr == nil && b1.Exists() {
			return errUsersAreBlocked
		}
		if b2, bErr := tx.Get(theirBlockRef); bErr == nil && b2.Exists() {
			return errUsersAreBlocked
		}

		followSnap, err := tx.Get(followingRef)
		if err == nil && followSnap.Exists() {
			friendSnap, fErr := tx.Get(myFriendRef)
			if fErr == nil && friendSnap.Exists() {
				becameMutual = true
			}
			return nil
		}
		if err != nil && status.Code(err) != codes.NotFound {
			return err
		}

		reverseSnap, err := tx.Get(reverseFollowingRef)
		if err != nil && status.Code(err) != codes.NotFound {
			return err
		}
		isMutual := err == nil && reverseSnap.Exists()
		becameMutual = isMutual

		now := time.Now().UTC()

		if err := tx.Set(followingRef, map[string]interface{}{
			"uid":       targetUID,
			"createdAt": now,
		}); err != nil {
			return err
		}

		if err := tx.Set(followerRef, map[string]interface{}{
			"uid":       currentUID,
			"createdAt": now,
		}); err != nil {
			return err
		}

		currentUpdates := []firestore.Update{
			{Path: "followingCount", Value: current.FollowingCount + 1},
			{Path: "updatedAt", Value: now},
		}
		targetUpdates := []firestore.Update{
			{Path: "followerCount", Value: target.FollowerCount + 1},
			{Path: "updatedAt", Value: now},
		}

		if isMutual {
			if err := tx.Set(myFriendRef, map[string]interface{}{
				"uid":       targetUID,
				"createdAt": now,
			}); err != nil {
				return err
			}
			if err := tx.Set(targetFriendRef, map[string]interface{}{
				"uid":       currentUID,
				"createdAt": now,
			}); err != nil {
				return err
			}
			currentUpdates = append(currentUpdates, firestore.Update{Path: "friendsCount", Value: current.FriendsCount + 1})
			targetUpdates = append(targetUpdates, firestore.Update{Path: "friendsCount", Value: target.FriendsCount + 1})
		}

		if err := tx.Update(currentUserRef, currentUpdates); err != nil {
			return err
		}
		return tx.Update(targetUserRef, targetUpdates)
	})

	if err != nil {
		if errors.Is(err, errCurrentUserBlocked) {
			c.JSON(http.StatusForbidden, gin.H{
				"error":        suspendedSupportMessage,
				"code":         "ACCOUNT_SUSPENDED",
				"supportEmail": models.SupportEmail,
			})
			return
		}
		if errors.Is(err, errTargetUserNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": "User not found"})
			return
		}
		if errors.Is(err, errTargetUserBlocked) || errors.Is(err, errUsersAreBlocked) {
			c.JSON(http.StatusForbidden, gin.H{"error": "User cannot be followed"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to follow user"})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"isFollowing": true,
		"isMutual":    becameMutual,
		"targetUid":   targetUID,
	})
}

// DELETE /api/v1/users/:uid/follow (Protected - Atomic Unfollow + Break Mutual Friend)
func UnfollowUser(c *gin.Context) {
	currentUID := c.GetString("uid")
	targetUID := strings.TrimSpace(c.Param("uid"))

	if currentUID == "" {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Unauthorized"})
		return
	}
	if targetUID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Target user UID is required"})
		return
	}
	if targetUID == currentUID {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid operation"})
		return
	}

	ctx := c.Request.Context()
	currentUserRef := config.FirestoreClient.Collection("users").Doc(currentUID)
	targetUserRef := config.FirestoreClient.Collection("users").Doc(targetUID)

	followingRef := currentUserRef.Collection("following").Doc(targetUID)
	followerRef := targetUserRef.Collection("followers").Doc(currentUID)

	myFriendRef := currentUserRef.Collection("friends").Doc(targetUID)
	targetFriendRef := targetUserRef.Collection("friends").Doc(currentUID)

	err := config.FirestoreClient.RunTransaction(ctx, func(ctx context.Context, tx *firestore.Transaction) error {
		currentSnap, err := tx.Get(currentUserRef)
		if err != nil {
			return err
		}
		var current models.User
		if err := currentSnap.DataTo(&current); err != nil {
			return err
		}
		if current.IsBlocked || !current.IsActive {
			return errCurrentUserBlocked
		}

		followSnap, err := tx.Get(followingRef)
		if err != nil {
			if status.Code(err) == codes.NotFound {
				return nil
			}
			return err
		}
		if !followSnap.Exists() {
			return nil
		}

		targetSnap, err := tx.Get(targetUserRef)
		if err != nil && status.Code(err) != codes.NotFound {
			return err
		}

		friendSnap, err := tx.Get(myFriendRef)
		if err != nil && status.Code(err) != codes.NotFound {
			return err
		}
		wasMutual := err == nil && friendSnap.Exists()

		now := time.Now().UTC()

		if err := tx.Delete(followingRef); err != nil {
			return err
		}
		if err := tx.Delete(followerRef); err != nil {
			return err
		}
		if wasMutual {
			if err := tx.Delete(myFriendRef); err != nil {
				return err
			}
			if err := tx.Delete(targetFriendRef); err != nil {
				return err
			}
		}

		newFollowingCount := current.FollowingCount - 1
		if newFollowingCount < 0 {
			newFollowingCount = 0
		}
		currentUpdates := []firestore.Update{
			{Path: "followingCount", Value: newFollowingCount},
			{Path: "updatedAt", Value: now},
		}
		if wasMutual {
			newFriendsCount := current.FriendsCount - 1
			if newFriendsCount < 0 {
				newFriendsCount = 0
			}
			currentUpdates = append(currentUpdates, firestore.Update{Path: "friendsCount", Value: newFriendsCount})
		}

		if err := tx.Update(currentUserRef, currentUpdates); err != nil {
			return err
		}

		if targetSnap != nil && targetSnap.Exists() {
			var target models.User
			_ = targetSnap.DataTo(&target)
			newFollowerCount := target.FollowerCount - 1
			if newFollowerCount < 0 {
				newFollowerCount = 0
			}
			targetUpdates := []firestore.Update{
				{Path: "followerCount", Value: newFollowerCount},
				{Path: "updatedAt", Value: now},
			}
			if wasMutual {
				newTargetFriendsCount := target.FriendsCount - 1
				if newTargetFriendsCount < 0 {
					newTargetFriendsCount = 0
				}
				targetUpdates = append(targetUpdates, firestore.Update{Path: "friendsCount", Value: newTargetFriendsCount})
			}

			if err := tx.Update(targetUserRef, targetUpdates); err != nil {
				return err
			}
		}

		return nil
	})

	if err != nil {
		if errors.Is(err, errCurrentUserBlocked) {
			c.JSON(http.StatusForbidden, gin.H{
				"error":        suspendedSupportMessage,
				"code":         "ACCOUNT_SUSPENDED",
				"supportEmail": models.SupportEmail,
			})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to unfollow user"})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"isFollowing": false,
		"isMutual":    false,
		"targetUid":   targetUID,
	})
}

// POST /api/v1/users/:uid/block (Protected - Max 10 blocked users, breaks all follow/friend ties)
func BlockUser(c *gin.Context) {
	currentUID := c.GetString("uid")
	targetUID := strings.TrimSpace(c.Param("uid"))

	if currentUID == "" {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Unauthorized"})
		return
	}
	if targetUID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Target user UID is required"})
		return
	}
	if targetUID == currentUID {
		c.JSON(http.StatusBadRequest, gin.H{"error": "You cannot block yourself"})
		return
	}

	ctx := c.Request.Context()
	currentUserRef := config.FirestoreClient.Collection("users").Doc(currentUID)
	targetUserRef := config.FirestoreClient.Collection("users").Doc(targetUID)
	blockedCol := currentUserRef.Collection("blocked_users")
	myBlockRef := blockedCol.Doc(targetUID)

	myFollowingRef := currentUserRef.Collection("following").Doc(targetUID)
	targetFollowerRef := targetUserRef.Collection("followers").Doc(currentUID)

	targetFollowingRef := targetUserRef.Collection("following").Doc(currentUID)
	myFollowerRef := currentUserRef.Collection("followers").Doc(targetUID)

	myFriendRef := currentUserRef.Collection("friends").Doc(targetUID)
	targetFriendRef := targetUserRef.Collection("friends").Doc(currentUID)

	finalBlockedCount := 0

	err := config.FirestoreClient.RunTransaction(ctx, func(ctx context.Context, tx *firestore.Transaction) error {
		currentSnap, err := tx.Get(currentUserRef)
		if err != nil {
			return err
		}
		var current models.User
		if err := currentSnap.DataTo(&current); err != nil {
			return err
		}
		if current.IsBlocked || !current.IsActive {
			return errCurrentUserBlocked
		}

		targetSnap, err := tx.Get(targetUserRef)
		if err != nil {
			if status.Code(err) == codes.NotFound {
				return errTargetUserNotFound
			}
			return err
		}
		var target models.User
		if err := targetSnap.DataTo(&target); err != nil {
			return err
		}

		// Read existing blocked_users inside transaction to enforce strict 10-user cap
		existingBlockedDocs, err := tx.Documents(blockedCol.Limit(maxBlockedUsers + 1)).GetAll()
		if err != nil {
			return err
		}

		alreadyBlocked := false
		for _, doc := range existingBlockedDocs {
			if doc.Ref.ID == targetUID {
				alreadyBlocked = true
				break
			}
		}

		if alreadyBlocked {
			finalBlockedCount = len(existingBlockedDocs)
			return nil
		}

		if len(existingBlockedDocs) >= maxBlockedUsers {
			finalBlockedCount = len(existingBlockedDocs)
			return errBlockLimitReached
		}

		// Check existing follow & mutual friend ties in both directions before deleting
		iFollowSnap, _ := tx.Get(myFollowingRef)
		iFollow := iFollowSnap != nil && iFollowSnap.Exists()

		theyFollowSnap, _ := tx.Get(targetFollowingRef)
		theyFollow := theyFollowSnap != nil && theyFollowSnap.Exists()

		friendSnap, _ := tx.Get(myFriendRef)
		wereFriends := friendSnap != nil && friendSnap.Exists()

		now := time.Now().UTC()

		if err := tx.Set(myBlockRef, map[string]interface{}{
			"uid":       targetUID,
			"createdAt": now,
		}); err != nil {
			return err
		}

		if iFollow {
			_ = tx.Delete(myFollowingRef)
			_ = tx.Delete(targetFollowerRef)
		}
		if theyFollow {
			_ = tx.Delete(targetFollowingRef)
			_ = tx.Delete(myFollowerRef)
		}
		if wereFriends {
			_ = tx.Delete(myFriendRef)
			_ = tx.Delete(targetFriendRef)
		}

		if iFollow || theyFollow || wereFriends {
			curFollowing := current.FollowingCount
			if iFollow && curFollowing > 0 {
				curFollowing--
			}
			curFollowers := current.FollowerCount
			if theyFollow && curFollowers > 0 {
				curFollowers--
			}
			curFriends := current.FriendsCount
			if wereFriends && curFriends > 0 {
				curFriends--
			}

			if err := tx.Update(currentUserRef, []firestore.Update{
				{Path: "followingCount", Value: curFollowing},
				{Path: "followerCount", Value: curFollowers},
				{Path: "friendsCount", Value: curFriends},
				{Path: "updatedAt", Value: now},
			}); err != nil {
				return err
			}

			tgtFollowing := target.FollowingCount
			if theyFollow && tgtFollowing > 0 {
				tgtFollowing--
			}
			tgtFollowers := target.FollowerCount
			if iFollow && tgtFollowers > 0 {
				tgtFollowers--
			}
			tgtFriends := target.FriendsCount
			if wereFriends && tgtFriends > 0 {
				tgtFriends--
			}

			if err := tx.Update(targetUserRef, []firestore.Update{
				{Path: "followingCount", Value: tgtFollowing},
				{Path: "followerCount", Value: tgtFollowers},
				{Path: "friendsCount", Value: tgtFriends},
				{Path: "updatedAt", Value: now},
			}); err != nil {
				return err
			}
		}

		finalBlockedCount = len(existingBlockedDocs) + 1
		return nil
	})

	if err != nil {
		if errors.Is(err, errCurrentUserBlocked) {
			c.JSON(http.StatusForbidden, gin.H{
				"error":        suspendedSupportMessage,
				"code":         "ACCOUNT_SUSPENDED",
				"supportEmail": models.SupportEmail,
			})
			return
		}
		if errors.Is(err, errTargetUserNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": "User not found"})
			return
		}
		if errors.Is(err, errBlockLimitReached) {
			c.JSON(http.StatusBadRequest, gin.H{
				"error":        "You can block up to 10 users only (10/10). Please unblock someone in Settings > Blocked Users first.",
				"code":         "BLOCK_LIMIT_REACHED",
				"blockedCount": finalBlockedCount,
				"maxBlocked":   maxBlockedUsers,
			})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to block user"})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"isBlocked":    true,
		"blockedCount": finalBlockedCount,
		"maxBlocked":   maxBlockedUsers,
		"targetUid":    targetUID,
	})
}

// DELETE /api/v1/users/:uid/block (Protected - Unblock a user to free slot)
func UnblockUser(c *gin.Context) {
	_, caller, ok := loadActiveUserForSettings(c)
	if !ok {
		return
	}
	currentUID := caller.UID
	targetUID := strings.TrimSpace(c.Param("uid"))

	if targetUID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Target user UID is required"})
		return
	}

	ctx := c.Request.Context()
	blockedCol := config.FirestoreClient.Collection("users").Doc(currentUID).Collection("blocked_users")
	if _, err := blockedCol.Doc(targetUID).Delete(ctx); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to unblock user"})
		return
	}

	remainingDocs, _ := blockedCol.Limit(maxBlockedUsers + 1).Documents(ctx).GetAll()
	c.JSON(http.StatusOK, gin.H{
		"isBlocked":    false,
		"blockedCount": len(remainingDocs),
		"maxBlocked":   maxBlockedUsers,
		"targetUid":    targetUID,
	})
}

// GET /api/v1/users/blocked (Protected - List up to 10 blocked users)
func GetBlockedUsersList(c *gin.Context) {
	_, caller, ok := loadActiveUserForSettings(c)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	blockedCol := config.FirestoreClient.Collection("users").Doc(caller.UID).Collection("blocked_users")

	docs, err := blockedCol.OrderBy("createdAt", firestore.Desc).Limit(maxBlockedUsers).Documents(ctx).GetAll()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to load blocked users"})
		return
	}

	if len(docs) == 0 {
		c.JSON(http.StatusOK, gin.H{
			"items":        []SocialUserCard{},
			"blockedCount": 0,
			"maxBlocked":   maxBlockedUsers,
		})
		return
	}

	userRefs := make([]*firestore.DocumentRef, 0, len(docs))
	for _, d := range docs {
		userRefs = append(userRefs, config.FirestoreClient.Collection("users").Doc(d.Ref.ID))
	}

	snaps, err := config.FirestoreClient.GetAll(ctx, userRefs)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to hydrate blocked user profiles"})
		return
	}

	items := make([]SocialUserCard, 0, len(snaps))
	for _, snap := range snaps {
		if snap == nil || !snap.Exists() {
			continue
		}
		var u models.User
		if err := snap.DataTo(&u); err != nil {
			continue
		}
		items = append(items, buildUserCard(u, false, false))
	}

	c.JSON(http.StatusOK, gin.H{
		"items":        items,
		"blockedCount": len(docs),
		"maxBlocked":   maxBlockedUsers,
	})
}

// POST /api/v1/users/:uid/report (Protected - Report Spam)
func ReportUserSpam(c *gin.Context) {
	_, caller, ok := loadActiveUserForSettings(c)
	if !ok {
		return
	}
	currentUID := caller.UID
	targetUID := strings.TrimSpace(c.Param("uid"))

	if targetUID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Target user UID is required"})
		return
	}
	if targetUID == currentUID {
		c.JSON(http.StatusBadRequest, gin.H{"error": "You cannot report yourself"})
		return
	}

	ctx := c.Request.Context()
	targetSnap, err := config.FirestoreClient.Collection("users").Doc(targetUID).Get(ctx)
	if err != nil || !targetSnap.Exists() {
		c.JSON(http.StatusNotFound, gin.H{"error": "User not found"})
		return
	}

	var target models.User
	_ = targetSnap.DataTo(&target)

	now := time.Now().UTC()
	reportID := currentUID + "_" + targetUID
	if _, err := config.FirestoreClient.Collection("reports").Doc(reportID).Set(ctx, map[string]interface{}{
		"reporterUid":    currentUID,
		"reporterUserId": caller.UserID,
		"reportedUid":    targetUID,
		"reportedUserId": target.UserID,
		"reason":         "spam",
		"status":         "pending",
		"updatedAt":      now,
	}, firestore.MergeAll); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to submit report"})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"reported": true,
		"message":  "Spam report submitted. Our team will review this profile.",
	})
}

func parseChunkLimit(raw string) int {
	n, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || n <= 0 {
		return 20
	}
	if n > 25 {
		return 25
	}
	return n
}

func paginateSocialSubcollection(
	c *gin.Context,
	caller *models.User,
	subcollection string,
	direction firestore.Direction,
	totalCount int64,
) {
	uid := caller.UID
	limit := parseChunkLimit(c.Query("limit"))
	cursorStr := strings.TrimSpace(c.Query("cursor"))

	ctx := c.Request.Context()
	userDocRef := config.FirestoreClient.Collection("users").Doc(uid)
	q := userDocRef.Collection(subcollection).OrderBy("createdAt", direction)

	if cursorStr != "" {
		cursorTime, err := time.Parse(time.RFC3339Nano, cursorStr)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid pagination cursor"})
			return
		}
		q = q.StartAfter(cursorTime)
	}

	// Fetch limit+1 to detect whether more chunks exist
	docs, err := q.Limit(limit + 1).Documents(ctx).GetAll()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch list"})
		return
	}

	hasMore := len(docs) > limit
	if hasMore {
		docs = docs[:limit]
	}

	if len(docs) == 0 {
		c.JSON(http.StatusOK, gin.H{
			"items":      []SocialUserCard{},
			"nextCursor": "",
			"hasMore":    false,
			"total":      totalCount,
		})
		return
	}

	var nextCursor string
	targetUIDs := make([]string, 0, len(docs))
	for _, d := range docs {
		targetUIDs = append(targetUIDs, d.Ref.ID)
		if data := d.Data(); data != nil {
			if rawCreated, exists := data["createdAt"]; exists {
				if ts, ok := rawCreated.(time.Time); ok {
					nextCursor = ts.UTC().Format(time.RFC3339Nano)
				}
			}
		}
	}

	// Batch-hydrate user profiles in one Firestore GetAll call
	userRefs := make([]*firestore.DocumentRef, 0, len(targetUIDs))
	followingRefs := make([]*firestore.DocumentRef, 0, len(targetUIDs))
	friendRefs := make([]*firestore.DocumentRef, 0, len(targetUIDs))

	for _, tUID := range targetUIDs {
		userRefs = append(userRefs, config.FirestoreClient.Collection("users").Doc(tUID))
		if subcollection == "followers" {
			followingRefs = append(followingRefs, userDocRef.Collection("following").Doc(tUID))
			friendRefs = append(friendRefs, userDocRef.Collection("friends").Doc(tUID))
		} else if subcollection == "following" {
			friendRefs = append(friendRefs, userDocRef.Collection("friends").Doc(tUID))
		}
	}

	profileSnaps, err := config.FirestoreClient.GetAll(ctx, userRefs)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to load user profiles"})
		return
	}

	followingMap := make(map[string]bool, len(targetUIDs))
	friendMap := make(map[string]bool, len(targetUIDs))

	if subcollection == "friends" {
		for _, tUID := range targetUIDs {
			followingMap[tUID] = true
			friendMap[tUID] = true
		}
	} else if subcollection == "following" {
		for _, tUID := range targetUIDs {
			followingMap[tUID] = true
		}
		if fSnaps, err := config.FirestoreClient.GetAll(ctx, friendRefs); err == nil {
			for _, fs := range fSnaps {
				if fs != nil && fs.Exists() {
					friendMap[fs.Ref.ID] = true
				}
			}
		}
	} else if subcollection == "followers" {
		if folSnaps, err := config.FirestoreClient.GetAll(ctx, followingRefs); err == nil {
			for _, fs := range folSnaps {
				if fs != nil && fs.Exists() {
					followingMap[fs.Ref.ID] = true
				}
			}
		}
		if frSnaps, err := config.FirestoreClient.GetAll(ctx, friendRefs); err == nil {
			for _, fs := range frSnaps {
				if fs != nil && fs.Exists() {
					friendMap[fs.Ref.ID] = true
				}
			}
		}
	}

	items := make([]SocialUserCard, 0, len(profileSnaps))
	for _, snap := range profileSnaps {
		if snap == nil || !snap.Exists() {
			continue
		}
		var u models.User
		if err := snap.DataTo(&u); err != nil {
			continue
		}
		if u.IsBlocked || !u.IsActive || !u.IsProfileComplete {
			continue
		}
		items = append(items, buildUserCard(u, followingMap[u.UID], friendMap[u.UID]))
	}

	if !hasMore {
		nextCursor = ""
	}

	c.JSON(http.StatusOK, gin.H{
		"items":      items,
		"nextCursor": nextCursor,
		"hasMore":    hasMore,
		"total":      totalCount,
	})
}

// GET /api/v1/users/friends?limit=20&cursor=... (Mutual Friends: createdAt DESC)
func GetFriendsList(c *gin.Context) {
	_, caller, ok := loadActiveUserForSettings(c)
	if !ok {
		return
	}
	paginateSocialSubcollection(c, caller, "friends", firestore.Desc, caller.FriendsCount)
}

// GET /api/v1/users/following?limit=20&cursor=... (Last followed user at TOP: createdAt DESC)
func GetFollowingList(c *gin.Context) {
	_, caller, ok := loadActiveUserForSettings(c)
	if !ok {
		return
	}
	paginateSocialSubcollection(c, caller, "following", firestore.Desc, caller.FollowingCount)
}

// GET /api/v1/users/followers?limit=20&cursor=... (Last follower at BOTTOM: createdAt ASC)
func GetFollowersList(c *gin.Context) {
	_, caller, ok := loadActiveUserForSettings(c)
	if !ok {
		return
	}
	paginateSocialSubcollection(c, caller, "followers", firestore.Asc, caller.FollowerCount)
}

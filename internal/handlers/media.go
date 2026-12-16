package handlers

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	crand "crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	mrand "math/rand"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/rsavnani18/vibelive-server/internal/config"
	"github.com/rsavnani18/vibelive-server/internal/models"
)

// GET /api/v1/imagekit/auth (Protected)
func GetImageKitAuth(c *gin.Context) {
	uid := c.GetString("uid")
	if uid == "" {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Unauthorized"})
		return
	}

	if !config.ImageKit.Configured {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "ImageKit not configured"})
		return
	}

	snap, err := config.FirestoreClient.Collection("users").Doc(uid).Get(c.Request.Context())
	if err == nil && snap.Exists() {
		var user models.User
		if err := snap.DataTo(&user); err == nil {
			if user.IsBlocked || !user.IsActive {
				c.JSON(http.StatusForbidden, gin.H{
					"error":        suspendedSupportMessage,
					"code":         "ACCOUNT_SUSPENDED",
					"supportEmail": models.SupportEmail,
				})
				return
			}

			purpose := strings.ToLower(strings.TrimSpace(c.Query("purpose")))
			if purpose == "avatar" {
				now := time.Now().UTC()
				if locked, nextAt, rem := checkCooldown(user.AvatarUpdatedAt, avatarCooldown, now); locked {
					c.JSON(http.StatusTooManyRequests, gin.H{
						"error":       fmt.Sprintf("You can change your avatar once every 24 hours. Try again in %s.", formatRemainingDuration(rem)),
						"nextAllowed": nextAt.Format(time.RFC3339),
					})
					return
				}
			}
		}
	}

	tokenBytes := make([]byte, 16)
	if _, err := crand.Read(tokenBytes); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to generate token"})
		return
	}
	token := hex.EncodeToString(tokenBytes)

	expire := strconv.FormatInt(time.Now().Add(30*time.Minute).Unix(), 10)

	mac := hmac.New(sha1.New, []byte(config.ImageKit.PrivateKey))
	mac.Write([]byte(token + expire))
	signature := hex.EncodeToString(mac.Sum(nil))

	c.JSON(http.StatusOK, gin.H{
		"token":       token,
		"expire":      expire,
		"signature":   signature,
		"publicKey":   config.ImageKit.PublicKey,
		"urlEndpoint": config.ImageKit.URLEndpoint,
	})
}

func generateZegoToken04(appID uint32, userID string, secret string, effectiveTimeInSeconds int64, payload string) (string, error) {
	if len(secret) != 32 {
		return "", fmt.Errorf("server secret must be 32 characters")
	}

	now := time.Now().Unix()
	expire := now + effectiveTimeInSeconds
	nonce := mrand.New(mrand.NewSource(time.Now().UnixNano())).Int31()

	tokenInfo := map[string]interface{}{
		"app_id":  appID,
		"user_id": userID,
		"nonce":   nonce,
		"ctime":   now,
		"expire":  expire,
		"payload": payload,
	}

	plainText, err := json.Marshal(tokenInfo)
	if err != nil {
		return "", err
	}

	iv := make([]byte, 12)
	if _, err := crand.Read(iv); err != nil {
		return "", err
	}

	block, err := aes.NewCipher([]byte(secret))
	if err != nil {
		return "", err
	}

	aesGCM, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}

	cipherText := aesGCM.Seal(nil, iv, plainText, nil)

	buf := new(bytes.Buffer)
	_ = binary.Write(buf, binary.BigEndian, expire)
	_ = binary.Write(buf, binary.BigEndian, uint16(len(iv)))
	buf.Write(iv)
	_ = binary.Write(buf, binary.BigEndian, uint16(len(cipherText)))
	buf.Write(cipherText)
	buf.WriteByte(1)

	return "04" + base64.StdEncoding.EncodeToString(buf.Bytes()), nil
}

// POST /api/v1/zego/token (Protected - Active Non-Blocked Accounts Only)
func GetZegoToken(c *gin.Context) {
	_, user, ok := loadActiveUserForSettings(c)
	if !ok {
		return
	}

	if !config.Zego.Configured {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "ZegoCloud not configured"})
		return
	}

	var req struct {
		RoomID string `json:"roomId"`
	}
	_ = c.ShouldBindJSON(&req)

	token, err := generateZegoToken04(config.Zego.AppID, user.UID, config.Zego.ServerSecret, 7200, "")
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to generate Zego token"})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"appId":  config.Zego.AppID,
		"token":  token,
		"userId": user.UID,
		"roomId": req.RoomID,
	})
}

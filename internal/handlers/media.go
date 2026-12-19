package handlers

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/rsavnani18/vibelive-server/internal/config"
	"github.com/rsavnani18/vibelive-server/internal/models"
)

type zegoRoomTokenPayload struct {
	RoomID       string      `json:"room_id"`
	Privilege    map[int]int `json:"privilege"`
	StreamIDList []string    `json:"stream_id_list"`
}

// GET /api/v1/imagekit/auth (Protected - Active Non-Blocked Accounts Only)
func GetImageKitAuth(c *gin.Context) {
	c.Header("Cache-Control", "no-store, no-cache, must-revalidate, private")
	c.Header("Pragma", "no-cache")
	c.Header("Expires", "0")

	if !config.ImageKit.Configured {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "ImageKit not configured"})
		return
	}
	if config.FirestoreClient == nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Database service unavailable"})
		return
	}

	_, user, ok := loadActiveUserForSettings(c)
	if !ok {
		return
	}

	purpose := strings.ToLower(strings.TrimSpace(c.Query("purpose")))
	folder := ""
	switch purpose {
	case "avatar":
		now := time.Now().UTC()
		if locked, nextAt, rem := checkCooldown(user.AvatarUpdatedAt, avatarCooldown, now); locked {
			c.JSON(http.StatusTooManyRequests, gin.H{
				"error":       fmt.Sprintf("You can change your avatar once every 24 hours. Try again in %s.", formatRemainingDuration(rem)),
				"nextAllowed": nextAt.Format(time.RFC3339),
			})
			return
		}
		folder = "/vibelive/avatars"
	case "party":
		folder = models.PartyRoomImageKitFolder
	}

	tokenBytes := make([]byte, 16)
	if _, err := rand.Read(tokenBytes); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to generate token"})
		return
	}
	token := hex.EncodeToString(tokenBytes)

	expire := strconv.FormatInt(time.Now().UTC().Add(30*time.Minute).Unix(), 10)

	mac := hmac.New(sha1.New, []byte(config.ImageKit.PrivateKey))
	mac.Write([]byte(token + expire))
	signature := hex.EncodeToString(mac.Sum(nil))

	resp := gin.H{
		"token":       token,
		"expire":      expire,
		"signature":   signature,
		"publicKey":   config.ImageKit.PublicKey,
		"urlEndpoint": config.ImageKit.URLEndpoint,
	}
	if folder != "" {
		resp["folder"] = folder
	}

	c.JSON(http.StatusOK, resp)
}

func generateZegoToken04(appID uint32, userID string, secret string, effectiveTimeInSeconds int64, payload string) (string, error) {
	if len(secret) != 32 {
		return "", fmt.Errorf("server secret must be 32 characters")
	}

	now := time.Now().Unix()
	expire := now + effectiveTimeInSeconds

	var nonceBytes [4]byte
	if _, err := rand.Read(nonceBytes[:]); err != nil {
		return "", err
	}
	nonce := int32(binary.BigEndian.Uint32(nonceBytes[:]) & 0x7fffffff)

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
	if _, err := rand.Read(iv); err != nil {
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

// generatePartyZegoToken pins a Zego Token04 strictly to one roomId and the caller's own streamId.
func generatePartyZegoToken(appID uint32, userID, roomID, secret string, effectiveTimeInSeconds int64) (string, error) {
	if strings.TrimSpace(roomID) == "" || strings.TrimSpace(userID) == "" {
		return "", fmt.Errorf("roomId and userId are required for Zego token")
	}
	payloadBytes, err := json.Marshal(zegoRoomTokenPayload{
		RoomID: roomID,
		Privilege: map[int]int{
			1: 1, // Room login allowed only for roomID
			2: 1, // Audio publish allowed only for stream_id_list in roomID
		},
		StreamIDList: []string{fmt.Sprintf("vl_%s_%s", roomID, userID)},
	})
	if err != nil {
		return "", err
	}
	return generateZegoToken04(appID, userID, secret, effectiveTimeInSeconds, string(payloadBytes))
}

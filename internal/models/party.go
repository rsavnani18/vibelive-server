package models

import "time"

const (
	PartyLayoutSix           = 6
	PartyLayoutNine          = 9
	PartyMaxSeats            = 9
	PartyRoomImageKitFolder  = "/vibelive/party-rooms"
	PartyOwnerOfflineGrace   = 90 * time.Second
	PartyHeartbeatStaleAfter = 120 * time.Second
	PartyChatRetentionMs     = int64(2 * 60 * 1000) // Ephemeral chat trim window (2 min)
	PartyMaxChatLength       = 220
)

// PartySeatedAvatar holds lightweight occupied seat preview info for Home cards.
type PartySeatedAvatar struct {
	SeatNumber int    `firestore:"seatNumber" json:"seatNumber"`
	UID        string `firestore:"uid" json:"uid"`
	AvatarUrl  string `firestore:"avatarUrl" json:"avatarUrl"`
	IsOwner    bool   `firestore:"isOwner" json:"isOwner"`
}

// PartyRoom lives in client-readable Firestore `party_rooms/{roomId}` (roomId = 9-digit owner userId).
// Write access is strictly Go backend only. Zero location fields (city/lat/lng) are stored here.
type PartyRoom struct {
	RoomID          string              `firestore:"roomId" json:"roomId"`
	OwnerUID        string              `firestore:"ownerUid" json:"ownerUid"`
	OwnerUserID     string              `firestore:"ownerUserId" json:"ownerUserId"`
	OwnerUsername   string              `firestore:"ownerUsername" json:"ownerUsername"`
	OwnerAvatarUrl  string              `firestore:"ownerAvatarUrl" json:"ownerAvatarUrl"`
	OwnerGender     string              `firestore:"ownerGender" json:"ownerGender"`
	OwnerRichLevel  int                 `firestore:"ownerRichLevel" json:"ownerRichLevel"`
	OwnerCharmLevel int                 `firestore:"ownerCharmLevel" json:"ownerCharmLevel"`
	ThumbnailUrl    string              `firestore:"thumbnailUrl" json:"thumbnailUrl"`
	SeatLayout      int                 `firestore:"seatLayout" json:"seatLayout"`
	IsActive        bool                `firestore:"isActive" json:"isActive"`
	SessionID       string              `firestore:"sessionId" json:"sessionId"`
	ZegoAppID       uint32              `firestore:"zegoAppId" json:"zegoAppId"`
	MemberCount     int                 `firestore:"memberCount" json:"memberCount"`
	SeatedCount     int                 `firestore:"seatedCount" json:"seatedCount"`
	SeatedAvatars   []PartySeatedAvatar `firestore:"seatedAvatars" json:"seatedAvatars"`

	// Hybrid Popular ranking signals (no rank badge shown in UI)
	ActivityScore  int64     `firestore:"activityScore" json:"activityScore"`
	SeatEventCount int64     `firestore:"seatEventCount" json:"seatEventCount"`
	GameEventCount int64     `firestore:"gameEventCount" json:"gameEventCount"`
	HasActiveGame  bool      `firestore:"hasActiveGame" json:"hasActiveGame"`
	GiftCoinsTotal int64     `firestore:"giftCoinsTotal" json:"giftCoinsTotal"`
	GiftEventCount int64     `firestore:"giftEventCount" json:"giftEventCount"`
	LastActivityAt time.Time `firestore:"lastActivityAt" json:"lastActivityAt"`

	StartedAt       *time.Time `firestore:"startedAt,omitempty" json:"startedAt,omitempty"`
	EndedAt         *time.Time `firestore:"endedAt,omitempty" json:"endedAt,omitempty"`
	LastHeartbeatAt *time.Time `firestore:"lastHeartbeatAt,omitempty" json:"lastHeartbeatAt,omitempty"`
	CreatedAt       time.Time  `firestore:"createdAt" json:"createdAt"`
	UpdatedAt       time.Time  `firestore:"updatedAt" json:"updatedAt"`
}

// PartyRoomGeo lives in server-only Firestore `party_room_geo/{roomId}` (default-denied to clients).
// Used exclusively by /api/v1/party/nearby to sort roomIds without exposing coordinates.
type PartyRoomGeo struct {
	RoomID      string    `firestore:"roomId"`
	OwnerUID    string    `firestore:"ownerUid"`
	IsActive    bool      `firestore:"isActive"`
	HasLocation bool      `firestore:"hasLocation"`
	Lat         float64   `firestore:"lat"`
	Lng         float64   `firestore:"lng"`
	UpdatedAt   time.Time `firestore:"updatedAt"`
}

// PartyRTMeta maps to RTDB `party_rooms/{roomId}/meta` (server-only write).
type PartyRTMeta struct {
	RoomID          string `json:"roomId"`
	OwnerUID        string `json:"ownerUid"`
	OwnerUserID     string `json:"ownerUserId"`
	OwnerUsername   string `json:"ownerUsername"`
	OwnerAvatarUrl  string `json:"ownerAvatarUrl"`
	ThumbnailUrl    string `json:"thumbnailUrl"`
	SeatLayout      int    `json:"seatLayout"`
	ZegoAppID       uint32 `json:"zegoAppId"`
	IsActive        bool   `json:"isActive"`
	SessionID       string `json:"sessionId"`
	StartedAt       int64  `json:"startedAt"`
	EndedAt         int64  `json:"endedAt"`
	LastHeartbeatAt int64  `json:"lastHeartbeatAt"`
}

// PartyOwnerStatus maps to RTDB `party_rooms/{roomId}/ownerStatus`.
type PartyOwnerStatus struct {
	Online    bool   `json:"online"`
	LastSeen  int64  `json:"lastSeen"`
	OfflineAt int64  `json:"offlineAt"`
	SessionID string `json:"sessionId"`
}

// PartyProfileSnapshot maps to server-only RTDB `party_rooms/{roomId}/profiles/{uid}`.
// Hardened RTDB rules verify chat, presence, and seat identity against this snapshot.
type PartyProfileSnapshot struct {
	UID        string `json:"uid"`
	UserID     string `json:"userId"`
	Username   string `json:"username"`
	AvatarUrl  string `json:"avatarUrl"`
	Gender     string `json:"gender"`
	RichLevel  int    `json:"richLevel"`
	CharmLevel int    `json:"charmLevel"`
	SessionID  string `json:"sessionId"`
	UpdatedAt  int64  `json:"updatedAt"`
}

// PartySeatState maps to RTDB `party_rooms/{roomId}/seats/seat_{1..9}`.
type PartySeatState struct {
	SeatNumber   int    `json:"seatNumber"`
	UID          string `json:"uid,omitempty"`
	UserID       string `json:"userId,omitempty"`
	Username     string `json:"username,omitempty"`
	AvatarUrl    string `json:"avatarUrl,omitempty"`
	Gender       string `json:"gender,omitempty"`
	RichLevel    int    `json:"richLevel,omitempty"`
	CharmLevel   int    `json:"charmLevel,omitempty"`
	IsOwner      bool   `json:"isOwner,omitempty"`
	Muted        bool   `json:"muted"`
	MutedByOwner bool   `json:"mutedByOwner"`
	Locked       bool   `json:"locked"`
	GiftCount    int64  `json:"giftCount"`
	JoinedAt     int64  `json:"joinedAt,omitempty"`
}

// PartyPresenceState maps to RTDB `party_rooms/{roomId}/presence/{uid}`.
type PartyPresenceState struct {
	UID        string `json:"uid"`
	UserID     string `json:"userId"`
	Username   string `json:"username"`
	AvatarUrl  string `json:"avatarUrl"`
	Gender     string `json:"gender"`
	RichLevel  int    `json:"richLevel"`
	CharmLevel int    `json:"charmLevel"`
	Role       string `json:"role"` // "owner" | "speaker" | "audience"
	OnlineAt   int64  `json:"onlineAt"`
}

// PartyChatMessage maps to ephemeral RTDB `party_rooms/{roomId}/chat/{msgId}`.
// Clients may write only type="text"; system/gift/game messages are server-only.
type PartyChatMessage struct {
	Type            string `json:"type"` // "text" | "system" | "gift" | "game"
	SessionID       string `json:"sessionId"`
	SenderUID       string `json:"senderUid,omitempty"`
	SenderUserID    string `json:"senderUserId,omitempty"`
	SenderName      string `json:"senderName,omitempty"`
	SenderRichLevel int    `json:"senderRichLevel,omitempty"`
	Text            string `json:"text"`
	GiftName        string `json:"giftName,omitempty"`
	GiftCount       int    `json:"giftCount,omitempty"`
	GiftCoins       int64  `json:"giftCoins,omitempty"`
	TargetName      string `json:"targetName,omitempty"`
	GameName        string `json:"gameName,omitempty"`
	WinCoins        int64  `json:"winCoins,omitempty"`
	CreatedAt       int64  `json:"createdAt"`
}

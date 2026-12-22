package models

import "time"

const (
	DefaultMaleAvatar   = "https://ik.imagekit.io/sifi5k0yk6/male-avatar.webp?updatedAt=1796140726696"
	DefaultFemaleAvatar = "https://ik.imagekit.io/sifi5k0yk6/female-avatar.webp?updatedAt=1796140722855"
	SupportEmail        = "codevix26@gmail.com"
)

type User struct {
	UID                string     `firestore:"uid" json:"uid"`
	UserID             string     `firestore:"userId" json:"userId"`
	Username           string     `firestore:"username" json:"username"`
	Email              string     `firestore:"email" json:"email"`
	Role               string     `firestore:"role" json:"role"`
	MPINHash           string     `firestore:"mpinHash,omitempty" json:"-"`
	HasMPIN            bool       `firestore:"hasMpin" json:"hasMpin"`
	MPINEnabled        bool       `firestore:"mpinEnabled" json:"mpinEnabled"`
	IsProfileComplete  bool       `firestore:"isProfileComplete" json:"isProfileComplete"`
	IsBlocked          bool       `firestore:"isBlocked" json:"isBlocked"`
	Gender             string     `firestore:"gender" json:"gender"`
	BirthYear          int        `firestore:"birthYear" json:"birthYear"`
	AvatarUrl          string     `firestore:"avatarUrl" json:"avatarUrl"`
	Bio                string     `firestore:"bio" json:"bio"`
	WalletBalance      int64      `firestore:"walletBalance" json:"walletBalance"`
	EarningsBalance    int64      `firestore:"earningsBalance" json:"earningsBalance"`
	IsSeller           bool       `firestore:"isSeller" json:"isSeller"`
	SellerBalance      int64      `firestore:"sellerBalance" json:"sellerBalance"`
	TotalSentCoins     int64      `firestore:"totalSentCoins" json:"totalSentCoins"`
	RichLevel          int        `firestore:"richLevel" json:"richLevel"`
	TotalReceivedCoins int64      `firestore:"totalReceivedCoins" json:"totalReceivedCoins"`
	CharmLevel         int        `firestore:"charmLevel" json:"charmLevel"`
	Lat                float64    `firestore:"lat" json:"lat"`
	Lng                float64    `firestore:"lng" json:"lng"`
	City               string     `firestore:"city" json:"city"`
	Country            string     `firestore:"country" json:"country"`
	FriendsCount       int64      `firestore:"friendsCount" json:"friendsCount"`
	FollowerCount      int64      `firestore:"followerCount" json:"followerCount"`
	FollowingCount     int64      `firestore:"followingCount" json:"followingCount"`
	AvatarUpdatedAt    *time.Time `firestore:"avatarUpdatedAt,omitempty" json:"avatarUpdatedAt,omitempty"`
	UsernameUpdatedAt  *time.Time `firestore:"usernameUpdatedAt,omitempty" json:"usernameUpdatedAt,omitempty"`
	BioUpdatedAt       *time.Time `firestore:"bioUpdatedAt,omitempty" json:"bioUpdatedAt,omitempty"`
	MPINUpdatedAt      *time.Time `firestore:"mpinUpdatedAt,omitempty" json:"mpinUpdatedAt,omitempty"`
	IsActive           bool       `firestore:"isActive" json:"isActive"`
	CreatedAt          time.Time  `firestore:"createdAt" json:"createdAt"`
	UpdatedAt          time.Time  `firestore:"updatedAt" json:"updatedAt"`
	LastSeen           time.Time  `firestore:"lastSeen" json:"lastSeen"`
}

// UserSecret lives exclusively in private `user_secrets/{uid}` collection
type UserSecret struct {
	MPINHash           string     `firestore:"mpinHash,omitempty"`
	FailedMPINAttempts int        `firestore:"failedMpinAttempts"`
	MPINLockStage      int        `firestore:"mpinLockStage"` // 0: none, 1: 30m lock applied, 2: 12h lock applied
	MPINLockedUntil    *time.Time `firestore:"mpinLockedUntil,omitempty"`
	MPINOTPHash        string     `firestore:"mpinOtpHash,omitempty"`
	MPINOTPExpiresAt   *time.Time `firestore:"mpinOtpExpiresAt,omitempty"`
	MPINOTPAttempts    int        `firestore:"mpinOtpAttempts"`
	MPINOTPSentAt      *time.Time `firestore:"mpinOtpSentAt,omitempty"`
	MPINOTPWindowStart *time.Time `firestore:"mpinOtpWindowStart,omitempty"`
	MPINOTPHourlyCount int        `firestore:"mpinOtpHourlyCount"`
	UpdatedAt          time.Time  `firestore:"updatedAt"`
}

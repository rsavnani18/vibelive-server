package bots

import "time"

const (
	BotsCollection      = "game_bots"
	SchedulesCollection = "game_bot_schedules"

	DefaultBotWallet         int64 = 5_000_000
	DefaultBotCount                = 500
	MinRoundBotParticipation       = 30
	MaxRoundBotParticipation       = 80
	DefaultBotMinBet         int64 = 1_000
	DefaultBotMaxBet         int64 = 50_000
	ReactiveWaveCutoffMs     int64 = 12_000 // Final 12s wave reacts to live real-user lead car
	MinBetWindowOffsetMs     int64 = 800
	MaxBetWindowTailGapMs    int64 = 1_200
)

type OptionTier string

const (
	TierHigh    OptionTier = "high"
	TierMid     OptionTier = "mid"
	TierJackpot OptionTier = "jackpot"
)

type OptionSpec struct {
	ID   string     `firestore:"id" json:"id"`
	Tier OptionTier `firestore:"tier" json:"tier"`
}

type BotProfile struct {
	UID            string    `firestore:"uid" json:"uid"`
	UserID         string    `firestore:"userId" json:"userId"`
	Username       string    `firestore:"username" json:"username"`
	Gender         string    `firestore:"gender" json:"gender"`
	AvatarUrl      string    `firestore:"avatarUrl" json:"avatarUrl"`
	RichLevel      int       `firestore:"richLevel" json:"richLevel"`
	CharmLevel     int       `firestore:"charmLevel" json:"charmLevel"`
	TotalSentCoins int64     `firestore:"totalSentCoins" json:"totalSentCoins"`
	WalletBalance  int64     `firestore:"walletBalance" json:"walletBalance"`
	IsBot          bool      `firestore:"isBot" json:"isBot"`
	IsActive       bool      `firestore:"isActive" json:"isActive"`
	CreatedAt      time.Time `firestore:"createdAt" json:"createdAt"`
	UpdatedAt      time.Time `firestore:"updatedAt" json:"updatedAt"`
}

type RoundPlanRequest struct {
	GameID         string
	RoundID        string
	BettingStartMs int64
	BettingEndMs   int64
	Options        []OptionSpec
	MinBet         int64
	MaxBet         int64
}

type ScheduledBotAction struct {
	BotUID    string           `json:"botUid"`
	UserID    string           `json:"userId"`
	Username  string           `json:"username"`
	AvatarUrl string           `json:"avatarUrl"`
	Gender    string           `json:"gender"`
	RichLevel int              `json:"richLevel"`
	Strategy  string           `json:"strategy"`
	FireAtMs  int64            `json:"fireAtMs"`
	Bets      map[string]int64 `json:"bets"`
	TotalBet  int64            `json:"totalBet"`
}

type LivePoolSnapshot struct {
	ParticipantsCount int              `json:"participantsCount"`
	TotalPool         int64            `json:"totalPool"`
	OptionPools       map[string]int64 `json:"optionPools"`
	OptionBettors     map[string]int   `json:"optionBettors"`
	AllBotsDone       bool             `json:"allBotsDone"`
}

type BotRoundResult struct {
	UID       string `json:"uid"`
	UserID    string `json:"userId"`
	Username  string `json:"username"`
	AvatarUrl string `json:"avatarUrl"`
	Gender    string `json:"gender"`
	RichLevel int    `json:"richLevel"`
	BetAmount int64  `json:"betAmount"`
	WinAmount int64  `json:"winAmount"`
	IsBot     bool   `json:"-"`
}

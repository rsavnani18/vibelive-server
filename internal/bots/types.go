package bots

import "time"

const (
	BotsCollection      = "game_bots"
	SchedulesCollection = "game_bot_schedules"

	DefaultBotWallet      int64 = 1_000_000 // 10,00,000 diamonds
	BotAutoRefillFloor    int64 = 50_000
	DefaultBotCount             = 75
	MaxBotSeedRichLevel         = 30
	MinBetWindowOffsetMs  int64 = 800
	MaxBetWindowTailGapMs int64 = 1200
)

// OptionTier tells the bot engine which betting bucket an option belongs to.
// Games with 3 options (Car Race) use High/Mid/Jackpot.
// Games with 2 options (Flip Coin) use High/Mid; N-option games (Lucky Number) can tag multiple options per tier.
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

// BotProfile lives in private Firestore collection `game_bots/{uid}` (never exposed to client rules/search).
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

// RoundPlanRequest is passed by any game (car_race, lucky_number, flip_coin) when starting a round.
type RoundPlanRequest struct {
	GameID         string
	RoundID        string
	BettingStartMs int64
	BettingEndMs   int64
	Options        []OptionSpec
	MinBet         int64 // Default: 100
	MaxBet         int64 // Default: 15000
}

// ScheduledBotAction represents one bot's complete bet(s) in a round, firing at FireAtMs.
type ScheduledBotAction struct {
	BotUID    string           `firestore:"botUid" json:"botUid"`
	UserID    string           `firestore:"userId" json:"userId"`
	Username  string           `firestore:"username" json:"username"`
	AvatarUrl string           `firestore:"avatarUrl" json:"avatarUrl"`
	Gender    string           `firestore:"gender" json:"gender"`
	RichLevel int              `firestore:"richLevel" json:"richLevel"`
	Strategy  string           `firestore:"strategy" json:"strategy"`
	FireAtMs  int64            `firestore:"fireAtMs" json:"fireAtMs"`
	Bets      map[string]int64 `firestore:"bets" json:"bets"` // optionId -> diamonds
	TotalBet  int64            `firestore:"totalBet" json:"totalBet"`
}

// RoundScheduleDoc is persisted in `game_bot_schedules/{gameId}_{roundId}` for stateless Vercel serverless ticks.
type RoundScheduleDoc struct {
	GameID         string               `firestore:"gameId"`
	RoundID        string               `firestore:"roundId"`
	BettingStartMs int64                `firestore:"bettingStartMs"`
	BettingEndMs   int64                `firestore:"bettingEndMs"`
	Actions        []ScheduledBotAction `firestore:"actions"` // Sorted ascending by FireAtMs
	AppliedCount   int                  `firestore:"appliedCount"`
	Participants   int                  `firestore:"participants"`
	TotalPool      int64                `firestore:"totalPool"`
	OptionPools    map[string]int64     `firestore:"optionPools"`
	OptionBettors  map[string]int       `firestore:"optionBettors"`
	Settled        bool                 `firestore:"settled"`
	WinningOption  string               `firestore:"winningOption,omitempty"`
	CreatedAt      time.Time            `firestore:"createdAt"`
	UpdatedAt      time.Time            `firestore:"updatedAt"`
}

// LivePoolSnapshot is returned by AdvanceDueBets so the game handler can push exact real-time totals to RTDB.
type LivePoolSnapshot struct {
	NewlyFired        []ScheduledBotAction `json:"newlyFired"`
	ParticipantsCount int                  `json:"participantsCount"`
	TotalPool         int64                `json:"totalPool"`
	OptionPools       map[string]int64     `json:"optionPools"`
	OptionBettors     map[string]int       `json:"optionBettors"`
	AllBotsDone       bool                 `json:"allBotsDone"`
}

// BotRoundResult is merged with real users for previous 20 games history & leaderboards.
// Displays only betAmount & winAmount (e.g. Bet: 1000, Win: 988) with non-clickable avatar/username.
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

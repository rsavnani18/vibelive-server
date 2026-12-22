package bots

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"math"
	"sort"
	"strings"

	"github.com/rsavnani18/vibelive-server/internal/levels"
	"github.com/rsavnani18/vibelive-server/internal/models"
)

// detRNG is a fast, deterministic xorshift64* PRNG seeded from SHA-256 so every serverless
// instance computes the exact same 30..80 bots and bets for a round with ZERO DB reads/writes.
type detRNG struct {
	state uint64
}

func newDetRNG(seed string) *detRNG {
	sum := sha256.Sum256([]byte(seed))
	s := binary.LittleEndian.Uint64(sum[:8])
	if s == 0 {
		s = 0x9e3779b97f4a7c15
	}
	return &detRNG{state: s}
}

func (r *detRNG) nextU64() uint64 {
	x := r.state
	x ^= x >> 12
	x ^= x << 25
	x ^= x >> 27
	r.state = x
	return x * 2685821657736338717
}

func (r *detRNG) intn(maxExclusive int) int {
	if maxExclusive <= 1 {
		return 0
	}
	return int(r.nextU64() % uint64(maxExclusive))
}

func (r *detRNG) int64Range(minInc, maxInc int64) int64 {
	if maxInc <= minInc {
		return minInc
	}
	span := uint64(maxInc - minInc + 1)
	return minInc + int64(r.nextU64()%span)
}

var (
	// High-value realistic diamond slabs so 30..80 bots easily build a 5,00,000+ pool
	bigBotBetSlabs = []int64{
		1000, 1500, 2000, 3000, 5000, 7500,
		10000, 12000, 15000, 20000, 25000, 30000, 40000, 50000,
	}

	maleFirstNames = []string{
		"Aarav", "Vivaan", "Aditya", "Vihaan", "Arjun", "Sai", "Reyansh", "Ayaan",
		"Krishna", "Ishaan", "Shaurya", "Atharv", "Dhruv", "Kabir", "Rohan", "Dev",
		"Karan", "Yash", "Rishi", "Varun", "Siddharth", "Harsh", "Pranav", "Nikhil",
		"Ankit", "Rahul", "Amit", "Vikram", "Raj", "Sagar", "Tushar", "Mayank",
		"Deepak", "Manish", "Gaurav", "Kunal", "Mohit", "Abhishek", "Sumit", "Akash",
		"Tarun", "Piyush", "Shubham", "Ritik", "Chirag", "Parth", "Darshan", "Jay",
		"Uday", "Kartik", "Samar", "Lakshya", "Aryan", "Arnav", "Om", "Rudra",
		"Tejas", "Soham", "Neel", "Mihir",
	}

	femaleFirstNames = []string{
		"Aanya", "Diya", "Myra", "Ananya", "Pari", "Saanvi", "Aadhya", "Kiara",
		"Riya", "Kavya", "Ira", "Navya", "Meera", "Nisha", "Pooja", "Neha",
		"Priya", "Sneha", "Simran", "Khushi", "Tanya", "Shreya", "Aditi", "Aishwarya",
		"Anjali", "Divya", "Komal", "Payal", "Swati", "Sakshi", "Kriti", "Muskan",
		"Shruti", "Ishita", "Mansi", "Nandini", "Palak", "Roshni", "Sonia", "Kajal",
		"Bhavna", "Mahima", "Jhanvi", "Vanshika", "Prachi", "Ridhi", "Sanya", "Tara",
		"Zoya", "Alia", "Avni", "Charvi", "Esha", "Gauri", "Heena", "Jiya",
		"Lavanya", "Mahi", "Nidhi", "Rashi",
	}

	nameTags = []string{
		"Sharma", "Verma", "Patel", "Mehta", "Joshi", "Rao", "Singh", "Kapoor",
		"Gupta", "Malhotra", "Nair", "Kulkarni", "Shah", "Desai", "Chopra", "Bhatia",
		"Thakur", "Yadav", "Chauhan", "Bansal", "Vibes", "Live", "Official", "Star",
		"Gamer", "Pro", "XO", "99", "07", "24", "77", "88", "01", "21", "44", "66",
	}

	botRoster []BotProfile
)

func init() {
	botRoster = buildInMemoryRoster(DefaultBotCount)
}

func buildInMemoryRoster(count int) []BotProfile {
	rng := newDetRNG("vibelive-zero-cost-500-bot-roster-v1")
	roster := make([]BotProfile, 0, count)
	usedNames := make(map[string]bool, count)
	usedUserIDs := make(map[string]bool, count)

	for i := 1; i <= count; i++ {
		isFemale := i%2 == 0
		gender := "male"
		avatar := models.DefaultMaleAvatar
		pool := maleFirstNames
		if isFemale {
			gender = "female"
			avatar = models.DefaultFemaleAvatar
			pool = femaleFirstNames
		}

		var username string
		for attempt := 0; attempt < 60; attempt++ {
			first := pool[rng.intn(len(pool))]
			tag := nameTags[rng.intn(len(nameTags))]
			cand := first + " " + tag
			if attempt > 20 {
				cand = fmt.Sprintf("%s_%d", first, 100+rng.intn(900))
			}
			if len(cand) <= 20 && !usedNames[cand] {
				usedNames[cand] = true
				username = cand
				break
			}
		}
		if username == "" {
			username = fmt.Sprintf("VibePlayer%03d", i)
		}

		var userID string
		for {
			cand := fmt.Sprintf("%d", 810_000_000+rng.intn(89_999_999))
			if !usedUserIDs[cand] {
				usedUserIDs[cand] = true
				userID = cand
				break
			}
		}

		roll := rng.intn(100)
		var richLv int
		switch {
		case roll < 52:
			richLv = 1 + rng.intn(15)
		case roll < 84:
			richLv = 16 + rng.intn(9)
		default:
			richLv = 25 + rng.intn(6)
		}

		var sentCoins int64
		if richLv >= 0 && richLv < len(levels.LevelThresholds) {
			sentCoins = levels.LevelThresholds[richLv]
		}

		roster = append(roster, BotProfile{
			UID:            fmt.Sprintf("bot_%03d", i),
			UserID:         userID,
			Username:       username,
			Gender:         gender,
			AvatarUrl:      avatar,
			RichLevel:      richLv,
			CharmLevel:     1 + rng.intn(12),
			TotalSentCoins: sentCoins,
			WalletBalance:  DefaultBotWallet,
			IsBot:          true,
			IsActive:       true,
		})
	}
	return roster
}

func pickSlab(rng *detRNG, minBet, maxBet int64, scale float64) int64 {
	if minBet <= 0 {
		minBet = DefaultBotMinBet
	}
	if maxBet < minBet {
		maxBet = DefaultBotMaxBet
	}
	capAmt := int64(math.Round(float64(maxBet) * scale))
	if capAmt < minBet {
		capAmt = minBet
	}

	cands := make([]int64, 0, len(bigBotBetSlabs))
	for _, s := range bigBotBetSlabs {
		if s >= minBet && s <= capAmt {
			cands = append(cands, s)
		}
	}
	if len(cands) == 0 {
		return minBet
	}

	// Realistic blend of regular high-stake players + big whales
	roll := rng.intn(100)
	if roll < 42 && len(cands) > 3 {
		return cands[rng.intn(len(cands)/2+1)]
	}
	return cands[rng.intn(len(cands))]
}

func pickFrom(rng *detRNG, bucket, fallback []string) string {
	if len(bucket) > 0 {
		return bucket[rng.intn(len(bucket))]
	}
	if len(fallback) > 0 {
		return fallback[rng.intn(len(fallback))]
	}
	return ""
}

// buildRoundActions deterministically computes 30..80 participating bots for a round in pure RAM.
// Wave 1 (0s..28s, ~70%) follows smart road-based High / Contrarian Mid / Jackpot psychology.
// Wave 2 (28s..39s, ~30%) reacts to `reactiveLeadOptionID` (frozen real-user bet leader) like real players!
func buildRoundActions(req RoundPlanRequest, reactiveLeadOptionID string) []ScheduledBotAction {
	if len(req.Options) == 0 || len(botRoster) == 0 {
		return nil
	}

	var highIDs, midIDs, jackpotIDs, allIDs []string
	validOpt := make(map[string]bool, len(req.Options))
	for _, opt := range req.Options {
		id := strings.TrimSpace(opt.ID)
		if id == "" {
			continue
		}
		validOpt[id] = true
		allIDs = append(allIDs, id)
		switch opt.Tier {
		case TierHigh:
			highIDs = append(highIDs, id)
		case TierMid:
			midIDs = append(midIDs, id)
		case TierJackpot:
			jackpotIDs = append(jackpotIDs, id)
		default:
			midIDs = append(midIDs, id)
		}
	}
	if len(allIDs) == 0 {
		return nil
	}

	minBet := req.MinBet
	if minBet <= 0 {
		minBet = DefaultBotMinBet
	}
	maxBet := req.MaxBet
	if maxBet < minBet {
		maxBet = DefaultBotMaxBet
	}

	rng := newDetRNG(strings.TrimSpace(req.GameID) + ":" + strings.TrimSpace(req.RoundID))

	// Pick 30..80 unique bots randomly from the 500-bot roster
	n := len(botRoster)
	perm := make([]int, n)
	for i := range perm {
		perm[i] = i
	}
	for i := n - 1; i > 0; i-- {
		j := rng.intn(i + 1)
		perm[i], perm[j] = perm[j], perm[i]
	}

	targetCount := MinRoundBotParticipation + rng.intn(MaxRoundBotParticipation-MinRoundBotParticipation+1)
	if targetCount > n {
		targetCount = n
	}

	firstMs := req.BettingStartMs + MinBetWindowOffsetMs
	lastMs := req.BettingEndMs - MaxBetWindowTailGapMs
	if lastMs < firstMs {
		lastMs = firstMs
	}
	wave2StartMs := req.BettingEndMs - ReactiveWaveCutoffMs
	if wave2StartMs < firstMs {
		wave2StartMs = firstMs
	}
	if wave2StartMs > lastMs {
		wave2StartMs = lastMs
	}

	cleanReactiveLead := strings.TrimSpace(reactiveLeadOptionID)
	if !validOpt[cleanReactiveLead] {
		cleanReactiveLead = ""
	}

	actions := make([]ScheduledBotAction, 0, targetCount)

	for idx := 0; idx < targetCount; idx++ {
		bot := botRoster[perm[idx]]
		isLateWave := idx >= (targetCount * 70 / 100)

		var fireAtMs int64
		if isLateWave {
			fireAtMs = rng.int64Range(wave2StartMs, lastMs)
		} else {
			fireAtMs = rng.int64Range(firstMs, wave2StartMs)
		}

		// Use a per-bot sub-RNG so Wave 1 bots NEVER change even if cleanReactiveLead is set for Wave 2
		botSeed := fmt.Sprintf("%s:%s:%s", req.GameID, req.RoundID, bot.UID)
		if isLateWave && cleanReactiveLead != "" {
			botSeed += ":lead:" + cleanReactiveLead
		}
		bRng := newDetRNG(botSeed)

		highOpt := pickFrom(bRng, highIDs, allIDs)
		midOpt := pickFrom(bRng, midIDs, allIDs)
		jackpotOpt := pickFrom(bRng, jackpotIDs, allIDs)

		// In Wave 2, if real players backed a car heavily, ~45% of late bots shift focus to follow real-money heat
		if isLateWave && cleanReactiveLead != "" && bRng.intn(100) < 45 {
			if cleanReactiveLead == midOpt {
				highOpt, midOpt = midOpt, highOpt
			} else if cleanReactiveLead == jackpotOpt {
				midOpt, jackpotOpt = jackpotOpt, midOpt
			}
		}

		bets := make(map[string]int64, 3)
		addBet := func(optID string, scale float64) {
			if optID == "" {
				return
			}
			amt := pickSlab(bRng, minBet, maxBet, scale)
			if amt > 0 {
				bets[optID] += amt
			}
		}

		roll := bRng.intn(100)
		var strategy string
		switch {
		case roll < 28:
			// Heavy High-bet favorite players
			strategy = "high_only"
			addBet(highOpt, 1.0)
		case roll < 48:
			// Contrarian Mid-bet players (e.g. Monster Truck on Highway)
			strategy = "mid_only"
			addBet(midOpt, 0.72)
		case roll < 58:
			// Jackpot hunters (smaller high-multiplier stakes)
			strategy = "jackpot_only"
			addBet(jackpotOpt, 0.34)
		case roll < 78:
			// Smart High + Mid hedge
			strategy = "high_mid"
			addBet(highOpt, 0.88)
			if midOpt != highOpt {
				addBet(midOpt, 0.56)
			}
		case roll < 90:
			// Mid + Jackpot hedge
			strategy = "mid_jackpot"
			addBet(midOpt, 0.62)
			if jackpotOpt != midOpt {
				addBet(jackpotOpt, 0.30)
			}
		default:
			// All-3 split players
			strategy = "all_three"
			addBet(highOpt, 0.72)
			if midOpt != highOpt {
				addBet(midOpt, 0.45)
			}
			if jackpotOpt != highOpt && jackpotOpt != midOpt {
				addBet(jackpotOpt, 0.24)
			}
		}

		var total int64
		for _, amt := range bets {
			total += amt
		}
		if total <= 0 {
			continue
		}

		actions = append(actions, ScheduledBotAction{
			BotUID:    bot.UID,
			UserID:    bot.UserID,
			Username:  bot.Username,
			AvatarUrl: bot.AvatarUrl,
			Gender:    bot.Gender,
			RichLevel: bot.RichLevel,
			Strategy:  strategy,
			FireAtMs:  fireAtMs,
			Bets:      bets,
			TotalBet:  total,
		})
	}

	sort.Slice(actions, func(i, j int) bool {
		if actions[i].FireAtMs == actions[j].FireAtMs {
			return actions[i].BotUID < actions[j].BotUID
		}
		return actions[i].FireAtMs < actions[j].FireAtMs
	})

	return actions
}

// ComputeLiveSnapshot returns exact bot counts & pools as of `nowMs` in pure RAM (0 Firestore ops).
func ComputeLiveSnapshot(req RoundPlanRequest, nowMs int64, reactiveLeadOptionID string) LivePoolSnapshot {
	actions := buildRoundActions(req, reactiveLeadOptionID)

	pools := make(map[string]int64, len(req.Options))
	bettors := make(map[string]int, len(req.Options))
	for _, opt := range req.Options {
		if opt.ID != "" {
			pools[opt.ID] = 0
			bettors[opt.ID] = 0
		}
	}

	participants := 0
	var totalPool int64

	for _, act := range actions {
		if act.FireAtMs > nowMs {
			break
		}
		participants++
		totalPool += act.TotalBet
		for optID, amt := range act.Bets {
			if amt > 0 {
				pools[optID] += amt
				bettors[optID]++
			}
		}
	}

	return LivePoolSnapshot{
		ParticipantsCount: participants,
		TotalPool:         totalPool,
		OptionPools:       pools,
		OptionBettors:     bettors,
		AllBotsDone:       participants >= len(actions),
	}
}

// ComputeFinalSnapshot returns 100% of participating bots right when betting locks (0 Firestore ops).
func ComputeFinalSnapshot(req RoundPlanRequest, reactiveLeadOptionID string) LivePoolSnapshot {
	return ComputeLiveSnapshot(req, math.MaxInt64, reactiveLeadOptionID)
}

// ComputeRoundResults computes exact parimutuel BotRoundResults for the history list (0 Firestore ops).
func ComputeRoundResults(
	req RoundPlanRequest,
	reactiveLeadOptionID, winningOptionID string,
	totalPool, winCarPool int64,
	houseEdge, maxOdds float64,
) []BotRoundResult {
	actions := buildRoundActions(req, reactiveLeadOptionID)
	results := make([]BotRoundResult, 0, len(actions))

	losingPool := totalPool - winCarPool
	if losingPool < 0 {
		losingPool = 0
	}
	distributableProfit := math.Floor(float64(losingPool) * (1.0 - houseEdge))

	for _, act := range actions {
		winBet := act.Bets[winningOptionID]
		var winAmt int64
		if winBet > 0 && winCarPool > 0 {
			profitShare := int64(math.Floor((float64(winBet) * distributableProfit) / float64(winCarPool)))
			winAmt = winBet + profitShare
			maxPay := int64(math.Floor(float64(winBet) * maxOdds))
			if winAmt > maxPay {
				winAmt = maxPay
			}
		}
		results = append(results, BotRoundResult{
			UID:       act.BotUID,
			UserID:    act.UserID,
			Username:  act.Username,
			AvatarUrl: act.AvatarUrl,
			Gender:    act.Gender,
			RichLevel: act.RichLevel,
			BetAmount: act.TotalBet,
			WinAmount: winAmt,
			IsBot:     true,
		})
	}
	return results
}

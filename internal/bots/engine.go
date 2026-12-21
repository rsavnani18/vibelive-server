package bots

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log"
	"math"
	"math/big"
	"sort"
	"strings"
	"sync"
	"time"

	"cloud.google.com/go/firestore"
	"github.com/rsavnani18/vibelive-server/internal/config"
	"google.golang.org/api/iterator"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const botCacheTTL = 3 * time.Minute

var (
	botCacheMu sync.RWMutex
	botCache   []BotProfile
	botCacheAt time.Time

	// Realistic clean diamond bet slabs for bots
	baseBetSlabs = []int64{
		100, 150, 200, 300, 400, 500, 600, 800,
		1000, 1200, 1500, 2000, 2500, 3000, 4000,
		5000, 6000, 8000, 10000, 12000, 15000,
	}
)

func scheduleDocID(gameID, roundID string) string {
	return strings.TrimSpace(gameID) + "_" + strings.TrimSpace(roundID)
}

func cryptoRandInt(maxExclusive int) int {
	if maxExclusive <= 1 {
		return 0
	}
	n, err := rand.Int(rand.Reader, big.NewInt(int64(maxExclusive)))
	if err != nil {
		return int(time.Now().UnixNano() % int64(maxExclusive))
	}
	return int(n.Int64())
}

func cryptoRandInt64(minInclusive, maxInclusive int64) int64 {
	if maxInclusive <= minInclusive {
		return minInclusive
	}
	span := maxInclusive - minInclusive + 1
	n, err := rand.Int(rand.Reader, big.NewInt(span))
	if err != nil {
		return minInclusive + (time.Now().UnixNano() % span)
	}
	return minInclusive + n.Int64()
}

// InvalidateCache clears the warm-instance cache after settlement or seeding.
func InvalidateCache() {
	botCacheMu.Lock()
	botCache = nil
	botCacheAt = time.Time{}
	botCacheMu.Unlock()
}

// LoadActiveBots fetches all active bots from Firestore (cached briefly on warm serverless instances).
func LoadActiveBots(ctx context.Context, forceRefresh bool) ([]BotProfile, error) {
	if config.FirestoreClient == nil {
		return nil, errors.New("firestore client unavailable")
	}

	if !forceRefresh {
		botCacheMu.RLock()
		if len(botCache) > 0 && time.Since(botCacheAt) < botCacheTTL {
			out := make([]BotProfile, len(botCache))
			copy(out, botCache)
			botCacheMu.RUnlock()
			return out, nil
		}
		botCacheMu.RUnlock()
	}

	iter := config.FirestoreClient.Collection(BotsCollection).Where("isActive", "==", true).Documents(ctx)
	defer iter.Stop()

	list := make([]BotProfile, 0, DefaultBotCount)
	for {
		doc, err := iter.Next()
		if errors.Is(err, iterator.Done) {
			break
		}
		if err != nil {
			return nil, err
		}
		var b BotProfile
		if err := doc.DataTo(&b); err != nil {
			continue
		}
		if b.UID == "" {
			b.UID = doc.Ref.ID
		}
		if b.WalletBalance <= 0 {
			b.WalletBalance = DefaultBotWallet
		}
		list = append(list, b)
	}

	botCacheMu.Lock()
	botCache = make([]BotProfile, len(list))
	copy(botCache, list)
	botCacheAt = time.Now()
	botCacheMu.Unlock()

	return list, nil
}

// pickRandomBetAmount chooses a clean random diamond bet within [minBet, maxBet] and available balance.
// multiplierScale shapes High vs Mid vs Jackpot stake sizes naturally so pool ratios stay realistic.
func pickRandomBetAmount(available, minBet, maxBet int64, multiplierScale float64) int64 {
	if available <= 0 {
		return 0
	}
	if minBet <= 0 {
		minBet = 100
	}
	if maxBet < minBet {
		maxBet = 15000
	}

	capAmount := int64(math.Round(float64(maxBet) * multiplierScale))
	if capAmount < minBet {
		capAmount = minBet
	}
	if capAmount > available {
		capAmount = available
	}

	candidates := make([]int64, 0, len(baseBetSlabs))
	for _, s := range baseBetSlabs {
		if s >= minBet && s <= capAmount {
			candidates = append(candidates, s)
		}
	}

	if len(candidates) == 0 {
		if available < minBet {
			return available
		}
		return minBet
	}

	// Slightly weight towards low-to-mid slabs with occasional whales so pool looks organic
	roll := cryptoRandInt(100)
	if roll < 65 && len(candidates) > 3 {
		return candidates[cryptoRandInt(len(candidates)*2/3)]
	}
	return candidates[cryptoRandInt(len(candidates))]
}

func pickOptionFromBucket(bucket []string, fallback []string) string {
	if len(bucket) > 0 {
		return bucket[cryptoRandInt(len(bucket))]
	}
	if len(fallback) > 0 {
		return fallback[cryptoRandInt(len(fallback))]
	}
	return ""
}

// buildBotBets implements the 6 realistic betting strategies across High, Mid, and Jackpot options:
// 1. High only (~24%)
// 2. Mid only (~20%)
// 3. Jackpot only (~12%)
// 4. High + Mid with different random amounts (~18%)
// 5. Mid + Jackpot with different random amounts (~14%)
// 6. All 3 (High + Mid + Jackpot) with different random amounts (~12%)
func buildBotBets(bot BotProfile, options []OptionSpec, minBet, maxBet int64) (string, map[string]int64, int64) {
	var highIDs, midIDs, jackpotIDs, allIDs []string
	for _, opt := range options {
		if opt.ID == "" {
			continue
		}
		allIDs = append(allIDs, opt.ID)
		switch opt.Tier {
		case TierHigh:
			highIDs = append(highIDs, opt.ID)
		case TierMid:
			midIDs = append(midIDs, opt.ID)
		case TierJackpot:
			jackpotIDs = append(jackpotIDs, opt.ID)
		default:
			midIDs = append(midIDs, opt.ID)
		}
	}

	bets := make(map[string]int64, 3)
	if len(allIDs) == 0 {
		return "none", bets, 0
	}

	// Ensure every tier has a valid option even for 2-option games (like Flip Coin)
	highOpt := pickOptionFromBucket(highIDs, allIDs)
	midOpt := pickOptionFromBucket(midIDs, allIDs)
	jackpotOpt := pickOptionFromBucket(jackpotIDs, allIDs)

	remaining := bot.WalletBalance
	if remaining < minBet {
		remaining = DefaultBotWallet
	}

	addBet := func(optID string, scale float64) {
		if optID == "" || remaining < minBet {
			return
		}
		amt := pickRandomBetAmount(remaining, minBet, maxBet, scale)
		if amt <= 0 {
			return
		}
		bets[optID] += amt
		remaining -= amt
	}

	roll := cryptoRandInt(100)
	var strategy string

	switch {
	case roll < 24:
		// 1. High Bet only (larger stakes so High option leads pool)
		strategy = "high_only"
		addBet(highOpt, 1.0)

	case roll < 44:
		// 2. Mid Bet only
		strategy = "mid_only"
		addBet(midOpt, 0.72)

	case roll < 56:
		// 3. Jackpot only (smaller stakes so Jackpot has highest multiplier)
		strategy = "jackpot_only"
		addBet(jackpotOpt, 0.42)

	case roll < 74:
		// 4. High + Mid (different random amounts)
		strategy = "high_mid"
		addBet(highOpt, 0.85)
		if midOpt != highOpt {
			addBet(midOpt, 0.55)
		}

	case roll < 88:
		// 5. Mid + Jackpot (different random amounts)
		strategy = "mid_jackpot"
		addBet(midOpt, 0.65)
		if jackpotOpt != midOpt {
			addBet(jackpotOpt, 0.38)
		}

	default:
		// 6. All 3 options (different random amounts -> natural hedging, e.g. Bet 1000 / Win 988)
		strategy = "all_three"
		addBet(highOpt, 0.70)
		if midOpt != highOpt {
			addBet(midOpt, 0.48)
		}
		if jackpotOpt != highOpt && jackpotOpt != midOpt {
			addBet(jackpotOpt, 0.30)
		}
	}

	var total int64
	for _, amt := range bets {
		total += amt
	}
	return strategy, bets, total
}

// pickNaturalFireTime spreads ALL bots randomly across the entire betting window (e.g. 40 seconds)
// with slightly lighter start, steady mid-window, and a realistic rush in the final 10 seconds.
func pickNaturalFireTime(startMs, endMs int64) int64 {
	firstMs := startMs + MinBetWindowOffsetMs
	lastMs := endMs - MaxBetWindowTailGapMs
	if lastMs <= firstMs {
		return startMs
	}
	windowMs := lastMs - firstMs

	roll := cryptoRandInt(100)
	switch {
	case roll < 18:
		// Early birds (first 20% of window)
		return cryptoRandInt64(firstMs, firstMs+windowMs*20/100)
	case roll < 68:
		// Steady middle flow (20% -> 75%)
		return cryptoRandInt64(firstMs+windowMs*20/100, firstMs+windowMs*75/100)
	default:
		// Final countdown rush (75% -> 100%)
		return cryptoRandInt64(firstMs+windowMs*75/100, lastMs)
	}
}

// EnsureRoundSchedule idempotently creates the schedule doc for a round so ALL active bots
// participate at random times across the full betting window. Safe under concurrent Vercel calls.
func EnsureRoundSchedule(ctx context.Context, req RoundPlanRequest) (*RoundScheduleDoc, error) {
	if config.FirestoreClient == nil {
		return nil, errors.New("firestore client unavailable")
	}
	if strings.TrimSpace(req.GameID) == "" || strings.TrimSpace(req.RoundID) == "" {
		return nil, errors.New("gameId and roundId are required")
	}
	if len(req.Options) == 0 {
		return nil, errors.New("at least one betting option is required")
	}

	docRef := config.FirestoreClient.Collection(SchedulesCollection).Doc(scheduleDocID(req.GameID, req.RoundID))

	// Fast path: already created by another serverless instance
	if existingSnap, err := docRef.Get(ctx); err == nil && existingSnap.Exists() {
		var existing RoundScheduleDoc
		if decErr := existingSnap.DataTo(&existing); decErr == nil {
			return &existing, nil
		}
	}

	activeBots, err := LoadActiveBots(ctx, false)
	if err != nil {
		return nil, err
	}

	minBet := req.MinBet
	if minBet <= 0 {
		minBet = 100
	}
	maxBet := req.MaxBet
	if maxBet < minBet {
		maxBet = 15000
	}

	actions := make([]ScheduledBotAction, 0, len(activeBots))
	for _, bot := range activeBots {
		strategy, bets, totalBet := buildBotBets(bot, req.Options, minBet, maxBet)
		if totalBet <= 0 {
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
			FireAtMs:  pickNaturalFireTime(req.BettingStartMs, req.BettingEndMs),
			Bets:      bets,
			TotalBet:  totalBet,
		})
	}

	// Sort ascending by FireAtMs so AdvanceDueBets runs in O(due) using AppliedCount cursor
	sort.Slice(actions, func(i, j int) bool {
		if actions[i].FireAtMs == actions[j].FireAtMs {
			return actions[i].BotUID < actions[j].BotUID
		}
		return actions[i].FireAtMs < actions[j].FireAtMs
	})

	optionPools := make(map[string]int64, len(req.Options))
	optionBettors := make(map[string]int, len(req.Options))
	for _, opt := range req.Options {
		if opt.ID != "" {
			optionPools[opt.ID] = 0
			optionBettors[opt.ID] = 0
		}
	}

	now := time.Now().UTC()
	sched := RoundScheduleDoc{
		GameID:         strings.TrimSpace(req.GameID),
		RoundID:        strings.TrimSpace(req.RoundID),
		BettingStartMs: req.BettingStartMs,
		BettingEndMs:   req.BettingEndMs,
		Actions:        actions,
		AppliedCount:   0,
		Participants:   0,
		TotalPool:      0,
		OptionPools:    optionPools,
		OptionBettors:  optionBettors,
		Settled:        false,
		CreatedAt:      now,
		UpdatedAt:      now,
	}

	if _, err := docRef.Create(ctx, sched); err != nil {
		if status.Code(err) == codes.AlreadyExists {
			snap, gErr := docRef.Get(ctx)
			if gErr != nil {
				return nil, gErr
			}
			var existing RoundScheduleDoc
			if decErr := snap.DataTo(&existing); decErr != nil {
				return nil, decErr
			}
			return &existing, nil
		}
		return nil, err
	}

	return &sched, nil
}

// AdvanceDueBets atomically applies all scheduled bot bets whose FireAtMs <= nowMs.
// Call this from your game's `/tick` or bet endpoint on Vercel serverless — safe under concurrency.
func AdvanceDueBets(ctx context.Context, gameID, roundID string, nowMs int64) (*LivePoolSnapshot, error) {
	if config.FirestoreClient == nil {
		return nil, errors.New("firestore client unavailable")
	}

	docRef := config.FirestoreClient.Collection(SchedulesCollection).Doc(scheduleDocID(gameID, roundID))
	var snapshot LivePoolSnapshot

	err := config.FirestoreClient.RunTransaction(ctx, func(ctx context.Context, tx *firestore.Transaction) error {
		snap, err := tx.Get(docRef)
		if err != nil {
			return err
		}

		var sched RoundScheduleDoc
		if err := snap.DataTo(&sched); err != nil {
			return err
		}

		if sched.OptionPools == nil {
			sched.OptionPools = make(map[string]int64)
		}
		if sched.OptionBettors == nil {
			sched.OptionBettors = make(map[string]int)
		}

		startIdx := sched.AppliedCount
		if startIdx < 0 {
			startIdx = 0
		}
		if startIdx > len(sched.Actions) {
			startIdx = len(sched.Actions)
		}

		endIdx := startIdx
		for endIdx < len(sched.Actions) && sched.Actions[endIdx].FireAtMs <= nowMs {
			endIdx++
		}

		var newlyFired []ScheduledBotAction
		if endIdx > startIdx {
			newlyFired = make([]ScheduledBotAction, 0, endIdx-startIdx)
			for i := startIdx; i < endIdx; i++ {
				act := sched.Actions[i]
				newlyFired = append(newlyFired, act)
				sched.Participants++
				sched.TotalPool += act.TotalBet
				for optID, amt := range act.Bets {
					if amt > 0 {
						sched.OptionPools[optID] += amt
						sched.OptionBettors[optID]++
					}
				}
			}

			sched.AppliedCount = endIdx
			if err := tx.Update(docRef, []firestore.Update{
				{Path: "appliedCount", Value: sched.AppliedCount},
				{Path: "participants", Value: sched.Participants},
				{Path: "totalPool", Value: sched.TotalPool},
				{Path: "optionPools", Value: sched.OptionPools},
				{Path: "optionBettors", Value: sched.OptionBettors},
				{Path: "updatedAt", Value: time.Now().UTC()},
			}); err != nil {
				return err
			}
		}

		poolsCopy := make(map[string]int64, len(sched.OptionPools))
		for k, v := range sched.OptionPools {
			poolsCopy[k] = v
		}
		bettorsCopy := make(map[string]int, len(sched.OptionBettors))
		for k, v := range sched.OptionBettors {
			bettorsCopy[k] = v
		}

		snapshot = LivePoolSnapshot{
			NewlyFired:        newlyFired,
			ParticipantsCount: sched.Participants,
			TotalPool:         sched.TotalPool,
			OptionPools:       poolsCopy,
			OptionBettors:     bettorsCopy,
			AllBotsDone:       sched.AppliedCount >= len(sched.Actions),
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	return &snapshot, nil
}

// FinalizeAllBetsBeforeLock flushes any remaining unapplied bots right when betting closes
// so 100% of bots are included in final pool & dynamic odds calculation.
func FinalizeAllBetsBeforeLock(ctx context.Context, gameID, roundID string) (*LivePoolSnapshot, error) {
	return AdvanceDueBets(ctx, gameID, roundID, math.MaxInt64)
}

// SettleRound idempotently settles all bots for a finished round:
// 1. Deducts each bot's total bet and credits exact winnings (betOnWinner * winnerOdds) in Firestore `game_bots`.
// 2. Auto-refills any bot whose balance drops below BotAutoRefillFloor back to 10,00,000 diamonds.
// 3. Returns per-bot results (BetAmount & WinAmount) to merge into Leaderboard & Previous 20 Games history.
func SettleRound(
	ctx context.Context,
	gameID, roundID, winningOptionID string,
	winnerOdds float64,
) ([]BotRoundResult, bool, error) {
	if config.FirestoreClient == nil {
		return nil, false, errors.New("firestore client unavailable")
	}

	docRef := config.FirestoreClient.Collection(SchedulesCollection).Doc(scheduleDocID(gameID, roundID))

	var (
		actions        []ScheduledBotAction
		settledNow     bool
		alreadySettled bool
	)

	txErr := config.FirestoreClient.RunTransaction(ctx, func(ctx context.Context, tx *firestore.Transaction) error {
		snap, err := tx.Get(docRef)
		if err != nil {
			return err
		}
		var sched RoundScheduleDoc
		if err := snap.DataTo(&sched); err != nil {
			return err
		}

		actions = sched.Actions
		if sched.Settled {
			alreadySettled = true
			return nil
		}

		if sched.OptionPools == nil {
			sched.OptionPools = make(map[string]int64)
		}
		if sched.OptionBettors == nil {
			sched.OptionBettors = make(map[string]int)
		}

		// Ensure every scheduled bot is counted even if final tick was skipped
		for i := sched.AppliedCount; i < len(sched.Actions); i++ {
			act := sched.Actions[i]
			sched.Participants++
			sched.TotalPool += act.TotalBet
			for optID, amt := range act.Bets {
				if amt > 0 {
					sched.OptionPools[optID] += amt
					sched.OptionBettors[optID]++
				}
			}
		}

		settledNow = true
		return tx.Update(docRef, []firestore.Update{
			{Path: "appliedCount", Value: len(sched.Actions)},
			{Path: "participants", Value: sched.Participants},
			{Path: "totalPool", Value: sched.TotalPool},
			{Path: "optionPools", Value: sched.OptionPools},
			{Path: "optionBettors", Value: sched.OptionBettors},
			{Path: "settled", Value: true},
			{Path: "winningOption", Value: winningOptionID},
			{Path: "updatedAt", Value: time.Now().UTC()},
		})
	})
	if txErr != nil {
		if status.Code(txErr) == codes.NotFound {
			return nil, false, nil
		}
		return nil, false, txErr
	}

	results := make([]BotRoundResult, 0, len(actions))
	netDeltaByUID := make(map[string]int64, len(actions))

	for _, act := range actions {
		winBet := act.Bets[winningOptionID]
		var winAmt int64
		if winBet > 0 && winnerOdds > 0 {
			winAmt = int64(math.Floor(float64(winBet) * winnerOdds))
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
		netDeltaByUID[act.BotUID] = winAmt - act.TotalBet
	}

	// Only touch real bot balances in Firestore ONCE per round
	if settledNow && !alreadySettled && len(netDeltaByUID) > 0 {
		if err := applyBotWalletDeltas(ctx, netDeltaByUID); err != nil {
			log.Printf("bots.SettleRound wallet batch update failed (%s/%s): %v\n", gameID, roundID, err)
		} else {
			InvalidateCache()
		}
	}

	return results, settledNow, nil
}

func applyBotWalletDeltas(ctx context.Context, netDeltaByUID map[string]int64) error {
	botsList, err := LoadActiveBots(ctx, true)
	if err != nil {
		return err
	}

	bw := config.FirestoreClient.BulkWriter(ctx)
	now := time.Now().UTC()
	jobs := make([]*firestore.BulkWriterJob, 0, len(netDeltaByUID))

	for _, bot := range botsList {
		delta, ok := netDeltaByUID[bot.UID]
		if !ok {
			continue
		}
		nextBalance := bot.WalletBalance + delta
		if nextBalance < BotAutoRefillFloor {
			nextBalance = DefaultBotWallet
		}

		botRef := config.FirestoreClient.Collection(BotsCollection).Doc(bot.UID)
		job, err := bw.Update(botRef, []firestore.Update{
			{Path: "walletBalance", Value: nextBalance},
			{Path: "updatedAt", Value: now},
		})
		if err != nil {
			continue
		}
		jobs = append(jobs, job)
	}

	bw.End()

	var firstErr error
	for _, job := range jobs {
		if _, err := job.Results(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// CleanupOldSchedule deletes an expired schedule doc after settlement so Firestore stays lean.
func CleanupOldSchedule(ctx context.Context, gameID, roundID string) {
	if config.FirestoreClient == nil {
		return
	}
	_, err := config.FirestoreClient.Collection(SchedulesCollection).Doc(scheduleDocID(gameID, roundID)).Delete(ctx)
	if err != nil && status.Code(err) != codes.NotFound {
		log.Printf("bots.CleanupOldSchedule failed (%s): %v\n", fmt.Sprintf("%s_%s", gameID, roundID), err)
	}
}

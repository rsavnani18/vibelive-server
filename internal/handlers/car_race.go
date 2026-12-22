package handlers

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"math"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"cloud.google.com/go/firestore"
	"github.com/gin-gonic/gin"
	"github.com/rsavnani18/vibelive-server/internal/bots"
	"github.com/rsavnani18/vibelive-server/internal/config"
	"github.com/rsavnani18/vibelive-server/internal/ledger"
	"github.com/rsavnani18/vibelive-server/internal/models"
	"github.com/rsavnani18/vibelive-server/internal/race"
	"google.golang.org/api/iterator"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const (
	carRaceGameID            = "car_race"
	carRaceStateCol          = "race_state"
	carRaceStateDocID        = "car_race"
	carRaceRoundsCol         = "race_rounds"
	carRaceRTDBCurrentPath   = "games/car_race/current"
	carRaceRTDBHistoryPath   = "games/car_race/history"
	carRaceMaxHistoryRounds  = 20
	carRaceMaxHistoryResults = 30
	carRaceMinBet            = int64(100)
	carRaceMaxSingleBet      = int64(50_000_000) // 5 Crore diamonds max

	// Seat tip distribution rates strictly on winning payout amount (not total bet)
	carRaceMidBetSeatTipRate  = 0.005  // 0.5% of winning amount
	carRaceJackpotSeatTipRate = 0.0014 // 0.14% of winning amount
)

var (
	rtdbPublishMu       sync.Mutex
	lastPublishedRound  int64
	lastPublishedPhase  int
	lastPublishedUpdate int64
	lastBotPushRoundID  string
	lastBotPushTotal    int64
	lastBotPushCount    int64
)

func racePhaseRank(phase string) int {
	switch phase {
	case "betting":
		return 0
	case "racing":
		return 1
	case "result":
		return 2
	default:
		return 0
	}
}

type CarRaceStatePointer struct {
	CurrentRoundID string `firestore:"currentRoundId"`
	RoundNumber    int64  `firestore:"roundNumber"`
	UpdatedAt      int64  `firestore:"updatedAt"`
}

type CarRaceRoundDoc struct {
	RoundID          string                         `firestore:"roundId"`
	RoundNumber      int64                          `firestore:"roundNumber"`
	Phase            string                         `firestore:"phase"` // "betting" | "racing" | "result"
	BettingStartMs   int64                          `firestore:"bettingStartMs"`
	BettingEndMs     int64                          `firestore:"bettingEndMs"`
	RaceStartAtMs    int64                          `firestore:"raceStartAtMs"`
	RaceEndAtMs      int64                          `firestore:"raceEndAtMs"`
	ResultEndAtMs    int64                          `firestore:"resultEndAtMs"`
	Cars             []race.CarRoundSetup           `firestore:"cars"`
	Segments         []race.SegmentSpec             `firestore:"segments"`
	RevealedSlot     int                            `firestore:"revealedSlot"`
	RevealedRoad     race.RoadID                    `firestore:"revealedRoad"`
	WinnerCarID      race.CarID                     `firestore:"winnerCarId"`
	WinnerTier       string                         `firestore:"winnerTier"`
	WinnerDurationMs int64                          `firestore:"winnerDurationMs"`
	Tracks           map[string]race.CarTrackTiming `firestore:"tracks"`

	RealParticipants  int64            `firestore:"realParticipants"`
	RealTotalPool     int64            `firestore:"realTotalPool"`
	RealOptionPools   map[string]int64 `firestore:"realOptionPools"`
	ReactiveLeadCarID string           `firestore:"reactiveLeadCarId,omitempty"`

	// Written ONLY once at betting lock (0 writes during betting!)
	BotParticipants int64            `firestore:"botParticipants"`
	BotTotalPool    int64            `firestore:"botTotalPool"`
	BotOptionPools  map[string]int64 `firestore:"botOptionPools"`

	FinalWinnerOdds float64 `firestore:"finalWinnerOdds"`
	FinalTotalPool  int64   `firestore:"finalTotalPool"`
	FinalWinCarPool int64   `firestore:"finalWinCarPool"`
	FinalBettors    int64   `firestore:"finalBettors"`

	Settling  bool      `firestore:"settling"`
	Settled   bool      `firestore:"settled"`
	CreatedAt time.Time `firestore:"createdAt"`
	UpdatedAt time.Time `firestore:"updatedAt"`
}

type CarRaceUserBetDoc struct {
	UID       string           `firestore:"uid"`
	UserID    string           `firestore:"userId,omitempty"`
	Username  string           `firestore:"username"`
	AvatarUrl string           `firestore:"avatarUrl"`
	RichLevel int              `firestore:"richLevel"`
	RoomID    string           `firestore:"roomId,omitempty"`
	Bets      map[string]int64 `firestore:"bets"`
	TotalBet  int64            `firestore:"totalBet"`
	WinAmount int64            `firestore:"winAmount"`
	Settled   bool             `firestore:"settled"`
	UpdatedAt time.Time        `firestore:"updatedAt"`
}

type CarRacePublicCar struct {
	CarID        race.CarID `json:"carId"`
	Name         string     `json:"name"`
	StandardOdds float64    `json:"standardOdds"`
	DynamicOdds  float64    `json:"dynamicOdds"`
	Pool         int64      `json:"pool"`
}

type CarRacePublicState struct {
	RoundID           string                         `json:"roundId"`
	RoundNumber       int64                          `json:"roundNumber"`
	Phase             string                         `json:"phase"`
	BettingStartMs    int64                          `json:"bettingStartMs"`
	BettingEndMs      int64                          `json:"bettingEndMs"`
	RaceStartAtMs     int64                          `json:"raceStartAtMs,omitempty"`
	RaceEndAtMs       int64                          `json:"raceEndAtMs,omitempty"`
	ResultEndAtMs     int64                          `json:"resultEndAtMs,omitempty"`
	RevealedSlot      int                            `json:"revealedSlot"`
	RevealedRoad      race.RoadID                    `json:"revealedRoad"`
	Cars              []CarRacePublicCar             `json:"cars"`
	ParticipantsCount int64                          `json:"participantsCount"`
	TotalPool         int64                          `json:"totalPool"`
	Segments          []race.SegmentSpec             `json:"segments,omitempty"`
	WinnerCarID       race.CarID                     `json:"winnerCarId,omitempty"`
	WinnerCarName     string                         `json:"winnerCarName,omitempty"`
	WinnerTier        string                         `json:"winnerTier,omitempty"`
	WinnerOdds        float64                        `json:"winnerOdds,omitempty"`
	WinnerDurationMs  int64                          `json:"winnerDurationMs,omitempty"`
	Tracks            map[string]race.CarTrackTiming `json:"tracks,omitempty"`
	UpdatedAtMs       int64                          `json:"updatedAtMs"`
}

type CarRaceHistoryEntry struct {
	Username  string `json:"username"`
	AvatarUrl string `json:"avatarUrl"`
	RichLevel int    `json:"richLevel"`
	BetAmount int64  `json:"betAmount"`
	WinAmount int64  `json:"winAmount"`
}

type CarRaceHistoryRound struct {
	RoundID           string                `json:"roundId"`
	RoundNumber       int64                 `json:"roundNumber"`
	WinnerCarID       race.CarID            `json:"winnerCarId"`
	WinnerCarName     string                `json:"winnerCarName"`
	WinnerTier        string                `json:"winnerTier,omitempty"`
	WinnerOdds        float64               `json:"winnerOdds"`
	Segments          []race.SegmentSpec    `json:"segments"`
	ParticipantsCount int64                 `json:"participantsCount"`
	TotalPool         int64                 `json:"totalPool"`
	SettledAtMs       int64                 `json:"settledAtMs"`
	Results           []CarRaceHistoryEntry `json:"results"`
}

func generateRaceRoundID() string {
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("rc_%d", time.Now().UTC().UnixMilli())
	}
	return fmt.Sprintf("rc_%d_%s", time.Now().UTC().UnixMilli(), hex.EncodeToString(b))
}

func formatRaceNumber(n int64) string {
	if n < 0 {
		return "-" + formatRaceNumber(-n)
	}
	s := fmt.Sprintf("%d", n)
	if len(s) <= 3 {
		return s
	}
	last3 := s[len(s)-3:]
	rest := s[:len(s)-3]
	var parts []string
	for len(rest) > 2 {
		parts = append([]string{rest[len(rest)-2:]}, parts...)
		rest = rest[:len(rest)-2]
	}
	if rest != "" {
		parts = append([]string{rest}, parts...)
	}
	return strings.Join(parts, ",") + "," + last3
}

func carNameByID(cars []race.CarRoundSetup, id race.CarID) string {
	for _, c := range cars {
		if c.CarID == id {
			return c.Name
		}
	}
	if spec, ok := race.FindCar(id); ok {
		return spec.Name
	}
	return string(id)
}

func buildBotPlanRequest(doc *CarRaceRoundDoc) bots.RoundPlanRequest {
	opts := make([]bots.OptionSpec, 0, len(doc.Cars))
	for _, c := range doc.Cars {
		opts = append(opts, bots.OptionSpec{
			ID:   string(c.CarID),
			Tier: c.Tier,
		})
	}
	return bots.RoundPlanRequest{
		GameID:         carRaceGameID,
		RoundID:        doc.RoundID,
		BettingStartMs: doc.BettingStartMs,
		BettingEndMs:   doc.BettingEndMs,
		Options:        opts,
		MinBet:         bots.DefaultBotMinBet,
		MaxBet:         bots.DefaultBotMaxBet,
	}
}

func attachLiveBotsInMemory(doc *CarRaceRoundDoc, nowMs int64) {
	if doc == nil || doc.Phase != "betting" {
		return
	}
	snap := bots.ComputeLiveSnapshot(buildBotPlanRequest(doc), nowMs, doc.ReactiveLeadCarID)
	doc.BotParticipants = int64(snap.ParticipantsCount)
	doc.BotTotalPool = snap.TotalPool
	doc.BotOptionPools = snap.OptionPools
}

func resolveWinnerTier(doc *CarRaceRoundDoc) string {
	type poolRank struct {
		carID   race.CarID
		pool    int64
		stdOdds float64
	}
	ranked := make([]poolRank, 0, len(doc.Cars))
	for _, c := range doc.Cars {
		key := string(c.CarID)
		pool := doc.RealOptionPools[key] + doc.BotOptionPools[key]
		ranked = append(ranked, poolRank{
			carID:   c.CarID,
			pool:    pool,
			stdOdds: c.StandardOdds,
		})
	}
	sort.SliceStable(ranked, func(i, j int) bool {
		if ranked[i].pool != ranked[j].pool {
			return ranked[i].pool > ranked[j].pool
		}
		return ranked[i].stdOdds < ranked[j].stdOdds
	})

	for idx, item := range ranked {
		if item.carID == doc.WinnerCarID {
			switch idx {
			case 0:
				return string(bots.TierHigh)
			case 1:
				return string(bots.TierMid)
			default:
				return string(bots.TierJackpot)
			}
		}
	}
	return string(bots.TierHigh)
}

func buildPublicCarRaceState(round *CarRaceRoundDoc, nowMs int64) CarRacePublicState {
	totalParticipants := round.RealParticipants + round.BotParticipants
	totalPool := round.RealTotalPool + round.BotTotalPool

	cars := make([]CarRacePublicCar, 0, len(round.Cars))
	for _, c := range round.Cars {
		key := string(c.CarID)
		pool := round.RealOptionPools[key] + round.BotOptionPools[key]
		dynOdds := race.ComputeDynamicOdds(totalPool, pool, c.StandardOdds)
		if round.Phase != "betting" && round.WinnerCarID == c.CarID && round.FinalWinnerOdds > 0 {
			dynOdds = round.FinalWinnerOdds
		}
		cars = append(cars, CarRacePublicCar{
			CarID:        c.CarID,
			Name:         c.Name,
			StandardOdds: c.StandardOdds,
			DynamicOdds:  dynOdds,
			Pool:         pool,
		})
	}

	pub := CarRacePublicState{
		RoundID:           round.RoundID,
		RoundNumber:       round.RoundNumber,
		Phase:             round.Phase,
		BettingStartMs:    round.BettingStartMs,
		BettingEndMs:      round.BettingEndMs,
		RaceStartAtMs:     round.RaceStartAtMs,
		RaceEndAtMs:       round.RaceEndAtMs,
		ResultEndAtMs:     round.ResultEndAtMs,
		RevealedSlot:      round.RevealedSlot,
		RevealedRoad:      round.RevealedRoad,
		Cars:              cars,
		ParticipantsCount: totalParticipants,
		TotalPool:         totalPool,
		UpdatedAtMs:       nowMs,
	}

	if round.Phase == "racing" || round.Phase == "result" {
		pub.Segments = round.Segments
		pub.WinnerCarID = round.WinnerCarID
		pub.WinnerCarName = carNameByID(round.Cars, round.WinnerCarID)
		pub.WinnerTier = round.WinnerTier
		pub.WinnerOdds = round.FinalWinnerOdds
		pub.WinnerDurationMs = round.WinnerDurationMs
		pub.Tracks = round.Tracks
	}

	return pub
}

// publishCarRaceRTDB strictly prevents older rounds or earlier phases from overwriting newer RTDB state.
func publishCarRaceRTDB(ctx context.Context, pub CarRacePublicState) {
	if config.RealtimeDBClient == nil {
		return
	}

	pRank := racePhaseRank(pub.Phase)

	rtdbPublishMu.Lock()
	if pub.RoundNumber < lastPublishedRound {
		rtdbPublishMu.Unlock()
		return
	}
	if pub.RoundNumber == lastPublishedRound {
		if pRank < lastPublishedPhase {
			rtdbPublishMu.Unlock()
			return
		}
		if pRank == lastPublishedPhase && pub.UpdatedAtMs < lastPublishedUpdate {
			rtdbPublishMu.Unlock()
			return
		}
	}
	lastPublishedRound = pub.RoundNumber
	lastPublishedPhase = pRank
	lastPublishedUpdate = pub.UpdatedAtMs
	rtdbPublishMu.Unlock()

	if err := config.RealtimeDBClient.NewRef(carRaceRTDBCurrentPath).Set(ctx, pub); err != nil {
		log.Printf("publishCarRaceRTDB failed (round=%s): %v\n", pub.RoundID, err)
	}
}

func createNextCarRaceRound(ctx context.Context, expectedPrevRoundID string, nowMs int64) (*CarRaceRoundDoc, bool, error) {
	stateRef := config.FirestoreClient.Collection(carRaceStateCol).Doc(carRaceStateDocID)
	gen := race.GenerateRound()

	newRoundID := generateRaceRoundID()
	newRoundRef := config.FirestoreClient.Collection(carRaceRoundsCol).Doc(newRoundID)

	realPools := make(map[string]int64, 3)
	botPools := make(map[string]int64, 3)
	for _, c := range gen.Cars {
		realPools[string(c.CarID)] = 0
		botPools[string(c.CarID)] = 0
	}

	var (
		createdRound *CarRaceRoundDoc
		createdNew   bool
		existingID   string
	)

	txErr := config.FirestoreClient.RunTransaction(ctx, func(ctx context.Context, tx *firestore.Transaction) error {
		stateSnap, err := tx.Get(stateRef)
		var ptr CarRaceStatePointer
		if err == nil && stateSnap.Exists() {
			_ = stateSnap.DataTo(&ptr)
		} else if err != nil && status.Code(err) != codes.NotFound {
			return err
		}

		if ptr.CurrentRoundID != "" && ptr.CurrentRoundID != expectedPrevRoundID {
			existingID = ptr.CurrentRoundID
			return nil
		}

		nextNum := ptr.RoundNumber + 1
		now := time.Now().UTC()
		startNowMs := now.UnixMilli()

		roundDoc := CarRaceRoundDoc{
			RoundID:          newRoundID,
			RoundNumber:      nextNum,
			Phase:            "betting",
			BettingStartMs:   startNowMs,
			BettingEndMs:     startNowMs + race.BettingDurationMs,
			Cars:             gen.Cars,
			Segments:         gen.Segments,
			RevealedSlot:     gen.RevealedSlot,
			RevealedRoad:     gen.RevealedRoad,
			WinnerCarID:      gen.WinnerCarID,
			WinnerDurationMs: gen.WinnerDurationMs,
			Tracks:           gen.Tracks,
			RealOptionPools:  realPools,
			BotOptionPools:   botPools,
			CreatedAt:        now,
			UpdatedAt:        now,
		}

		if err := tx.Set(newRoundRef, roundDoc); err != nil {
			return err
		}
		if err := tx.Set(stateRef, CarRaceStatePointer{
			CurrentRoundID: newRoundID,
			RoundNumber:    nextNum,
			UpdatedAt:      startNowMs,
		}); err != nil {
			return err
		}

		createdRound = &roundDoc
		createdNew = true
		return nil
	})
	if txErr != nil {
		return nil, false, txErr
	}

	if !createdNew && existingID != "" {
		snap, err := config.FirestoreClient.Collection(carRaceRoundsCol).Doc(existingID).Get(ctx)
		if err != nil {
			return nil, false, err
		}
		var doc CarRaceRoundDoc
		if err := snap.DataTo(&doc); err != nil {
			return nil, false, err
		}
		attachLiveBotsInMemory(&doc, time.Now().UTC().UnixMilli())
		return &doc, false, nil
	}

	if createdRound != nil {
		pubNow := time.Now().UTC().UnixMilli()
		attachLiveBotsInMemory(createdRound, pubNow)
		publishCarRaceRTDB(ctx, buildPublicCarRaceState(createdRound, pubNow))
	}

	return createdRound, createdNew, nil
}

func transitionRoundToRacing(ctx context.Context, roundID string, nowMs int64) (*CarRaceRoundDoc, bool, error) {
	roundRef := config.FirestoreClient.Collection(carRaceRoundsCol).Doc(roundID)
	var (
		updatedRound *CarRaceRoundDoc
		didLock      bool
	)

	txErr := config.FirestoreClient.RunTransaction(ctx, func(ctx context.Context, tx *firestore.Transaction) error {
		snap, err := tx.Get(roundRef)
		if err != nil {
			return err
		}
		var doc CarRaceRoundDoc
		if err := snap.DataTo(&doc); err != nil {
			return err
		}
		if doc.Phase != "betting" {
			updatedRound = &doc
			return nil
		}

		if doc.RealOptionPools == nil {
			doc.RealOptionPools = map[string]int64{}
		}

		// Compute 100% of participating bots deterministically in RAM (0 Firestore reads/writes!)
		finalBots := bots.ComputeFinalSnapshot(buildBotPlanRequest(&doc), doc.ReactiveLeadCarID)
		doc.BotParticipants = int64(finalBots.ParticipantsCount)
		doc.BotTotalPool = finalBots.TotalPool
		doc.BotOptionPools = finalBots.OptionPools

		totalPool := doc.RealTotalPool + doc.BotTotalPool
		totalBettors := doc.RealParticipants + doc.BotParticipants
		winKey := string(doc.WinnerCarID)
		winCarPool := doc.RealOptionPools[winKey] + doc.BotOptionPools[winKey]

		var winStdOdds float64 = 2.0
		for _, c := range doc.Cars {
			if c.CarID == doc.WinnerCarID {
				winStdOdds = c.StandardOdds
				break
			}
		}
		finalOdds := race.ComputeDynamicOdds(totalPool, winCarPool, winStdOdds)
		winnerTier := resolveWinnerTier(&doc)

		lockNowMs := time.Now().UTC().UnixMilli()
		winDur := doc.WinnerDurationMs
		if winDur <= 0 {
			winDur = race.WinnerDurationMs
		}
		raceStartAt := lockNowMs + race.LaunchPrepBufferMs + race.LaunchLightsMs
		raceEndAt := raceStartAt + winDur

		doc.Phase = "racing"
		doc.RaceStartAtMs = raceStartAt
		doc.RaceEndAtMs = raceEndAt
		doc.WinnerTier = winnerTier
		doc.FinalWinnerOdds = finalOdds
		doc.FinalTotalPool = totalPool
		doc.FinalWinCarPool = winCarPool
		doc.FinalBettors = totalBettors
		doc.UpdatedAt = time.Now().UTC()

		if err := tx.Update(roundRef, []firestore.Update{
			{Path: "phase", Value: doc.Phase},
			{Path: "raceStartAtMs", Value: doc.RaceStartAtMs},
			{Path: "raceEndAtMs", Value: doc.RaceEndAtMs},
			{Path: "winnerTier", Value: doc.WinnerTier},
			{Path: "botParticipants", Value: doc.BotParticipants},
			{Path: "botTotalPool", Value: doc.BotTotalPool},
			{Path: "botOptionPools", Value: doc.BotOptionPools},
			{Path: "finalWinnerOdds", Value: doc.FinalWinnerOdds},
			{Path: "finalTotalPool", Value: doc.FinalTotalPool},
			{Path: "finalWinCarPool", Value: doc.FinalWinCarPool},
			{Path: "finalBettors", Value: doc.FinalBettors},
			{Path: "updatedAt", Value: doc.UpdatedAt},
		}); err != nil {
			return err
		}

		updatedRound = &doc
		didLock = true
		return nil
	})
	if txErr != nil {
		return nil, false, txErr
	}

	if didLock && updatedRound != nil {
		publishCarRaceRTDB(ctx, buildPublicCarRaceState(updatedRound, time.Now().UTC().UnixMilli()))
	}

	return updatedRound, didLock, nil
}

func announceAndDistributePartyWin(
	ctx context.Context,
	betDoc CarRaceUserBetDoc,
	roundDoc *CarRaceRoundDoc,
	winName string,
	winAmt int64,
	nowMs int64,
) {
	roomID := strings.TrimSpace(betDoc.RoomID)
	if roomID == "" || winAmt <= 0 || config.RealtimeDBClient == nil {
		return
	}

	roomRef := config.RealtimeDBClient.NewRef("party_rooms/" + roomID)
	var meta models.PartyRTMeta
	if err := roomRef.Child("meta").Get(ctx, &meta); err != nil || !meta.IsActive || meta.SessionID == "" {
		return
	}

	var (
		tipRate   float64
		tierLabel string
		totalTip  int64
	)

	switch roundDoc.WinnerTier {
	case string(bots.TierMid):
		tipRate = carRaceMidBetSeatTipRate
		tierLabel = "Mid Bet"
	case string(bots.TierJackpot):
		tipRate = carRaceJackpotSeatTipRate
		tierLabel = "Jackpot"
	}

	if tipRate > 0 {
		totalTip = int64(math.Floor(float64(winAmt) * tipRate))
	}

	if totalTip > 0 {
		var rawSeats map[string]models.PartySeatState
		if err := roomRef.Child("seats").Get(ctx, &rawSeats); err == nil && len(rawSeats) > 0 {
			seated := make([]models.PartySeatState, 0, len(rawSeats))
			seenUIDs := make(map[string]bool, len(rawSeats))
			for _, st := range rawSeats {
				uid := strings.TrimSpace(st.UID)
				if uid == "" || seenUIDs[uid] {
					continue
				}
				seenUIDs[uid] = true
				seated = append(seated, st)
			}

			sort.Slice(seated, func(i, j int) bool {
				return seated[i].SeatNumber < seated[j].SeatNumber
			})

			seatCount := int64(len(seated))
			if seatCount > 0 {
				baseShare := totalTip / seatCount
				remainder := totalTip % seatCount

				for idx, st := range seated {
					share := baseShare
					if int64(idx) < remainder {
						share++
					}
					if share <= 0 {
						continue
					}

					_, _, tipErr := ledger.ApplyDiamondTx(ctx, ledger.DiamondTxInput{
						UID:         st.UID,
						Direction:   "credit",
						Type:        ledger.DiamondTxGameTip,
						Title:       fmt.Sprintf("Vibe Race %s Seat Share", tierLabel),
						Subtitle:    fmt.Sprintf("From %s's %s win", betDoc.Username, formatRaceNumber(winAmt)),
						Amount:      share,
						ReferenceID: fmt.Sprintf("racetip_%s_%s_%s", roundDoc.RoundID, betDoc.UID, st.UID),
						Meta: map[string]string{
							"game":      carRaceGameID,
							"roundId":   roundDoc.RoundID,
							"roomId":    roomID,
							"winnerUid": betDoc.UID,
							"tier":      roundDoc.WinnerTier,
							"winAmount": fmt.Sprintf("%d", winAmt),
						},
					})
					if tipErr != nil && !errors.Is(tipErr, ledger.ErrDuplicateReference) {
						log.Printf("carRace seat tip failed (round=%s, room=%s, seatUid=%s): %v\n", roundDoc.RoundID, roomID, st.UID, tipErr)
					}
				}
			}
		}
	}

	chatText := fmt.Sprintf(
		"🏆 %s won %s diamonds on %s in Vibe Race!",
		betDoc.Username,
		formatRaceNumber(winAmt),
		winName,
	)

	chatMsg := models.PartyChatMessage{
		Type:            "game",
		SessionID:       meta.SessionID,
		SenderUID:       betDoc.UID,
		SenderUserID:    betDoc.UserID,
		SenderName:      betDoc.Username,
		SenderRichLevel: betDoc.RichLevel,
		Text:            chatText,
		GameName:        "Vibe Race",
		WinCoins:        winAmt,
		CreatedAt:       nowMs,
	}
	if _, err := roomRef.Child("chat").Push(ctx, chatMsg); err != nil {
		log.Printf("carRace RTDB chat win push failed (round=%s, room=%s): %v\n", roundDoc.RoundID, roomID, err)
	}
}

func settleCarRaceRound(ctx context.Context, roundID string, nowMs int64) (*CarRaceRoundDoc, error) {
	roundRef := config.FirestoreClient.Collection(carRaceRoundsCol).Doc(roundID)

	var (
		roundDoc *CarRaceRoundDoc
		claimWin bool
	)

	txErr := config.FirestoreClient.RunTransaction(ctx, func(ctx context.Context, tx *firestore.Transaction) error {
		snap, err := tx.Get(roundRef)
		if err != nil {
			return err
		}
		var doc CarRaceRoundDoc
		if err := snap.DataTo(&doc); err != nil {
			return err
		}
		roundDoc = &doc
		if doc.Settled || doc.Settling {
			return nil
		}
		claimWin = true
		return tx.Update(roundRef, []firestore.Update{
			{Path: "settling", Value: true},
			{Path: "updatedAt", Value: time.Now().UTC()},
		})
	})
	if txErr != nil {
		return nil, txErr
	}
	if !claimWin || roundDoc == nil {
		return roundDoc, nil
	}

	if roundDoc.WinnerTier == "" {
		roundDoc.WinnerTier = resolveWinnerTier(roundDoc)
	}

	winKey := string(roundDoc.WinnerCarID)
	winOdds := roundDoc.FinalWinnerOdds
	winName := carNameByID(roundDoc.Cars, roundDoc.WinnerCarID)

	totalPool := roundDoc.FinalTotalPool
	if totalPool <= 0 {
		totalPool = roundDoc.RealTotalPool + roundDoc.BotTotalPool
	}
	winCarPool := roundDoc.FinalWinCarPool
	if winCarPool <= 0 {
		winCarPool = roundDoc.RealOptionPools[winKey] + roundDoc.BotOptionPools[winKey]
	}

	// 1. Settle ALL real user bets with EXACT parimutuel losing-pool distribution
	realResults := make([]CarRaceHistoryEntry, 0, 16)
	betsIter := roundRef.Collection("bets").Documents(ctx)
	for {
		bSnap, err := betsIter.Next()
		if errors.Is(err, iterator.Done) {
			break
		}
		if err != nil {
			log.Printf("settleCarRaceRound bets iter error (round=%s): %v\n", roundID, err)
			break
		}
		var betDoc CarRaceUserBetDoc
		if err := bSnap.DataTo(&betDoc); err != nil {
			continue
		}
		winBet := betDoc.Bets[winKey]
		winAmt := race.ComputeExactPayout(winBet, totalPool, winCarPool)

		if !betDoc.Settled {
			if winAmt > 0 {
				_, _, creditErr := ledger.ApplyDiamondTx(ctx, ledger.DiamondTxInput{
					UID:         betDoc.UID,
					Direction:   "credit",
					Type:        ledger.DiamondTxGameWin,
					Title:       fmt.Sprintf("Vibe Race Win: %s", winName),
					Subtitle:    fmt.Sprintf("Round #%d • %.2fx", roundDoc.RoundNumber, winOdds),
					Amount:      winAmt,
					ReferenceID: fmt.Sprintf("racewin_%s_%s", roundID, betDoc.UID),
					Meta: map[string]string{
						"game":     carRaceGameID,
						"roundId":  roundID,
						"carId":    winKey,
						"tier":     roundDoc.WinnerTier,
						"odds":     fmt.Sprintf("%.2f", winOdds),
						"totalBet": fmt.Sprintf("%d", betDoc.TotalBet),
					},
				})
				if creditErr != nil && !errors.Is(creditErr, ledger.ErrDuplicateReference) {
					log.Printf("settleCarRaceRound payout failed (round=%s, uid=%s): %v\n", roundID, betDoc.UID, creditErr)
				}

				bdCopy := betDoc
				rdCopy := *roundDoc
				go func() {
					bgCtx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
					defer cancel()
					announceAndDistributePartyWin(bgCtx, bdCopy, &rdCopy, winName, winAmt, time.Now().UTC().UnixMilli())
				}()
			}
			_, _ = bSnap.Ref.Update(ctx, []firestore.Update{
				{Path: "winAmount", Value: winAmt},
				{Path: "settled", Value: true},
				{Path: "updatedAt", Value: time.Now().UTC()},
			})
		}

		realResults = append(realResults, CarRaceHistoryEntry{
			Username:  betDoc.Username,
			AvatarUrl: betDoc.AvatarUrl,
			RichLevel: betDoc.RichLevel,
			BetAmount: betDoc.TotalBet,
			WinAmount: winAmt,
		})
	}
	betsIter.Stop()

	// 2. Publish Result IMMEDIATELY (0 Firestore bot writes!)
	settleNowMs := time.Now().UTC().UnixMilli()
	resultEndAt := settleNowMs + race.ResultDurationMs
	roundDoc.Phase = "result"
	roundDoc.ResultEndAtMs = resultEndAt
	roundDoc.Settling = false
	roundDoc.Settled = true
	roundDoc.UpdatedAt = time.Now().UTC()

	if _, err := roundRef.Update(ctx, []firestore.Update{
		{Path: "phase", Value: "result"},
		{Path: "winnerTier", Value: roundDoc.WinnerTier},
		{Path: "resultEndAtMs", Value: resultEndAt},
		{Path: "settling", Value: false},
		{Path: "settled", Value: true},
		{Path: "updatedAt", Value: roundDoc.UpdatedAt},
	}); err != nil {
		log.Printf("settleCarRaceRound round update failed (round=%s): %v\n", roundID, err)
	}

	publishCarRaceRTDB(ctx, buildPublicCarRaceState(roundDoc, settleNowMs))

	// 3. Compute bot history results in RAM & push to RTDB asynchronously
	botResults := bots.ComputeRoundResults(
		buildBotPlanRequest(roundDoc),
		roundDoc.ReactiveLeadCarID,
		winKey,
		totalPool,
		winCarPool,
		race.HouseEdge,
		race.MaxDynamicOdds,
	)

	combined := make([]CarRaceHistoryEntry, 0, len(realResults)+len(botResults))
	combined = append(combined, realResults...)
	for _, br := range botResults {
		combined = append(combined, CarRaceHistoryEntry{
			Username:  br.Username,
			AvatarUrl: br.AvatarUrl,
			RichLevel: br.RichLevel,
			BetAmount: br.BetAmount,
			WinAmount: br.WinAmount,
		})
	}
	sort.SliceStable(combined, func(i, j int) bool {
		if combined[i].WinAmount != combined[j].WinAmount {
			return combined[i].WinAmount > combined[j].WinAmount
		}
		return combined[i].BetAmount > combined[j].BetAmount
	})
	if len(combined) > carRaceMaxHistoryResults {
		combined = combined[:carRaceMaxHistoryResults]
	}

	histEntry := CarRaceHistoryRound{
		RoundID:           roundDoc.RoundID,
		RoundNumber:       roundDoc.RoundNumber,
		WinnerCarID:       roundDoc.WinnerCarID,
		WinnerCarName:     winName,
		WinnerTier:        roundDoc.WinnerTier,
		WinnerOdds:        winOdds,
		Segments:          roundDoc.Segments,
		ParticipantsCount: roundDoc.FinalBettors,
		TotalPool:         totalPool,
		SettledAtMs:       settleNowMs,
		Results:           combined,
	}
	go func(entry CarRaceHistoryRound) {
		bgCtx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
		defer cancel()
		writeCarRaceHistoryAndTrim(bgCtx, entry)
	}(histEntry)

	return roundDoc, nil
}

func writeCarRaceHistoryAndTrim(ctx context.Context, entry CarRaceHistoryRound) {
	if config.RealtimeDBClient == nil {
		return
	}
	histRef := config.RealtimeDBClient.NewRef(carRaceRTDBHistoryPath)
	if err := histRef.Child(entry.RoundID).Set(ctx, entry); err != nil {
		log.Printf("writeCarRaceHistory failed (round=%s): %v\n", entry.RoundID, err)
		return
	}

	var all map[string]CarRaceHistoryRound
	if err := histRef.Get(ctx, &all); err != nil || len(all) <= carRaceMaxHistoryRounds {
		return
	}

	items := make([]CarRaceHistoryRound, 0, len(all))
	for _, item := range all {
		items = append(items, item)
	}
	sort.Slice(items, func(i, j int) bool {
		return items[i].SettledAtMs > items[j].SettledAtMs
	})

	deletes := make(map[string]interface{})
	for i := carRaceMaxHistoryRounds; i < len(items); i++ {
		if items[i].RoundID != "" {
			deletes[items[i].RoundID] = nil
		}
	}
	if len(deletes) > 0 {
		_ = histRef.Update(ctx, deletes)
	}
}

func advanceCarRaceStateMachine(ctx context.Context) (*CarRaceRoundDoc, error) {
	nowMs := time.Now().UTC().UnixMilli()
	stateSnap, err := config.FirestoreClient.Collection(carRaceStateCol).Doc(carRaceStateDocID).Get(ctx)

	var ptr CarRaceStatePointer
	if err != nil {
		if status.Code(err) != codes.NotFound {
			return nil, err
		}
	} else if stateSnap.Exists() {
		_ = stateSnap.DataTo(&ptr)
	}

	if ptr.CurrentRoundID == "" {
		doc, _, cErr := createNextCarRaceRound(ctx, "", nowMs)
		return doc, cErr
	}

	roundSnap, rErr := config.FirestoreClient.Collection(carRaceRoundsCol).Doc(ptr.CurrentRoundID).Get(ctx)
	if rErr != nil {
		if status.Code(rErr) == codes.NotFound {
			doc, _, cErr := createNextCarRaceRound(ctx, ptr.CurrentRoundID, nowMs)
			return doc, cErr
		}
		return nil, rErr
	}

	var doc CarRaceRoundDoc
	if err := roundSnap.DataTo(&doc); err != nil {
		return nil, err
	}
	if doc.RealOptionPools == nil {
		doc.RealOptionPools = map[string]int64{}
	}
	if doc.BotOptionPools == nil {
		doc.BotOptionPools = map[string]int64{}
	}

	switch doc.Phase {
	case "betting":
		if nowMs >= doc.BettingEndMs {
			lockedDoc, _, lErr := transitionRoundToRacing(ctx, doc.RoundID, nowMs)
			if lErr != nil {
				return &doc, lErr
			}
			return lockedDoc, nil
		}

		// Compute bots in RAM and push ONLY to RTDB (ZERO Firestore writes during betting!)
		attachLiveBotsInMemory(&doc, nowMs)

		rtdbPublishMu.Lock()
		changed := doc.RoundID != lastBotPushRoundID ||
			doc.BotTotalPool != lastBotPushTotal ||
			doc.BotParticipants != lastBotPushCount
		if changed {
			lastBotPushRoundID = doc.RoundID
			lastBotPushTotal = doc.BotTotalPool
			lastBotPushCount = doc.BotParticipants
		}
		rtdbPublishMu.Unlock()

		if changed {
			publishCarRaceRTDB(ctx, buildPublicCarRaceState(&doc, time.Now().UTC().UnixMilli()))
		}
		return &doc, nil

	case "racing":
		if nowMs >= doc.RaceEndAtMs {
			settledDoc, sErr := settleCarRaceRound(ctx, doc.RoundID, nowMs)
			if sErr != nil {
				return &doc, sErr
			}
			return settledDoc, nil
		}
		return &doc, nil

	case "result":
		if nowMs >= doc.ResultEndAtMs {
			nextDoc, _, cErr := createNextCarRaceRound(ctx, doc.RoundID, nowMs)
			if cErr != nil {
				return &doc, cErr
			}
			return nextDoc, nil
		}
		return &doc, nil

	default:
		nextDoc, _, cErr := createNextCarRaceRound(ctx, doc.RoundID, nowMs)
		return nextDoc, cErr
	}
}

func loadUserRoundBetInfo(ctx context.Context, roundID, uid string) (map[string]int64, int64) {
	result := map[string]int64{}
	if roundID == "" || uid == "" {
		return result, 0
	}
	snap, err := config.FirestoreClient.Collection(carRaceRoundsCol).Doc(roundID).Collection("bets").Doc(uid).Get(ctx)
	if err != nil || !snap.Exists() {
		return result, 0
	}
	var doc CarRaceUserBetDoc
	if err := snap.DataTo(&doc); err != nil {
		return result, 0
	}
	if doc.Bets != nil {
		result = doc.Bets
	}
	return result, doc.WinAmount
}

func GetCarRaceState(c *gin.Context) {
	if config.FirestoreClient == nil || config.RealtimeDBClient == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "Game service unavailable"})
		return
	}
	_, user, ok := loadActiveUserForSettings(c)
	if !ok {
		return
	}

	ctx := c.Request.Context()
	doc, err := advanceCarRaceStateMachine(ctx)
	if err != nil || doc == nil {
		log.Printf("GetCarRaceState failed: %v\n", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Unable to load Vibe Race"})
		return
	}

	nowMs := time.Now().UTC().UnixMilli()
	pub := buildPublicCarRaceState(doc, nowMs)
	myBets, myWinAmount := loadUserRoundBetInfo(ctx, doc.RoundID, user.UID)

	c.JSON(http.StatusOK, gin.H{
		"state":         pub,
		"walletBalance": user.WalletBalance,
		"myBets":        myBets,
		"myWinAmount":   myWinAmount,
		"serverTimeMs":  nowMs,
	})
}

func TickCarRace(c *gin.Context) {
	if config.FirestoreClient == nil || config.RealtimeDBClient == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "Game service unavailable"})
		return
	}
	_, user, ok := loadActiveUserForSettings(c)
	if !ok {
		return
	}

	ctx := c.Request.Context()
	doc, err := advanceCarRaceStateMachine(ctx)
	if err != nil || doc == nil {
		log.Printf("TickCarRace failed: %v\n", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Race tick failed"})
		return
	}

	nowMs := time.Now().UTC().UnixMilli()
	pub := buildPublicCarRaceState(doc, nowMs)

	c.JSON(http.StatusOK, gin.H{
		"state":         pub,
		"walletBalance": user.WalletBalance,
		"serverTimeMs":  nowMs,
	})
}

func PlaceCarRaceBet(c *gin.Context) {
	if config.FirestoreClient == nil || config.RealtimeDBClient == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "Game service unavailable"})
		return
	}

	_, user, ok := loadActiveUserForSettings(c)
	if !ok {
		return
	}
	if !user.IsProfileComplete {
		c.JSON(http.StatusForbidden, gin.H{"error": "Please complete your profile first."})
		return
	}

	var req struct {
		RoundID   string           `json:"roundId" binding:"required"`
		RoomID    string           `json:"roomId"`
		Bets      map[string]int64 `json:"bets" binding:"required"`
		RequestID string           `json:"requestId"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid bet request"})
		return
	}

	roundID := strings.TrimSpace(req.RoundID)
	if roundID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid round ID"})
		return
	}
	cleanRoomID := strings.TrimSpace(req.RoomID)

	cleanBets := make(map[string]int64, 3)
	var totalBet int64
	for rawCarID, amt := range req.Bets {
		cid := race.CarID(strings.TrimSpace(rawCarID))
		if !race.IsValidCarID(cid) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid car selection"})
			return
		}
		if amt <= 0 {
			continue
		}
		if amt > carRaceMaxSingleBet {
			c.JSON(http.StatusBadRequest, gin.H{"error": "Maximum bet is 5,00,00,000 diamonds"})
			return
		}
		cleanBets[string(cid)] += amt
		totalBet += amt
	}

	if len(cleanBets) == 0 || totalBet < carRaceMinBet {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Minimum bet is 100 diamonds"})
		return
	}
	if totalBet > carRaceMaxSingleBet {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Maximum bet is 5,00,00,000 diamonds"})
		return
	}

	cleanRef := sanitizeGiftRefID(req.RequestID)
	if cleanRef == "" {
		cleanRef = generateGiftEventID()
	}

	ctx := c.Request.Context()
	nowMs := time.Now().UTC().UnixMilli()

	roundRef := config.FirestoreClient.Collection(carRaceRoundsCol).Doc(roundID)
	userRef := config.FirestoreClient.Collection("users").Doc(user.UID)
	userBetRef := roundRef.Collection("bets").Doc(user.UID)
	refDocRef := userRef.Collection("ledger_refs").Doc("race_" + cleanRef)

	var (
		errRoundClosed = errors.New("betting_closed")
		errBadCar      = errors.New("car_not_in_round")
		errDuplicate   = errors.New("duplicate_bet_request")
		finalWallet    int64
		updatedRound   *CarRaceRoundDoc
		updatedMyBets  map[string]int64
	)

	txErr := config.FirestoreClient.RunTransaction(ctx, func(ctx context.Context, tx *firestore.Transaction) error {
		refSnap, rErr := tx.Get(refDocRef)
		if rErr == nil && refSnap.Exists() {
			return errDuplicate
		}
		if rErr != nil && status.Code(rErr) != codes.NotFound {
			return rErr
		}

		roundSnap, err := tx.Get(roundRef)
		if err != nil {
			if status.Code(err) == codes.NotFound {
				return errRoundClosed
			}
			return err
		}
		var roundDoc CarRaceRoundDoc
		if err := roundSnap.DataTo(&roundDoc); err != nil {
			return err
		}
		if roundDoc.Phase != "betting" || nowMs >= roundDoc.BettingEndMs {
			return errRoundClosed
		}

		allowedCars := make(map[string]bool, 3)
		for _, c := range roundDoc.Cars {
			allowedCars[string(c.CarID)] = true
		}
		for cid := range cleanBets {
			if !allowedCars[cid] {
				return errBadCar
			}
		}

		userSnap, err := tx.Get(userRef)
		if err != nil {
			return err
		}
		curWallet := readFirestoreInt64(userSnap.Data(), "walletBalance")
		if curWallet < totalBet {
			return ledger.ErrInsufficientDiamonds
		}

		betSnap, bErr := tx.Get(userBetRef)
		var betDoc CarRaceUserBetDoc
		isNewParticipant := true
		if bErr == nil && betSnap.Exists() {
			_ = betSnap.DataTo(&betDoc)
			isNewParticipant = false
		} else if bErr != nil && status.Code(bErr) != codes.NotFound {
			return bErr
		}

		now := time.Now().UTC()
		nextWallet := curWallet - totalBet

		carNames := make([]string, 0, len(cleanBets))
		for cid := range cleanBets {
			carNames = append(carNames, carNameByID(roundDoc.Cars, race.CarID(cid)))
		}
		sort.Strings(carNames)

		ledgerRef := userRef.Collection("diamond_ledger").NewDoc()
		entry := ledger.LedgerEntry{
			ID:           ledgerRef.ID,
			Direction:    "debit",
			Type:         ledger.DiamondTxGameBet,
			Title:        "Vibe Race Bet",
			Subtitle:     fmt.Sprintf("Round #%d • %s", roundDoc.RoundNumber, strings.Join(carNames, ", ")),
			Amount:       totalBet,
			BalanceAfter: nextWallet,
			ReferenceID:  cleanRef,
			Meta: map[string]string{
				"game":    carRaceGameID,
				"roundId": roundID,
				"roomId":  cleanRoomID,
				"cars":    strings.Join(carNames, ", "),
			},
			CreatedAt: now,
		}
		if err := tx.Set(ledgerRef, entry); err != nil {
			return err
		}
		if err := tx.Set(refDocRef, map[string]interface{}{
			"ledgerId":  ledgerRef.ID,
			"type":      ledger.DiamondTxGameBet,
			"roundId":   roundID,
			"roomId":    cleanRoomID,
			"totalBet":  totalBet,
			"createdAt": now,
		}); err != nil {
			return err
		}
		if err := tx.Update(userRef, []firestore.Update{
			{Path: "walletBalance", Value: nextWallet},
			{Path: "updatedAt", Value: now},
		}); err != nil {
			return err
		}

		if betDoc.Bets == nil {
			betDoc.Bets = make(map[string]int64, 3)
		}
		for cid, amt := range cleanBets {
			betDoc.Bets[cid] += amt
		}
		betDoc.UID = user.UID
		betDoc.UserID = user.UserID
		betDoc.Username = sanitizeDisplayText(user.Username)
		if betDoc.Username == "" {
			betDoc.Username = "User"
		}
		betDoc.AvatarUrl = normalizePartyAvatar(user)
		betDoc.RichLevel = user.RichLevel
		if cleanRoomID != "" {
			betDoc.RoomID = cleanRoomID
		}
		betDoc.TotalBet += totalBet
		betDoc.UpdatedAt = now
		if err := tx.Set(userBetRef, betDoc); err != nil {
			return err
		}

		if roundDoc.RealOptionPools == nil {
			roundDoc.RealOptionPools = map[string]int64{}
		}
		if isNewParticipant {
			roundDoc.RealParticipants++
		}
		roundDoc.RealTotalPool += totalBet
		for cid, amt := range cleanBets {
			roundDoc.RealOptionPools[cid] += amt
		}

		// Record real-user leader BEFORE final 12s wave starts so late bots react organically (0 extra writes!)
		if nowMs < roundDoc.BettingEndMs-bots.ReactiveWaveCutoffMs {
			var leadCar string
			var leadAmt int64
			for cid, amt := range roundDoc.RealOptionPools {
				if amt > leadAmt {
					leadAmt = amt
					leadCar = cid
				}
			}
			if leadCar != "" {
				roundDoc.ReactiveLeadCarID = leadCar
			}
		}
		roundDoc.UpdatedAt = now

		if err := tx.Update(roundRef, []firestore.Update{
			{Path: "realParticipants", Value: roundDoc.RealParticipants},
			{Path: "realTotalPool", Value: roundDoc.RealTotalPool},
			{Path: "realOptionPools", Value: roundDoc.RealOptionPools},
			{Path: "reactiveLeadCarId", Value: roundDoc.ReactiveLeadCarID},
			{Path: "updatedAt", Value: now},
		}); err != nil {
			return err
		}

		finalWallet = nextWallet
		updatedRound = &roundDoc
		updatedMyBets = betDoc.Bets
		return nil
	})

	if txErr != nil {
		switch {
		case errors.Is(txErr, ledger.ErrInsufficientDiamonds):
			c.JSON(http.StatusBadRequest, gin.H{"error": "Insufficient diamonds balance.", "code": "INSUFFICIENT_DIAMONDS"})
		case errors.Is(txErr, errRoundClosed):
			c.JSON(http.StatusConflict, gin.H{"error": "Betting is closed for this round.", "code": "BETTING_CLOSED"})
		case errors.Is(txErr, errBadCar):
			c.JSON(http.StatusBadRequest, gin.H{"error": "Selected car is not in this race."})
		case errors.Is(txErr, errDuplicate):
			c.JSON(http.StatusConflict, gin.H{"error": "Bet already processed.", "code": "DUPLICATE_REQUEST"})
		default:
			log.Printf("PlaceCarRaceBet tx failed (round=%s, uid=%s): %v\n", roundID, user.UID, txErr)
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Could not place bet. Please try again."})
		}
		return
	}

	doneNowMs := time.Now().UTC().UnixMilli()
	var pubState *CarRacePublicState
	if updatedRound != nil {
		attachLiveBotsInMemory(updatedRound, doneNowMs)
		pub := buildPublicCarRaceState(updatedRound, doneNowMs)
		publishCarRaceRTDB(ctx, pub)
		pubState = &pub
	}

	c.JSON(http.StatusOK, gin.H{
		"ok":            true,
		"roundId":       roundID,
		"totalBet":      totalBet,
		"walletBalance": finalWallet,
		"myBets":        updatedMyBets,
		"state":         pubState,
		"serverTimeMs":  doneNowMs,
	})
}

func GetCarRaceHistory(c *gin.Context) {
	if config.RealtimeDBClient == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "History service unavailable"})
		return
	}
	if _, _, ok := loadActiveUserForSettings(c); !ok {
		return
	}

	var raw map[string]CarRaceHistoryRound
	if err := config.RealtimeDBClient.NewRef(carRaceRTDBHistoryPath).Get(c.Request.Context(), &raw); err != nil {
		log.Printf("GetCarRaceHistory read failed: %v\n", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Unable to load race history"})
		return
	}

	list := make([]CarRaceHistoryRound, 0, len(raw))
	for _, item := range raw {
		list = append(list, item)
	}
	sort.Slice(list, func(i, j int) bool {
		return list[i].SettledAtMs > list[j].SettledAtMs
	})
	if len(list) > carRaceMaxHistoryRounds {
		list = list[:carRaceMaxHistoryRounds]
	}

	c.JSON(http.StatusOK, gin.H{
		"history": list,
	})
}

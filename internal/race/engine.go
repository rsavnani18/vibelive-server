package race

import (
	"crypto/rand"
	"math"
	"math/big"
	"sort"

	"github.com/rsavnani18/vibelive-server/internal/bots"
)

const (
	TrackTotalUnits    = 1000 // 100% = 1000 track units
	MinSegmentPct      = 10
	MaxSegmentPct      = 80
	HouseEdge          = 0.08 // 8% house edge strictly on LOSING pool (never cuts winner's principal)
	MinStandardOdds    = 1.2
	MaxStandardOdds    = 12.0
	MinDynamicOdds     = 1.01
	MaxDynamicOdds     = 15.0
	WinnerDurationMs   = int64(8500)
	LaunchPrepBufferMs = int64(400)  // Buffer for commit + RTDB fan-out
	LaunchLightsMs     = int64(1800) // Red (600ms) -> Yellow (600ms) -> Green (600ms)
	BettingDurationMs  = int64(40_000)
	RacingDurationMs   = LaunchPrepBufferMs + LaunchLightsMs + WinnerDurationMs
	ResultDurationMs   = int64(6_000)
)

type SegmentSpec struct {
	Slot        int    `firestore:"slot" json:"slot"`
	Road        RoadID `firestore:"road" json:"road"`
	Pct         int    `firestore:"pct" json:"pct"`
	LengthUnits int    `firestore:"lengthUnits" json:"lengthUnits"`
}

type CarTrackTiming struct {
	CarID    CarID `firestore:"carId" json:"carId"`
	S1Ms     int64 `firestore:"s1Ms" json:"s1Ms"`
	S2Ms     int64 `firestore:"s2Ms" json:"s2Ms"`
	FinishMs int64 `firestore:"finishMs" json:"finishMs"`
	Rank     int   `firestore:"rank" json:"rank"`
}

type CarRoundSetup struct {
	CarID        CarID           `firestore:"carId" json:"carId"`
	Name         string          `firestore:"name" json:"name"`
	StandardOdds float64         `firestore:"standardOdds" json:"standardOdds"`
	Tier         bots.OptionTier `firestore:"tier" json:"tier"`
}

type GeneratedRound struct {
	Cars             []CarRoundSetup           `firestore:"cars" json:"cars"`
	Segments         []SegmentSpec             `firestore:"segments" json:"segments"`
	RevealedSlot     int                       `firestore:"revealedSlot" json:"revealedSlot"`
	RevealedRoad     RoadID                    `firestore:"revealedRoad" json:"revealedRoad"`
	WinnerCarID      CarID                     `firestore:"winnerCarId" json:"winnerCarId"`
	WinnerDurationMs int64                     `firestore:"winnerDurationMs" json:"winnerDurationMs"`
	Tracks           map[string]CarTrackTiming `firestore:"tracks" json:"tracks"`
}

func cryptoInt(maxExclusive int) int {
	if maxExclusive <= 1 {
		return 0
	}
	n, err := rand.Int(rand.Reader, big.NewInt(int64(maxExclusive)))
	if err != nil {
		return 0
	}
	return int(n.Int64())
}

func roundOneDecimal(val float64) float64 {
	return math.Round(val*10) / 10
}

func roundTwoDecimals(val float64) float64 {
	return math.Round(val*100) / 100
}

func clampFloat(val, minVal, maxVal float64) float64 {
	if val < minVal {
		return minVal
	}
	if val > maxVal {
		return maxVal
	}
	return val
}

func pickRandomLengthSplit() [3]int {
	free := 100 - (MinSegmentPct * 3) // 70%
	c1 := cryptoInt(free + 1)
	c2 := cryptoInt(free + 1)
	if c1 > c2 {
		c1, c2 = c2, c1
	}
	return [3]int{
		MinSegmentPct + c1,
		MinSegmentPct + (c2 - c1),
		MinSegmentPct + (free - c2),
	}
}

func pickThreeUniqueCars() [3]CarSpec {
	indices := make([]int, len(AllCars))
	for i := range indices {
		indices[i] = i
	}
	for i := len(indices) - 1; i > 0; i-- {
		j := cryptoInt(i + 1)
		indices[i], indices[j] = indices[j], indices[i]
	}
	return [3]CarSpec{AllCars[indices[0]], AllCars[indices[1]], AllCars[indices[2]]}
}

func rawFinishTime(carID CarID, roads [3]RoadID, pcts [3]int) float64 {
	t := 0.0
	for i := 0; i < 3; i++ {
		t += SegmentTimeSeconds(carID, roads[i], float64(pcts[i]*10))
	}
	return t
}

func computeStandardOdds(cars [3]CarSpec, revealedSlot int, revealedRoad RoadID) [3]float64 {
	var wins [3]float64
	totalSamples := 0.0

	splits := [5][3]int{
		{34, 33, 33},
		{55, 25, 20},
		{20, 55, 25},
		{20, 25, 55},
		{42, 16, 42},
	}

	otherSlots := make([]int, 0, 2)
	for s := 0; s < 3; s++ {
		if s != revealedSlot {
			otherSlots = append(otherSlots, s)
		}
	}

	for _, rA := range AllRoads {
		for _, rB := range AllRoads {
			var roads [3]RoadID
			roads[revealedSlot] = revealedRoad
			roads[otherSlots[0]] = rA.ID
			roads[otherSlots[1]] = rB.ID

			for _, sp := range splits {
				times := [3]float64{
					rawFinishTime(cars[0].ID, roads, sp),
					rawFinishTime(cars[1].ID, roads, sp),
					rawFinishTime(cars[2].ID, roads, sp),
				}
				bestIdx := 0
				bestTime := times[0]
				for i := 1; i < 3; i++ {
					if times[i] < bestTime {
						bestTime = times[i]
						bestIdx = i
					}
				}
				wins[bestIdx] += 1.0
				totalSamples += 1.0
			}
		}
	}

	var odds [3]float64
	payoutFactor := 1.0 - HouseEdge
	for i := 0; i < 3; i++ {
		prob := clampFloat(wins[i]/totalSamples, 0.04, 0.85)
		odds[i] = roundOneDecimal(clampFloat(payoutFactor/prob, MinStandardOdds, MaxStandardOdds))
	}
	return odds
}

// ComputeDynamicOdds calculates exact parimutuel multiplier where HouseEdge is taken
// ONLY from the losing pool — winners ALWAYS get their principal back + proportional losing pool.
func ComputeDynamicOdds(totalPool, carPool int64, standardOdds float64) float64 {
	if totalPool <= 0 || carPool <= 0 {
		return roundOneDecimal(clampFloat(standardOdds, MinStandardOdds, MaxStandardOdds))
	}
	losingPool := totalPool - carPool
	if losingPool <= 0 {
		return 1.0
	}
	distributableProfit := float64(losingPool) * (1.0 - HouseEdge)
	raw := 1.0 + (distributableProfit / float64(carPool))
	return roundTwoDecimals(clampFloat(raw, MinDynamicOdds, MaxDynamicOdds))
}

// ComputeExactPayout returns the exact integer payout for a winning bettor:
// 100% of their own winning-car bet + their proportional share of the losing pool (after HouseEdge).
func ComputeExactPayout(winBet, totalPool, winCarPool int64) int64 {
	if winBet <= 0 || winCarPool <= 0 {
		return 0
	}
	losingPool := totalPool - winCarPool
	if losingPool <= 0 {
		return winBet
	}
	distributableProfit := math.Floor(float64(losingPool) * (1.0 - HouseEdge))
	profitShare := int64(math.Floor((float64(winBet) * distributableProfit) / float64(winCarPool)))
	payout := winBet + profitShare
	maxPayout := int64(math.Floor(float64(winBet) * MaxDynamicOdds))
	if payout > maxPayout {
		return maxPayout
	}
	return payout
}

// assignSmartBotTiers mimics real human betting psychology based on the visible road:
// - High Bet: Fastest car on the revealed road (e.g. Supercar on Highway).
// - Mid Bet: Usually (~72%) the best counter-terrain hedge (e.g. Monster Truck on Highway in case hidden roads are Potholes/Bumpy).
// - Jackpot: The remaining car stuck in the middle (e.g. Sports Car).
func assignSmartBotTiers(cars [3]CarSpec, revealedRoad RoadID, stdOdds [3]float64) [3]bots.OptionTier {
	order := []int{0, 1, 2}
	sort.SliceStable(order, func(i, j int) bool {
		spI := SpeedOnRoad(cars[order[i]].ID, revealedRoad)
		spJ := SpeedOnRoad(cars[order[j]].ID, revealedRoad)
		if spI != spJ {
			return spI > spJ
		}
		return stdOdds[order[i]] < stdOdds[order[j]]
	})

	highIdx := order[0]
	remA := order[1]
	remB := order[2]

	isFastRevealed := revealedRoad == RoadExpressway || revealedRoad == RoadHighway
	counterScore := func(carID CarID) int {
		if isFastRevealed {
			return SpeedOnRoad(carID, RoadPotholes) + SpeedOnRoad(carID, RoadBumpy) + SpeedOnRoad(carID, RoadDesert)
		}
		return SpeedOnRoad(carID, RoadExpressway) + SpeedOnRoad(carID, RoadHighway)
	}

	midIdx := remA
	jackpotIdx := remB

	if cryptoInt(100) < 72 {
		scoreA := counterScore(cars[remA].ID)
		scoreB := counterScore(cars[remB].ID)
		if scoreB > scoreA {
			midIdx = remB
			jackpotIdx = remA
		}
	} else if stdOdds[remB] < stdOdds[remA] {
		midIdx = remB
		jackpotIdx = remA
	}

	var tiers [3]bots.OptionTier
	tiers[highIdx] = bots.TierHigh
	tiers[midIdx] = bots.TierMid
	tiers[jackpotIdx] = bots.TierJackpot
	return tiers
}

func GenerateRound() GeneratedRound {
	cars := pickThreeUniqueCars()

	var roads [3]RoadID
	for i := 0; i < 3; i++ {
		roads[i] = AllRoads[cryptoInt(len(AllRoads))].ID
	}

	revealedSlot := cryptoInt(3)
	revealedRoad := roads[revealedSlot]
	pcts := pickRandomLengthSplit()

	segments := make([]SegmentSpec, 3)
	for i := 0; i < 3; i++ {
		segments[i] = SegmentSpec{
			Slot:        i,
			Road:        roads[i],
			Pct:         pcts[i],
			LengthUnits: pcts[i] * 10,
		}
	}

	type carTimingRaw struct {
		carID CarID
		s1    float64
		s2    float64
		s3    float64
		idx   int
	}
	rawList := make([]carTimingRaw, 3)
	for i := 0; i < 3; i++ {
		t1 := SegmentTimeSeconds(cars[i].ID, roads[0], float64(segments[0].LengthUnits))
		t2 := SegmentTimeSeconds(cars[i].ID, roads[1], float64(segments[1].LengthUnits))
		t3 := SegmentTimeSeconds(cars[i].ID, roads[2], float64(segments[2].LengthUnits))
		rawList[i] = carTimingRaw{
			carID: cars[i].ID,
			s1:    t1,
			s2:    t1 + t2,
			s3:    t1 + t2 + t3,
			idx:   i,
		}
	}

	sort.SliceStable(rawList, func(i, j int) bool {
		if math.Abs(rawList[i].s3-rawList[j].s3) > 1e-6 {
			return rawList[i].s3 < rawList[j].s3
		}
		spI := SpeedOnRoad(rawList[i].carID, roads[2])
		spJ := SpeedOnRoad(rawList[j].carID, roads[2])
		if spI != spJ {
			return spI > spJ
		}
		return rawList[i].idx < rawList[j].idx
	})

	winnerRaw := rawList[0]
	scale := 1.0
	if winnerRaw.s3 > 0 {
		scale = float64(WinnerDurationMs) / winnerRaw.s3
	}

	tracks := make(map[string]CarTrackTiming, 3)
	for rankIdx, item := range rawList {
		s1Ms := int64(math.Round(item.s1 * scale))
		s2Ms := int64(math.Round(item.s2 * scale))
		finMs := int64(math.Round(item.s3 * scale))
		if rankIdx == 0 {
			finMs = WinnerDurationMs
		} else if finMs <= WinnerDurationMs {
			finMs = WinnerDurationMs + int64(rankIdx*45)
		}
		if s2Ms < s1Ms {
			s2Ms = s1Ms
		}
		if finMs < s2Ms {
			finMs = s2Ms
		}
		tracks[string(item.carID)] = CarTrackTiming{
			CarID:    item.carID,
			S1Ms:     s1Ms,
			S2Ms:     s2Ms,
			FinishMs: finMs,
			Rank:     rankIdx + 1,
		}
	}

	stdOdds := computeStandardOdds(cars, revealedSlot, revealedRoad)
	tiers := assignSmartBotTiers(cars, revealedRoad, stdOdds)

	carSetups := make([]CarRoundSetup, 3)
	for i := 0; i < 3; i++ {
		carSetups[i] = CarRoundSetup{
			CarID:        cars[i].ID,
			Name:         cars[i].Name,
			StandardOdds: stdOdds[i],
			Tier:         tiers[i],
		}
	}

	return GeneratedRound{
		Cars:             carSetups,
		Segments:         segments,
		RevealedSlot:     revealedSlot,
		RevealedRoad:     revealedRoad,
		WinnerCarID:      winnerRaw.carID,
		WinnerDurationMs: WinnerDurationMs,
		Tracks:           tracks,
	}
}

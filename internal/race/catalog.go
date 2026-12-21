package race

import "sort"

type RoadID string

const (
	RoadExpressway RoadID = "expressway"
	RoadHighway    RoadID = "highway"
	RoadDirt       RoadID = "dirt"
	RoadBumpy      RoadID = "bumpy"
	RoadPotholes   RoadID = "potholes"
	RoadDesert     RoadID = "desert"
)

type CarID string

const (
	CarSupercar     CarID = "supercar"
	CarSportsCar    CarID = "sports_car"
	CarClassic      CarID = "car"
	CarSUV          CarID = "suv"
	CarORV          CarID = "orv"
	CarStockCar     CarID = "stock_car"
	CarMonsterTruck CarID = "monster_truck"
	CarMotorcycle   CarID = "motorcycle"
	CarATV          CarID = "atv"
)

type RoadSpec struct {
	ID         RoadID `json:"id"`
	Name       string `json:"name"`
	ShortName  string `json:"shortName"`
	TextureURL string `json:"textureUrl,omitempty"`
}

type CarSpec struct {
	ID           CarID          `json:"id"`
	Name         string         `json:"name"`
	SideImageURL string         `json:"sideImageUrl,omitempty"`
	TopImageURL  string         `json:"topImageUrl,omitempty"`
	Speeds       map[RoadID]int `json:"speeds"`
}

type CarSpeedRank struct {
	Rank  int    `json:"rank"`
	CarID CarID  `json:"carId"`
	Name  string `json:"name"`
	Speed int    `json:"speed"`
}

// AllRoads lists all 6 race track road types in display order.
var AllRoads = []RoadSpec{
	{ID: RoadExpressway, Name: "Expressway", ShortName: "Expressway"},
	{ID: RoadHighway, Name: "Highway", ShortName: "Highway"},
	{ID: RoadDirt, Name: "Dirt Road", ShortName: "Dirt"},
	{ID: RoadBumpy, Name: "Bumpy Road", ShortName: "Bumpy"},
	{ID: RoadPotholes, Name: "Potholes Road", ShortName: "Potholes"},
	{ID: RoadDesert, Name: "Desert", ShortName: "Desert"},
}

// AllCars is the single authoritative server-side car + road speed table.
var AllCars = []CarSpec{
	{
		ID:   CarSupercar,
		Name: "Supercar",
		Speeds: map[RoadID]int{
			RoadExpressway: 400,
			RoadHighway:    320,
			RoadDirt:       100,
			RoadBumpy:      60,
			RoadPotholes:   32,
			RoadDesert:     40,
		},
	},
	{
		ID:   CarSportsCar,
		Name: "Sports Car",
		Speeds: map[RoadID]int{
			RoadExpressway: 300,
			RoadHighway:    240,
			RoadDirt:       120,
			RoadBumpy:      66,
			RoadPotholes:   36,
			RoadDesert:     45,
		},
	},
	{
		ID:   CarClassic,
		Name: "Car",
		Speeds: map[RoadID]int{
			RoadExpressway: 250,
			RoadHighway:    200,
			RoadDirt:       130,
			RoadBumpy:      75,
			RoadPotholes:   45,
			RoadDesert:     50,
		},
	},
	{
		ID:   CarSUV,
		Name: "SUV",
		Speeds: map[RoadID]int{
			RoadExpressway: 190,
			RoadHighway:    152,
			RoadDirt:       137,
			RoadBumpy:      76,
			RoadPotholes:   48,
			RoadDesert:     57,
		},
	},
	{
		ID:   CarORV,
		Name: "ORV",
		Speeds: map[RoadID]int{
			RoadExpressway: 140,
			RoadHighway:    112,
			RoadDirt:       92,
			RoadBumpy:      91,
			RoadPotholes:   49,
			RoadDesert:     70,
		},
	},
	{
		ID:   CarStockCar,
		Name: "Stock Car",
		Speeds: map[RoadID]int{
			RoadExpressway: 100,
			RoadHighway:    100,
			RoadDirt:       80,
			RoadBumpy:      80,
			RoadPotholes:   60,
			RoadDesert:     80,
		},
	},
	{
		ID:   CarMonsterTruck,
		Name: "Monster Truck",
		Speeds: map[RoadID]int{
			RoadExpressway: 110,
			RoadHighway:    99,
			RoadDirt:       66,
			RoadBumpy:      99,
			RoadPotholes:   77,
			RoadDesert:     55,
		},
	},
	{
		ID:   CarMotorcycle,
		Name: "Motorcycle",
		Speeds: map[RoadID]int{
			RoadExpressway: 90,
			RoadHighway:    86,
			RoadDirt:       77,
			RoadBumpy:      81,
			RoadPotholes:   63,
			RoadDesert:     63,
		},
	},
	{
		ID:   CarATV,
		Name: "ATV",
		Speeds: map[RoadID]int{
			RoadExpressway: 80,
			RoadHighway:    80,
			RoadDirt:       76,
			RoadBumpy:      72,
			RoadPotholes:   72,
			RoadDesert:     72,
		},
	},
}

var (
	carByID  map[CarID]CarSpec
	roadByID map[RoadID]RoadSpec
)

func init() {
	carByID = make(map[CarID]CarSpec, len(AllCars))
	for _, c := range AllCars {
		carByID[c.ID] = c
	}
	roadByID = make(map[RoadID]RoadSpec, len(AllRoads))
	for _, r := range AllRoads {
		roadByID[r.ID] = r
	}
}

func FindCar(id CarID) (CarSpec, bool) {
	c, ok := carByID[id]
	return c, ok
}

func FindRoad(id RoadID) (RoadSpec, bool) {
	r, ok := roadByID[id]
	return r, ok
}

func IsValidCarID(id CarID) bool {
	_, ok := carByID[id]
	return ok
}

func IsValidRoadID(id RoadID) bool {
	_, ok := roadByID[id]
	return ok
}

// SpeedOnRoad returns the exact speed of a car on a given road (0 if invalid).
func SpeedOnRoad(carID CarID, roadID RoadID) int {
	car, ok := carByID[carID]
	if !ok {
		return 0
	}
	return car.Speeds[roadID]
}

// SegmentTimeSeconds returns raw travel time (length / speed) for a segment.
func SegmentTimeSeconds(carID CarID, roadID RoadID, lengthUnits float64) float64 {
	if lengthUnits <= 0 {
		return 0
	}
	speed := SpeedOnRoad(carID, roadID)
	if speed <= 0 {
		return 0
	}
	return lengthUnits / float64(speed)
}

// SpeedRankForRoad returns all 9 cars sorted fastest -> slowest for a road.
func SpeedRankForRoad(roadID RoadID) []CarSpeedRank {
	if !IsValidRoadID(roadID) {
		return nil
	}
	ranks := make([]CarSpeedRank, 0, len(AllCars))
	for _, c := range AllCars {
		ranks = append(ranks, CarSpeedRank{
			CarID: c.ID,
			Name:  c.Name,
			Speed: c.Speeds[roadID],
		})
	}
	sort.SliceStable(ranks, func(i, j int) bool {
		return ranks[i].Speed > ranks[j].Speed
	})
	for i := range ranks {
		ranks[i].Rank = i + 1
	}
	return ranks
}

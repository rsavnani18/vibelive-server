package levels

const MaxLevel = 55

// Cumulative lifetime coin thresholds for Levels 0 to 55
// Lv. 1..30: 1,000 -> 1,50,00,000 (1.5 Cr)
// Lv. 31..54: 1,75,00,000 -> 15,00,00,000 (15 Cr)
// Lv. 55: 25,00,00,000 (25 Cr)
var LevelThresholds = [MaxLevel + 1]int64{
	0,         // Lv. 0
	1000,      // Lv. 1
	2500,      // Lv. 2
	5000,      // Lv. 3
	8000,      // Lv. 4
	12000,     // Lv. 5
	17000,     // Lv. 6
	23000,     // Lv. 7
	30000,     // Lv. 8
	40000,     // Lv. 9
	52000,     // Lv. 10
	68000,     // Lv. 11
	88000,     // Lv. 12
	115000,    // Lv. 13
	150000,    // Lv. 14
	200000,    // Lv. 15
	300000,    // Lv. 16
	450000,    // Lv. 17
	650000,    // Lv. 18
	900000,    // Lv. 19
	1200000,   // Lv. 20
	1600000,   // Lv. 21
	2200000,   // Lv. 22
	3000000,   // Lv. 23
	4200000,   // Lv. 24
	5800000,   // Lv. 25
	8000000,   // Lv. 26
	10500000,  // Lv. 27
	12500000,  // Lv. 28
	14000000,  // Lv. 29
	15000000,  // Lv. 30 (1.50 Cr)
	17500000,  // Lv. 31 (1.75 Cr)
	20000000,  // Lv. 32 (2.00 Cr)
	23000000,  // Lv. 33 (2.30 Cr)
	26000000,  // Lv. 34 (2.60 Cr)
	29500000,  // Lv. 35 (2.95 Cr)
	33000000,  // Lv. 36 (3.30 Cr)
	37000000,  // Lv. 37 (3.70 Cr)
	41000000,  // Lv. 38 (4.10 Cr)
	45500000,  // Lv. 39 (4.55 Cr)
	50000000,  // Lv. 40 (5.00 Cr)
	55000000,  // Lv. 41 (5.50 Cr)
	60000000,  // Lv. 42 (6.00 Cr)
	65500000,  // Lv. 43 (6.55 Cr)
	71500000,  // Lv. 44 (7.15 Cr)
	78000000,  // Lv. 45 (7.80 Cr)
	85000000,  // Lv. 46 (8.50 Cr)
	92000000,  // Lv. 47 (9.20 Cr)
	99500000,  // Lv. 48 (9.95 Cr)
	107500000, // Lv. 49 (10.75 Cr)
	115500000, // Lv. 50 (11.55 Cr)
	124000000, // Lv. 51 (12.40 Cr)
	132500000, // Lv. 52 (13.25 Cr)
	141000000, // Lv. 53 (14.10 Cr)
	150000000, // Lv. 54 (15.00 Cr)
	250000000, // Lv. 55 (25.00 Cr)
}

type BadgeStyle struct {
	Level             int      `json:"level"`
	Kind              string   `json:"kind"` // "rich" or "charm"
	TierName          string   `json:"tierName"`
	TierSubtitle      string   `json:"tierSubtitle"`
	EmblemVariant     string   `json:"emblemVariant"`
	BgFrom            string   `json:"bgFrom"`
	BgVia             string   `json:"bgVia"`
	BgTo              string   `json:"bgTo"`
	TextColor         string   `json:"textColor"`
	BorderColor       string   `json:"borderColor"`
	GlowColor         string   `json:"glowColor"`
	IsGradient        bool     `json:"isGradient"`
	IsAnimated        bool     `json:"isAnimated"`
	HasGradientBorder bool     `json:"hasGradientBorder"`
	BorderColors      []string `json:"borderColors"`
}

type TierInfo struct {
	ID            string     `json:"id"`
	Name          string     `json:"name"`
	Subtitle      string     `json:"subtitle"`
	MinLevel      int        `json:"minLevel"`
	MaxLevel      int        `json:"maxLevel"`
	EmblemVariant string     `json:"emblemVariant"`
	Badge         BadgeStyle `json:"badge"`
}

type SlabItem struct {
	Level         int        `json:"level"`
	RequiredCoins int64      `json:"requiredCoins"`
	TierName      string     `json:"tierName"`
	Badge         BadgeStyle `json:"badge"`
}

type LevelProgress struct {
	Kind            string        `json:"kind"`
	Level           int           `json:"level"`
	MaxLevel        int           `json:"maxLevel"`
	TotalCoins      int64         `json:"totalCoins"`
	CurrentFloor    int64         `json:"currentFloor"`
	NextTarget      int64         `json:"nextTarget"`
	RemainingCoins  int64         `json:"remainingCoins"`
	ProgressPercent float64       `json:"progressPercent"`
	IsMaxLevel      bool          `json:"isMaxLevel"`
	Badge           BadgeStyle    `json:"badge"`
	Tiers           []TierInfo    `json:"tiers"`
	Slabs           []SlabItem    `json:"slabs"`
}

func ClampLevel(lvl int) int {
	if lvl < 0 {
		return 0
	}
	if lvl > MaxLevel {
		return MaxLevel
	}
	return lvl
}

// CalculateLevel computes authoritative level (0..55) from lifetime coins
func CalculateLevel(totalCoins int64) int {
	if totalCoins < LevelThresholds[1] {
		return 0
	}
	lvl := 0
	for i := 1; i <= MaxLevel; i++ {
		if totalCoins >= LevelThresholds[i] {
			lvl = i
		} else {
			break
		}
	}
	return lvl
}

// GetRichBadgeStyle returns male prestige progression (0..55):
// 0-14: Solid tones | 15-29: Shining shimmer | 30-55: Gradient + Animated colour-shifting border
func GetRichBadgeStyle(rawLevel int) BadgeStyle {
	lvl := ClampLevel(rawLevel)

	switch {
	case lvl == 0:
		return BadgeStyle{
			Level: lvl, Kind: "rich", TierName: "Steel Spark", TierSubtitle: "Brushed Slate",
			EmblemVariant: "slate",
			BgFrom: "#475569", BgVia: "#475569", BgTo: "#475569",
			TextColor: "#F8FAFC", BorderColor: "rgba(203,213,225,0.38)", GlowColor: "rgba(100,116,139,0.22)",
			IsGradient: false, IsAnimated: false, HasGradientBorder: false,
		}
	case lvl <= 5:
		return BadgeStyle{
			Level: lvl, Kind: "rich", TierName: "Amber Forge", TierSubtitle: "Burnished Bronze",
			EmblemVariant: "bronze",
			BgFrom: "#9A5B32", BgVia: "#9A5B32", BgTo: "#9A5B32",
			TextColor: "#FFFFFF", BorderColor: "rgba(253,186,116,0.5)", GlowColor: "rgba(180,83,9,0.3)",
			IsGradient: false, IsAnimated: false, HasGradientBorder: false,
		}
	case lvl <= 10:
		return BadgeStyle{
			Level: lvl, Kind: "rich", TierName: "Glacier Alloy", TierSubtitle: "Frosted Sterling",
			EmblemVariant: "silver",
			BgFrom: "#526D82", BgVia: "#526D82", BgTo: "#526D82",
			TextColor: "#FFFFFF", BorderColor: "rgba(226,232,240,0.55)", GlowColor: "rgba(148,163,184,0.34)",
			IsGradient: false, IsAnimated: false, HasGradientBorder: false,
		}
	case lvl <= 14:
		return BadgeStyle{
			Level: lvl, Kind: "rich", TierName: "Sky Horizon", TierSubtitle: "Cerulean Crest",
			EmblemVariant: "sky",
			BgFrom: "#0284C7", BgVia: "#0284C7", BgTo: "#0284C7",
			TextColor: "#FFFFFF", BorderColor: "rgba(125,211,252,0.6)", GlowColor: "rgba(14,165,233,0.38)",
			IsGradient: false, IsAnimated: false, HasGradientBorder: false,
		}
	case lvl <= 20:
		// Lv. 15-29: Shining Shimmer Animation
		return BadgeStyle{
			Level: lvl, Kind: "rich", TierName: "Cobalt Surge", TierSubtitle: "Royal Sapphire",
			EmblemVariant: "cobalt",
			BgFrom: "#1D4ED8", BgVia: "#2563EB", BgTo: "#1E40AF",
			TextColor: "#FFFFFF", BorderColor: "rgba(147,197,253,0.72)", GlowColor: "rgba(37,99,235,0.48)",
			IsGradient: false, IsAnimated: true, HasGradientBorder: false,
		}
	case lvl <= 25:
		return BadgeStyle{
			Level: lvl, Kind: "rich", TierName: "Solar Blaze", TierSubtitle: "Molten Amber",
			EmblemVariant: "solar",
			BgFrom: "#EA580C", BgVia: "#F97316", BgTo: "#C2410C",
			TextColor: "#FFFFFF", BorderColor: "rgba(253,186,116,0.75)", GlowColor: "rgba(249,115,22,0.52)",
			IsGradient: false, IsAnimated: true, HasGradientBorder: false,
		}
	case lvl <= 29:
		return BadgeStyle{
			Level: lvl, Kind: "rich", TierName: "Crimson Crest", TierSubtitle: "Scarlet Flame",
			EmblemVariant: "crimson",
			BgFrom: "#DC2626", BgVia: "#E11D48", BgTo: "#B91C1C",
			TextColor: "#FFFFFF", BorderColor: "rgba(254,202,202,0.78)", GlowColor: "rgba(220,38,38,0.55)",
			IsGradient: false, IsAnimated: true, HasGradientBorder: false,
		}
	case lvl <= 36:
		// Lv. 30-55: Multi-stop Gradient + Animated Colour-Changing Border
		return BadgeStyle{
			Level: lvl, Kind: "rich", TierName: "Aurelia Gold", TierSubtitle: "24K Sovereign",
			EmblemVariant: "gold",
			BgFrom: "#78350F", BgVia: "#D97706", BgTo: "#FACC15",
			TextColor: "#FFFFFF", BorderColor: "rgba(254,240,138,0.9)", GlowColor: "rgba(234,179,8,0.62)",
			IsGradient: true, IsAnimated: true, HasGradientBorder: true,
			BorderColors: []string{"#FDE047", "#F97316", "#38BDF8", "#FACC15"},
		}
	case lvl <= 43:
		return BadgeStyle{
			Level: lvl, Kind: "rich", TierName: "Obsidian Crown", TierSubtitle: "Black Diamond",
			EmblemVariant: "obsidian",
			BgFrom: "#0F172A", BgVia: "#334155", BgTo: "#CA8A04",
			TextColor: "#FEF9C3", BorderColor: "rgba(253,224,71,0.9)", GlowColor: "rgba(202,138,4,0.62)",
			IsGradient: true, IsAnimated: true, HasGradientBorder: true,
			BorderColors: []string{"#FACC15", "#94A3B8", "#FB923C", "#FEF08A"},
		}
	case lvl <= 50:
		return BadgeStyle{
			Level: lvl, Kind: "rich", TierName: "Azure Emperor", TierSubtitle: "Imperial Sapphire",
			EmblemVariant: "emperor",
			BgFrom: "#1E1B4B", BgVia: "#1D4ED8", BgTo: "#06B6D4",
			TextColor: "#FFFFFF", BorderColor: "rgba(165,243,252,0.92)", GlowColor: "rgba(14,165,233,0.68)",
			IsGradient: true, IsAnimated: true, HasGradientBorder: true,
			BorderColors: []string{"#38BDF8", "#FACC15", "#818CF8", "#22D3EE"},
		}
	default:
		// Lv. 51-55 Supreme
		return BadgeStyle{
			Level: lvl, Kind: "rich", TierName: "Astral Monarch", TierSubtitle: "Prismatic Crown",
			EmblemVariant: "astral",
			BgFrom: "#312E81", BgVia: "#EA580C", BgTo: "#FACC15",
			TextColor: "#FFFFFF", BorderColor: "rgba(254,249,195,0.96)", GlowColor: "rgba(245,158,11,0.78)",
			IsGradient: true, IsAnimated: true, HasGradientBorder: true,
			BorderColors: []string{"#38BDF8", "#F97316", "#FACC15", "#EF4444", "#38BDF8"},
		}
	}
}

// GetCharmBadgeStyle returns female prestige progression (0..55):
// 0-14: Solid tones | 15-29: Shining shimmer | 30-55: Gradient + Animated colour-shifting border
func GetCharmBadgeStyle(rawLevel int) BadgeStyle {
	lvl := ClampLevel(rawLevel)

	switch {
	case lvl == 0:
		return BadgeStyle{
			Level: lvl, Kind: "charm", TierName: "Pearl Mist", TierSubtitle: "Soft Blush",
			EmblemVariant: "pearl",
			BgFrom: "#9D5C7A", BgVia: "#9D5C7A", BgTo: "#9D5C7A",
			TextColor: "#FFFFFF", BorderColor: "rgba(249,168,212,0.42)", GlowColor: "rgba(219,39,119,0.22)",
			IsGradient: false, IsAnimated: false, HasGradientBorder: false,
		}
	case lvl <= 5:
		return BadgeStyle{
			Level: lvl, Kind: "charm", TierName: "Petal Blush", TierSubtitle: "Soft Pink",
			EmblemVariant: "petal",
			BgFrom: "#EC4899", BgVia: "#EC4899", BgTo: "#EC4899",
			TextColor: "#FFFFFF", BorderColor: "rgba(251,207,232,0.58)", GlowColor: "rgba(236,72,153,0.34)",
			IsGradient: false, IsAnimated: false, HasGradientBorder: false,
		}
	case lvl <= 10:
		return BadgeStyle{
			Level: lvl, Kind: "charm", TierName: "Peach Nectar", TierSubtitle: "Coral Glow",
			EmblemVariant: "peach",
			BgFrom: "#FB7185", BgVia: "#FB7185", BgTo: "#FB7185",
			TextColor: "#FFFFFF", BorderColor: "rgba(254,205,211,0.62)", GlowColor: "rgba(251,113,133,0.38)",
			IsGradient: false, IsAnimated: false, HasGradientBorder: false,
		}
	case lvl <= 14:
		return BadgeStyle{
			Level: lvl, Kind: "charm", TierName: "Aqua Mist", TierSubtitle: "Crystal Cyan",
			EmblemVariant: "aqua",
			BgFrom: "#0891B2", BgVia: "#0891B2", BgTo: "#0891B2",
			TextColor: "#FFFFFF", BorderColor: "rgba(165,243,252,0.64)", GlowColor: "rgba(6,182,212,0.4)",
			IsGradient: false, IsAnimated: false, HasGradientBorder: false,
		}
	case lvl <= 20:
		// Lv. 15-29: Shining Shimmer Animation
		return BadgeStyle{
			Level: lvl, Kind: "charm", TierName: "Velvet Rose", TierSubtitle: "Vibrant Pink",
			EmblemVariant: "velvet",
			BgFrom: "#DB2777", BgVia: "#EC4899", BgTo: "#BE185D",
			TextColor: "#FFFFFF", BorderColor: "rgba(244,114,182,0.74)", GlowColor: "rgba(219,39,119,0.5)",
			IsGradient: false, IsAnimated: true, HasGradientBorder: false,
		}
	case lvl <= 25:
		return BadgeStyle{
			Level: lvl, Kind: "charm", TierName: "Mystic Iris", TierSubtitle: "Royal Lavender",
			EmblemVariant: "iris",
			BgFrom: "#7C3AED", BgVia: "#9333EA", BgTo: "#6D28D9",
			TextColor: "#FFFFFF", BorderColor: "rgba(221,214,254,0.78)", GlowColor: "rgba(124,58,237,0.54)",
			IsGradient: false, IsAnimated: true, HasGradientBorder: false,
		}
	case lvl <= 29:
		return BadgeStyle{
			Level: lvl, Kind: "charm", TierName: "Orchid Crown", TierSubtitle: "Amethyst Bloom",
			EmblemVariant: "orchid",
			BgFrom: "#A21CAF", BgVia: "#C026D3", BgTo: "#86198F",
			TextColor: "#FFFFFF", BorderColor: "rgba(245,208,254,0.8)", GlowColor: "rgba(192,38,211,0.56)",
			IsGradient: false, IsAnimated: true, HasGradientBorder: false,
		}
	case lvl <= 36:
		// Lv. 30-55: Multi-stop Gradient + Animated Colour-Changing Border
		return BadgeStyle{
			Level: lvl, Kind: "charm", TierName: "Rose Aurelia", TierSubtitle: "Champagne Rose Gold",
			EmblemVariant: "rosegold",
			BgFrom: "#9F1239", BgVia: "#E11D48", BgTo: "#FDBA74",
			TextColor: "#FFFFFF", BorderColor: "rgba(254,215,170,0.9)", GlowColor: "rgba(244,63,94,0.62)",
			IsGradient: true, IsAnimated: true, HasGradientBorder: true,
			BorderColors: []string{"#FDBA74", "#F472B6", "#C084FC", "#FED7AA"},
		}
	case lvl <= 43:
		return BadgeStyle{
			Level: lvl, Kind: "charm", TierName: "Scarlet Queen", TierSubtitle: "Empress Ruby",
			EmblemVariant: "empress",
			BgFrom: "#881337", BgVia: "#BE123C", BgTo: "#F59E0B",
			TextColor: "#FFFFFF", BorderColor: "rgba(254,205,211,0.92)", GlowColor: "rgba(225,29,72,0.66)",
			IsGradient: true, IsAnimated: true, HasGradientBorder: true,
			BorderColors: []string{"#FB7185", "#FACC15", "#E879F9", "#FDA4AF"},
		}
	case lvl <= 50:
		return BadgeStyle{
			Level: lvl, Kind: "charm", TierName: "Platinum Tiara", TierSubtitle: "Starlight Platinum",
			EmblemVariant: "platinum",
			BgFrom: "#334155", BgVia: "#94A3B8", BgTo: "#FBCFE8",
			TextColor: "#0F172A", BorderColor: "rgba(255,255,255,0.95)", GlowColor: "rgba(244,114,182,0.68)",
			IsGradient: true, IsAnimated: true, HasGradientBorder: true,
			BorderColors: []string{"#F9A8D4", "#67E8F9", "#E2E8F0", "#C084FC"},
		}
	default:
		// Lv. 51-55 Supreme
		return BadgeStyle{
			Level: lvl, Kind: "charm", TierName: "Celestial Goddess", TierSubtitle: "Holographic Opal",
			EmblemVariant: "goddess",
			BgFrom: "#6D28D9", BgVia: "#EC4899", BgTo: "#38BDF8",
			TextColor: "#FFFFFF", BorderColor: "rgba(255,255,255,0.98)", GlowColor: "rgba(236,72,153,0.78)",
			IsGradient: true, IsAnimated: true, HasGradientBorder: true,
			BorderColors: []string{"#F472B6", "#38BDF8", "#C084FC", "#FDBA74", "#F472B6"},
		}
	}
}

func BuildTiers(kind string) []TierInfo {
	ranges := [][2]int{
		{0, 0},
		{1, 5},
		{6, 10},
		{11, 14},
		{15, 20},
		{21, 25},
		{26, 29},
		{30, 36},
		{37, 43},
		{44, 50},
		{51, 55},
	}

	tiers := make([]TierInfo, 0, len(ranges))
	for idx, r := range ranges {
		var style BadgeStyle
		if kind == "charm" {
			style = GetCharmBadgeStyle(r[1])
		} else {
			style = GetRichBadgeStyle(r[1])
		}
		tiers = append(tiers, TierInfo{
			ID:            kind + "_" + string(rune('a'+idx)),
			Name:          style.TierName,
			Subtitle:      style.TierSubtitle,
			MinLevel:      r[0],
			MaxLevel:      r[1],
			EmblemVariant: style.EmblemVariant,
			Badge:         style,
		})
	}
	return tiers
}

func BuildSlabs(kind string) []SlabItem {
	slabs := make([]SlabItem, 0, MaxLevel)
	for lvl := 1; lvl <= MaxLevel; lvl++ {
		var style BadgeStyle
		if kind == "charm" {
			style = GetCharmBadgeStyle(lvl)
		} else {
			style = GetRichBadgeStyle(lvl)
		}
		slabs = append(slabs, SlabItem{
			Level:         lvl,
			RequiredCoins: LevelThresholds[lvl],
			TierName:      style.TierName,
			Badge:         style,
		})
	}
	return slabs
}

func BuildProgress(kind string, totalCoins int64) LevelProgress {
	lvl := CalculateLevel(totalCoins)
	var badge BadgeStyle
	if kind == "charm" {
		badge = GetCharmBadgeStyle(lvl)
	} else {
		kind = "rich"
		badge = GetRichBadgeStyle(lvl)
	}

	tiers := BuildTiers(kind)
	slabs := BuildSlabs(kind)

	if lvl >= MaxLevel {
		return LevelProgress{
			Kind:            kind,
			Level:           MaxLevel,
			MaxLevel:        MaxLevel,
			TotalCoins:      totalCoins,
			CurrentFloor:    LevelThresholds[MaxLevel],
			NextTarget:      LevelThresholds[MaxLevel],
			RemainingCoins:  0,
			ProgressPercent: 100,
			IsMaxLevel:      true,
			Badge:           badge,
			Tiers:           tiers,
			Slabs:           slabs,
		}
	}

	floor := LevelThresholds[lvl]
	next := LevelThresholds[lvl+1]
	span := next - floor
	earnedInTier := totalCoins - floor
	if earnedInTier < 0 {
		earnedInTier = 0
	}
	pct := 0.0
	if span > 0 {
		pct = (float64(earnedInTier) / float64(span)) * 100
		if pct > 100 {
			pct = 100
		}
	}

	return LevelProgress{
		Kind:            kind,
		Level:           lvl,
		MaxLevel:        MaxLevel,
		TotalCoins:      totalCoins,
		CurrentFloor:    floor,
		NextTarget:      next,
		RemainingCoins:  next - totalCoins,
		ProgressPercent: pct,
		IsMaxLevel:      false,
		Badge:           badge,
		Tiers:           tiers,
		Slabs:           slabs,
	}
}

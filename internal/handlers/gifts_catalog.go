package handlers

import (
	_ "embed"
	"encoding/json"
	"log"
	"strings"
)

//go:embed gifts_catalog.json
var rawGiftsCatalogJSON []byte

type PartyGiftCatalogItem struct {
	ID        string  `json:"id"`
	Name      string  `json:"name"`
	Format    string  `json:"format"` // "svga" | "mp4"
	ThumbURL  string  `json:"thumbUrl"`
	MediaURL  string  `json:"mediaUrl"`
	SoundURL  string  `json:"soundUrl,omitempty"`
	Diamonds  int64   `json:"diamonds"`
	Opacity   float64 `json:"opacity"`
	BlendMode string  `json:"blendMode"` // "normal" | "screen"
	Fit       string  `json:"fit"`       // "cover" | "contain"
}

type rawGiftCatalogEntry struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	Format    string   `json:"format"`
	ThumbURL  string   `json:"thumbUrl"`
	MediaURL  string   `json:"mediaUrl"`
	SoundURL  string   `json:"soundUrl,omitempty"`
	Diamonds  int64    `json:"diamonds"`
	Opacity   *float64 `json:"opacity,omitempty"`
	BlendMode string   `json:"blendMode,omitempty"`
	Fit       string   `json:"fit,omitempty"`
	Enabled   *bool    `json:"enabled,omitempty"`
}

var (
	partyGiftCatalog = make([]PartyGiftCatalogItem, 0)
	partyGiftByID    = make(map[string]PartyGiftCatalogItem)
)

func init() {
	var rawList []rawGiftCatalogEntry
	if err := json.Unmarshal(rawGiftsCatalogJSON, &rawList); err != nil {
		log.Fatalf("gifts_catalog.json parse error: %v", err)
	}

	catalog := make([]PartyGiftCatalogItem, 0, len(rawList))
	index := make(map[string]PartyGiftCatalogItem, len(rawList))

	for i, entry := range rawList {
		if entry.Enabled != nil && !*entry.Enabled {
			continue
		}

		id := strings.TrimSpace(entry.ID)
		name := strings.TrimSpace(entry.Name)
		thumbURL := strings.TrimSpace(entry.ThumbURL)
		mediaURL := strings.TrimSpace(entry.MediaURL)
		soundURL := strings.TrimSpace(entry.SoundURL)

		if id == "" || name == "" || mediaURL == "" || entry.Diamonds <= 0 {
			log.Fatalf("gifts_catalog.json invalid entry at index %d (id=%q): id, name, mediaUrl, and diamonds > 0 are required", i, id)
		}
		if _, dup := index[id]; dup {
			log.Fatalf("gifts_catalog.json duplicate gift id %q", id)
		}

		format := strings.ToLower(strings.TrimSpace(entry.Format))
		if format != "mp4" {
			format = "svga"
		}

		opacity := 1.0
		if format == "mp4" {
			opacity = 0.82
		}
		if entry.Opacity != nil && *entry.Opacity > 0 && *entry.Opacity <= 1 {
			opacity = *entry.Opacity
		}

		blendMode := strings.ToLower(strings.TrimSpace(entry.BlendMode))
		if blendMode != "screen" {
			blendMode = "normal"
		}

		fit := strings.ToLower(strings.TrimSpace(entry.Fit))
		if fit != "cover" && fit != "contain" {
			if format == "mp4" {
				fit = "cover"
			} else {
				fit = "contain"
			}
		}

		item := PartyGiftCatalogItem{
			ID:        id,
			Name:      name,
			Format:    format,
			ThumbURL:  thumbURL,
			MediaURL:  mediaURL,
			SoundURL:  soundURL,
			Diamonds:  entry.Diamonds,
			Opacity:   opacity,
			BlendMode: blendMode,
			Fit:       fit,
		}
		catalog = append(catalog, item)
		index[id] = item
	}

	partyGiftCatalog = catalog
	partyGiftByID = index
	log.Printf("Loaded %d active party gifts from gifts_catalog.json", len(partyGiftCatalog))
}

func findPartyGift(id string) (PartyGiftCatalogItem, bool) {
	item, ok := partyGiftByID[strings.TrimSpace(id)]
	return item, ok
}

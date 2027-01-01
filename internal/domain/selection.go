package domain

import "errors"

var ErrCatalogEmpty = errors.New("catalog empty")
var ErrNoMatch = errors.New("no matching image")

type SelectionRules struct {
	DeliveryMode        string     `json:"-"`
	AllowedRatings      []string   `json:"allowed_ratings"`
	AllowedAI           []string   `json:"allowed_ai"`
	ExcludeManga        bool       `json:"exclude_manga"`
	IncludeTags         [][]string `json:"included_tags"`
	ExcludeTags         []string   `json:"excluded_tags"`
	MinWidth            int        `json:"min_width"`
	MinHeight           int        `json:"min_height"`
	Orientation         string     `json:"orientation"`
	OrientationFallback string     `json:"orientation_fallback"`
	Strategy            string     `json:"strategy"`
}

const DefaultSelectionStrategy = "stratified"

func DefaultRules() SelectionRules {
	return SelectionRules{AllowedRatings: []string{"safe"}, AllowedAI: []string{"non_ai"}, ExcludeManga: true, Orientation: "any", Strategy: DefaultSelectionStrategy}
}

type SelectionRequest struct {
	SelectionRules
	ArtistID  int64
	AccountID string
	// Overrides records explicitly supplied HTTP filters; omitted fields inherit preferences.
	Overrides map[string]bool `json:"-"`
}
type SelectedPage struct {
	IllustID           int64  `json:"illust_id,string"`
	ArtistID           int64  `json:"artist_id,string"`
	ArtistName         string `json:"artist_name,omitempty"`
	Title              string `json:"title,omitempty"`
	PageIndex          int    `json:"page_index"`
	PageCount          int    `json:"page_count,omitempty"`
	PageIndices        []int  `json:"page_indices,omitempty"`
	Width              int    `json:"width"`
	Height             int    `json:"height"`
	OriginalURL        string `json:"-"`
	PreviewURL         string `json:"-"`
	PreviewIsThumbnail bool   `json:"-"`
	SelectionID        string `json:"selection_id"`
	Repeated           bool   `json:"repeated"`
}

func ValidateRules(r SelectionRules) error {
	if r.MinWidth < 0 || r.MinHeight < 0 || r.MinWidth > 100000 || r.MinHeight > 100000 || len(r.IncludeTags) > 20 || len(r.ExcludeTags) > 100 {
		return ErrInvalid
	}
	for _, s := range r.AllowedRatings {
		if s != "safe" && s != "r18" && s != "r18g" && s != "unknown" {
			return ErrInvalid
		}
	}
	for _, s := range r.AllowedAI {
		if s != "non_ai" && s != "ai" && s != "unknown" {
			return ErrInvalid
		}
	}
	switch r.Orientation {
	case "", "any", "portrait", "landscape", "square":
	default:
		return ErrInvalid
	}
	switch r.OrientationFallback {
	case "", "first_page":
	default:
		return ErrInvalid
	}
	switch r.Strategy {
	case "", "balanced", "random", "stratified", "popular":
	default:
		return ErrInvalid
	}
	for _, g := range r.IncludeTags {
		if len(g) == 0 || len(g) > 20 {
			return ErrInvalid
		}
		for _, t := range g {
			if t == "" || len(t) > 256 {
				return ErrInvalid
			}
		}
	}
	for _, t := range r.ExcludeTags {
		if t == "" || len(t) > 256 {
			return ErrInvalid
		}
	}
	return nil
}

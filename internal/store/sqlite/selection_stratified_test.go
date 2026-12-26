package sqlite

import (
	"context"
	"database/sql"
	"math"
	"testing"
	"time"

	"github.com/Untitled572/pixiv-curator/internal/domain"
)

func TestStratifiedWeightingAndPageDamping(t *testing.T) {
	cases := []struct {
		name                 string
		pages                int
		multiplier, expected float64
	}{
		{"neutral multi-page artist", 25, 1, .5},
		{"single-work cooldown", 1, .25, .2},
		{"uniform work multiplier", 1, 1.35, 1.35 / 2.35},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := &stratifiedWork{id: 1, artist: 1, multiplier: tc.multiplier}
			for i := 0; i < tc.pages; i++ {
				a.pages = append(a.pages, i)
			}
			b := &stratifiedWork{id: 2, artist: 2, multiplier: 1, pages: []int{0}}
			const n = 30000
			count := 0
			for i := 0; i < n; i++ {
				if stratifiedLottery([]*stratifiedWork{a, b}, nil, nil).page.ArtistID == 1 {
					count++
				}
			}
			observed := float64(count) / n
			if math.Abs(observed-tc.expected) > .02 {
				t.Fatalf("observed %.3f, expected %.3f", observed, tc.expected)
			}
		})
	}
}
func TestCooldownAnchors(t *testing.T) {
	now := time.Unix(2000000, 0)
	for _, tc := range []struct {
		age  time.Duration
		want float64
	}{{0, .25}, {24 * time.Hour, .4}, {7 * 24 * time.Hour, 1}} {
		got := cooldownFactor(now, now.Add(-tc.age).UnixMilli(), 24*time.Hour, 7*24*time.Hour, .25, .4)
		if math.Abs(got-tc.want) > 1e-9 {
			t.Errorf("age %v: got %v want %v", tc.age, got, tc.want)
		}
	}
	if got := cooldownFactor(now, 0, 24*time.Hour, 7*24*time.Hour, .25, .4); got != 1 {
		t.Fatalf("missing exposure: %v", got)
	}
}

func TestStratifiedSelectionUsesShortRecheck(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	seedEligibleArtist(t, s, 8201, "approved")
	seedSelectionArtwork(t, s, 8202, 8201, "safe", "non_ai", nil, 1)
	seedSelectionArtwork(t, s, 8203, 8201, "safe", "non_ai", nil, 1)
	req := domain.SelectionRequest{SelectionRules: domain.SelectionRules{Strategy: "stratified"}}
	a, err := s.Select(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.Select(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if a.IllustID == b.IllustID {
		t.Fatal("recent artwork repeated while alternative exists")
	}
	c, err := s.Select(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if !c.Repeated {
		t.Fatal("expected fallback after exhausting eligible works")
	}
	var n int
	if err = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM distribution_history`).Scan(&n); err != nil || n != 3 {
		t.Fatalf("history=%d err=%v", n, err)
	}
}

func TestConcurrentStratifiedAvoidsSameWork(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	seedEligibleArtist(t, s, 8301, "approved")
	seedSelectionArtwork(t, s, 8302, 8301, "safe", "non_ai", nil, 1)
	seedSelectionArtwork(t, s, 8303, 8301, "safe", "non_ai", nil, 1)
	req := domain.SelectionRequest{SelectionRules: domain.SelectionRules{Strategy: "stratified"}}
	type result struct {
		p domain.SelectedPage
		e error
	}
	ch := make(chan result, 2)
	for i := 0; i < 2; i++ {
		go func() { p, e := s.Select(ctx, req); ch <- result{p, e} }()
	}
	a, b := <-ch, <-ch
	if a.e != nil || b.e != nil {
		t.Fatalf("selection errors: %v %v", a.e, b.e)
	}
	if a.p.IllustID == b.p.IllustID {
		t.Fatalf("same artwork selected concurrently: %d", a.p.IllustID)
	}
}

func TestArtistFeedbackMultiplierThresholds(t *testing.T) {
	if got := artistFeedbackMultiplier(0, 0); got != 1 {
		t.Fatalf("neutral=%v want 1", got)
	}
	if got := artistFeedbackMultiplier(0, 1); got != .95 {
		t.Fatalf("1 dislike=%v want 0.95", got)
	}
	if got := artistFeedbackMultiplier(0, 2); got != .88 {
		t.Fatalf("2 dislikes=%v want 0.88", got)
	}
	d3 := artistFeedbackMultiplier(0, 3)
	d5 := artistFeedbackMultiplier(0, 5)
	d20 := artistFeedbackMultiplier(0, 20)
	if !(d3 < .80 && d3 > .70 && d5 < d3 && d20 == .35) {
		t.Fatalf("unexpected decay: d3=%.3f d5=%.3f d20=%.3f", d3, d5, d20)
	}
	if l3 := artistFeedbackMultiplier(3, 0); l3 <= 1.0 || l3 > 1.28 {
		t.Fatalf("3 likes=%.3f out of (1, 1.28]", l3)
	}
}

func TestEraFeedbackMultiplierWindowAndBounds(t *testing.T) {
	const day = int64(24 * time.Hour / time.Millisecond)
	base := int64(1700000000000)
	eras := []eraFeedback{{publishedAt: base, delta: -1}}

	if got := eraFeedbackMultiplier(0, eras); got != 1 {
		t.Fatalf("unknown publishedAt=%v want 1", got)
	}
	sameDay := eraFeedbackMultiplier(base, eras)
	halfLife := eraFeedbackMultiplier(base+90*day, eras)
	beyondYear := eraFeedbackMultiplier(base+400*day, eras)
	if !(sameDay >= .72 && sameDay < .90) {
		t.Fatalf("sameDay=%.3f out of [0.72, 0.90)", sameDay)
	}
	if !(halfLife > sameDay && halfLife < 1.0) {
		t.Fatalf("halfLife=%.3f expected between sameDay=%.3f and 1.0", halfLife, sameDay)
	}
	if beyondYear != 1 {
		t.Fatalf("beyondYear=%v want 1", beyondYear)
	}
	// Heavy dislikes in the same era remain gently bounded at 0.72.
	heavy := []eraFeedback{{publishedAt: base, delta: -1}, {publishedAt: base + day, delta: -1}, {publishedAt: base - day, delta: -1}}
	if got := eraFeedbackMultiplier(base, heavy); got != .72 {
		t.Fatalf("heavy era dislike=%v want 0.72", got)
	}
	// Likes in the same era remain bounded at 1.18.
	liked := []eraFeedback{{publishedAt: base, delta: 1}, {publishedAt: base + day, delta: 1}}
	if got := eraFeedbackMultiplier(base, liked); got != 1.18 {
		t.Fatalf("heavy era like=%v want 1.18", got)
	}
}

func TestStratifiedTagFeedbackArtistLocalAndGlobalConsensus(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	seedEligibleArtist(t, s, 1, "approved")
	seedEligibleArtist(t, s, 2, "approved")
	seedEligibleArtist(t, s, 3, "approved")

	// Artist 1 has two works with tag "mecha": 101 (disliked) and 102 (sibling).
	seedSelectionArtwork(t, s, 101, 1, "safe", "non_ai", []string{"mecha"}, 1)
	seedSelectionArtwork(t, s, 102, 1, "safe", "non_ai", []string{"mecha"}, 1)
	// Artist 2 and Artist 3 also have works with tag "mecha".
	seedSelectionArtwork(t, s, 201, 2, "safe", "non_ai", []string{"mecha"}, 1)
	seedSelectionArtwork(t, s, 301, 3, "safe", "non_ai", []string{"mecha"}, 1)

	if _, err := s.SetImageFeedback(ctx, 101, 0, "dislike"); err != nil {
		t.Fatal(err)
	}

	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	fb, err := loadStratifiedFeedback(ctx, tx)
	if err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	mults, err := s.feedbackMultipliersForSelection(ctx, tx, fb, 4)
	tx.Rollback()
	if err != nil {
		t.Fatal(err)
	}
	// Single-artist dislike must penalize artist 1's sibling work 102, but NOT artist 2/3.
	if !(mults[102] > 0 && mults[102] < 1) {
		t.Fatalf("artist 1 sibling work 102 should be penalized, got %v", mults[102])
	}
	if mults[201] != 0 || mults[301] != 0 {
		t.Fatalf("single-artist dislike leaked to other artists: 201=%v 301=%v", mults[201], mults[301])
	}

	// Disliking a second distinct artist's "mecha" work activates global tag consensus for artist 3 too.
	if _, err := s.SetImageFeedback(ctx, 201, 0, "dislike"); err != nil {
		t.Fatal(err)
	}
	tx, err = s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	fb, err = loadStratifiedFeedback(ctx, tx)
	if err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	mults, err = s.feedbackMultipliersForSelection(ctx, tx, fb, 4)
	tx.Rollback()
	if err != nil {
		t.Fatal(err)
	}
	if !(mults[301] > 0 && mults[301] < 1) {
		t.Fatalf("two-artist consensus should penalize artist 3's work 301, got %v", mults[301])
	}
}

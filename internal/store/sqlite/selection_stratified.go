package sqlite

import (
	"context"
	"database/sql"
	"math"
	"math/rand/v2"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Untitled572/pixiv-curator/internal/domain"
)

type stratifiedWork struct {
	id, artist, created int64
	bookmarks, views    sql.NullInt64
	pages               []int
	multiplier          float64
}
type stratifiedArtist struct {
	id     int64
	works  []*stratifiedWork
	weight float64
}
type tagVote struct{ likes, dislikes, documents float64 }
type feedbackTagSnapshot struct {
	voteKey     string
	multipliers map[int64]float64
	expiresAt   time.Time
}

func voteSignature(votes map[int64]*tagVote) string {
	ids := make([]int64, 0, len(votes))
	for id := range votes {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	var b strings.Builder
	b.Grow(len(ids) * 16)
	for _, id := range ids {
		v := votes[id]
		b.WriteString(strconv.FormatInt(id, 10))
		b.WriteByte(':')
		b.WriteString(strconv.FormatInt(int64(v.likes), 10))
		b.WriteByte(':')
		b.WriteString(strconv.FormatInt(int64(v.dislikes), 10))
		b.WriteByte(';')
	}
	return b.String()
}

// feedbackMultipliersForSelection precomputes and caches per-artwork tag bias
// multipliers so each /random call does an O(1) map lookup instead of scanning
// hundreds of thousands of artwork_tags rows on every request.
func (s *Store) feedbackMultipliersForSelection(ctx context.Context, tx *sql.Tx, votes map[int64]*tagVote, workCount int) (map[int64]float64, error) {
	sig := voteSignature(votes)
	now := time.Now()
	if cached := s.stratifiedFeedbackTags.Load(); cached != nil && now.Before(cached.expiresAt) && cached.voteKey == sig {
		return cached.multipliers, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT at.illust_id,at.tag_id FROM artwork_tags at
		WHERE at.tag_id IN (SELECT DISTINCT v.tag_id FROM image_feedback f CROSS JOIN artwork_tags v ON v.illust_id=f.illust_id)`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	docCounts := make(map[int64]float64, len(votes))
	type pair struct{ workID, tagID int64 }
	pairs := make([]pair, 0, 1024)
	for rows.Next() {
		var p pair
		if err = rows.Scan(&p.workID, &p.tagID); err != nil {
			return nil, err
		}
		if _, ok := votes[p.tagID]; !ok {
			continue
		}
		docCounts[p.tagID]++
		pairs = append(pairs, p)
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	totalDocs := float64(max(1, workCount))
	type accum struct{ bias, norm float64 }
	acc := make(map[int64]accum, len(pairs)/4+1)
	idfByTag := make(map[int64]float64, len(votes))
	biasByTag := make(map[int64]float64, len(votes))
	for tagID, v := range votes {
		n := v.likes + v.dislikes
		idf := math.Log(1 + totalDocs/(1+docCounts[tagID]))
		idfByTag[tagID] = idf
		biasByTag[tagID] = idf * ((v.likes - v.dislikes) / (n + 30))
	}
	for _, p := range pairs {
		cur := acc[p.workID]
		cur.bias += biasByTag[p.tagID]
		cur.norm += idfByTag[p.tagID]
		acc[p.workID] = cur
	}
	multipliers := make(map[int64]float64, len(acc))
	for workID, a := range acc {
		if a.norm > 0 {
			m := math.Max(.75, math.Min(1.35, math.Exp(.35*a.bias/a.norm)))
			if math.Abs(m-1) > 1e-6 {
				multipliers[workID] = m
			}
		}
	}
	s.stratifiedFeedbackTags.Store(&feedbackTagSnapshot{
		voteKey:     sig,
		multipliers: multipliers,
		expiresAt:   now.Add(5 * time.Minute),
	})
	return multipliers, nil
}

// chooseStratified samples artist, artwork and page separately. Work multipliers
// appear in the artist's weighted mean and in the conditional work lottery;
// these factors cancel, so a multiplier affects the final probability once.
func (s *Store) chooseStratified(ctx context.Context, tx *sql.Tx, rules domain.SelectionRules, where string, args []any, artistID int64, accountID string, recentIDs []int64) (selectionPage, error) {
	works, ok, err := s.snapshotEligibleWorks(ctx, tx, rules, where, args, artistID, accountID, recentIDs)
	if err != nil {
		return selectionPage{}, err
	}
	if !ok {
		rows, err := tx.QueryContext(ctx, `SELECT a.id,a.artist_id,p.page_index,a.created_at,a.bookmarks,a.views FROM artists ar JOIN artworks a ON a.artist_id=ar.id JOIN image_pages p ON p.illust_id=a.id WHERE `+where, args...)
		if err != nil {
			return selectionPage{}, err
		}
		works = map[int64]*stratifiedWork{}
		for rows.Next() {
			var id, artist int64
			var page int
			var created int64
			var bookmarks, views sql.NullInt64
			if err = rows.Scan(&id, &artist, &page, &created, &bookmarks, &views); err != nil {
				rows.Close()
				return selectionPage{}, err
			}
			w := works[id]
			if w == nil {
				w = &stratifiedWork{id: id, artist: artist, created: created, bookmarks: bookmarks, views: views, multiplier: 1}
				works[w.id] = w
			}
			w.pages = append(w.pages, page)
		}
		if err = rows.Close(); err != nil {
			return selectionPage{}, err
		}
		if err = rows.Err(); err != nil {
			return selectionPage{}, err
		}

	}
	if len(works) == 0 {
		return selectionPage{}, nil
	}
	var rows *sql.Rows

	votes := map[int64]*tagVote{}
	artistVotes := map[int64][2]float64{}
	rows, err = tx.QueryContext(ctx, `SELECT f.value,at.tag_id FROM image_feedback f JOIN artworks a ON a.id=f.illust_id AND a.kind<>'manga' JOIN artwork_tags at ON at.illust_id=f.illust_id`)
	if err != nil {
		return selectionPage{}, err
	}
	for rows.Next() {
		var value string
		var tag int64
		if err = rows.Scan(&value, &tag); err != nil {
			rows.Close()
			return selectionPage{}, err
		}
		v := votes[tag]
		if v == nil {
			v = &tagVote{}
			votes[tag] = v
		}
		if value == "like" {
			v.likes++
		} else {
			v.dislikes++
		}
	}
	if err = rows.Close(); err != nil {
		return selectionPage{}, err
	}
	if err = rows.Err(); err != nil {
		return selectionPage{}, err
	}
	rows, err = tx.QueryContext(ctx, `SELECT a.artist_id,SUM(CASE f.value WHEN 'like' THEN 1 ELSE 0 END),SUM(CASE f.value WHEN 'dislike' THEN 1 ELSE 0 END) FROM image_feedback f JOIN artworks a ON a.id=f.illust_id WHERE a.kind<>'manga' GROUP BY a.artist_id`)
	if err != nil {
		return selectionPage{}, err
	}
	for rows.Next() {
		var id int64
		var pos, neg float64
		if err = rows.Scan(&id, &pos, &neg); err != nil {
			rows.Close()
			return selectionPage{}, err
		}
		artistVotes[id] = [2]float64{pos, neg}
	}
	if err = rows.Close(); err != nil {
		return selectionPage{}, err
	}
	if err = rows.Err(); err != nil {
		return selectionPage{}, err
	}
	var tagMultipliers map[int64]float64
	if len(votes) > 0 {
		tagMultipliers, err = s.feedbackMultipliersForSelection(ctx, tx, votes, len(works))
		if err != nil {
			return selectionPage{}, err
		}
	}
	now := time.Now()
	workExposure := map[int64]int64{}
	rows, err = tx.QueryContext(ctx, `SELECT illust_id,exposed_at FROM exposure_work WHERE exposed_at>=?`, now.Add(-30*24*time.Hour).UnixMilli())
	if err != nil {
		return selectionPage{}, err
	}
	for rows.Next() {
		var id, exposed int64
		if err = rows.Scan(&id, &exposed); err != nil {
			rows.Close()
			return selectionPage{}, err
		}
		workExposure[id] = exposed
	}
	if err = rows.Close(); err != nil {
		return selectionPage{}, err
	}
	if err = rows.Err(); err != nil {
		return selectionPage{}, err
	}
	artistExposure := map[int64]int64{}
	rows, err = tx.QueryContext(ctx, `SELECT artist_id,exposed_at FROM exposure_artist WHERE orientation=? AND exposed_at>=?`, normalizedOrientation(rules.Orientation), now.Add(-12*time.Hour).UnixMilli())
	if err != nil {
		return selectionPage{}, err
	}
	for rows.Next() {
		var id, exposed int64
		if err = rows.Scan(&id, &exposed); err != nil {
			rows.Close()
			return selectionPage{}, err
		}
		artistExposure[id] = exposed
	}
	if err = rows.Close(); err != nil {
		return selectionPage{}, err
	}
	if err = rows.Err(); err != nil {
		return selectionPage{}, err
	}
	var rates []float64
	if rules.Strategy == "popular" {
		for _, w := range works {
			if w.views.Valid && w.views.Int64 > 0 && w.bookmarks.Valid && w.bookmarks.Int64 >= 0 {
				rates = append(rates, float64(w.bookmarks.Int64)/float64(w.views.Int64))
			}
		}
	}
	sort.Float64s(rates)
	median := 0.0
	if len(rates) > 0 {
		median = rates[len(rates)/2]
		if len(rates)%2 == 0 {
			median = (median + rates[len(rates)/2-1]) / 2
		}
	}
	for _, w := range works {
		if m := tagMultipliers[w.id]; m > 0 {
			w.multiplier = m
		}
		if rules.Strategy == "popular" && median > 0 && w.views.Valid && w.views.Int64 > 0 && w.bookmarks.Valid && w.bookmarks.Int64 >= 0 {
			rate := (float64(w.bookmarks.Int64) + median*1000) / (float64(w.views.Int64) + 1000)
			w.multiplier *= math.Max(.5, math.Min(2, rate/median))
		}
		w.multiplier *= cooldownFactor(now, workExposure[w.id], 24*time.Hour, 7*24*time.Hour, .25, .40)
	}
	// Recent additions receive a share proportional to the number of eligible
	// works, while an empty pool always returns its share to the full catalog.
	all := make([]*stratifiedWork, 0, len(works))
	recent := make([]*stratifiedWork, 0)
	unexposed := make([]*stratifiedWork, 0)
	cutoff := now.Add(-30 * 24 * time.Hour).UnixMilli()
	for _, w := range works {
		all = append(all, w)
		if workExposure[w.id] < cutoff {
			unexposed = append(unexposed, w)
		}
		if w.created >= cutoff {
			recent = append(recent, w)
		}
	}
	pool := all
	draw := rand.Float64()
	recentShare := .1 * math.Min(1, float64(len(recent))/300)
	if len(recent) > 0 && draw < recentShare {
		pool = recent
	} else if len(unexposed) > 0 && draw < recentShare+.05 {
		pool = unexposed
	}
	artistCooling := map[int64]float64{}
	for id, exposed := range artistExposure {
		artistCooling[id] = cooldownFactor(now, exposed, 3*time.Hour, 12*time.Hour, .6, .8)
	}
	// Fetch full page data only after selection and recheck live eligibility.
	for len(pool) > 0 {
		picked := stratifiedLottery(pool, artistVotes, artistCooling)
		pointArgs := append(append([]any(nil), args...), picked.page.IllustID, picked.page.PageIndex)
		rows, err := querySelectionRows(ctx, tx, selectionPageQuery(appendAnd(where, "p.illust_id=? AND p.page_index=?"), ""), pointArgs)
		if err != nil {
			return selectionPage{}, err
		}
		if len(rows) > 0 && domain.ValidImageURL(rows[0].page.OriginalURL) {
			return rows[0], nil
		}
		work := works[picked.page.IllustID]
		// Copy-on-write so shared read-only snapshot slices are never mutated.
		nextPages := make([]int, 0, len(work.pages)-1)
		for _, page := range work.pages {
			if page != picked.page.PageIndex {
				nextPages = append(nextPages, page)
			}
		}
		work.pages = nextPages
		if len(work.pages) == 0 {
			for i, w := range pool {
				if w == work {
					pool = append(pool[:i], pool[i+1:]...)
					break
				}
			}
		}
	}
	return selectionPage{}, nil
}

func stratifiedLottery(pool []*stratifiedWork, votes map[int64][2]float64, cooling map[int64]float64) selectionPage {
	artists := map[int64]*stratifiedArtist{}
	for _, w := range pool {
		a := artists[w.artist]
		if a == nil {
			a = &stratifiedArtist{id: w.artist}
			artists[w.artist] = a
		}
		a.works = append(a.works, w)
	}
	list := make([]*stratifiedArtist, 0, len(artists))
	weights := make([]float64, 0, len(artists))
	for _, a := range artists {
		var sumP, sumPM float64
		for _, w := range a.works {
			p := math.Pow(float64(len(w.pages)), .2)
			sumP += p
			sumPM += p * w.multiplier
		}
		v := votes[a.id]
		artistFeedback := math.Exp(.2 * (v[0] - v[1]) / (v[0] + v[1] + 30))
		factor := cooling[a.id]
		if factor == 0 {
			factor = 1
		}
		a.weight = math.Sqrt(float64(len(a.works))) * artistFeedback * factor * sumPM / sumP
		list = append(list, a)
		weights = append(weights, a.weight)
	}
	if len(list) == 0 {
		return selectionPage{}
	}
	a := list[weightedIndex(weights)]
	weights = weights[:0]
	for _, w := range a.works {
		weights = append(weights, math.Pow(float64(len(w.pages)), .2)*w.multiplier)
	}
	w := a.works[weightedIndex(weights)]
	return selectionPage{page: domain.SelectedPage{IllustID: w.id, ArtistID: w.artist, PageIndex: w.pages[rand.IntN(len(w.pages))]}}
}
func weightedIndex(weights []float64) int {
	var total float64
	for _, w := range weights {
		total += w
	}
	draw := rand.Float64() * total
	for i, w := range weights {
		draw -= w
		if draw < 0 {
			return i
		}
	}
	return len(weights) - 1
}

// cooldownFactor linearly interpolates the specified anchor points and treats
// missing exposure as fully recovered.
func cooldownFactor(now time.Time, exposed int64, middle, end time.Duration, startFactor, middleFactor float64) float64 {
	if exposed <= 0 {
		return 1
	}
	elapsed := now.Sub(time.UnixMilli(exposed))
	if elapsed <= 0 {
		return startFactor
	}
	if elapsed < middle {
		return startFactor + (middleFactor-startFactor)*float64(elapsed)/float64(middle)
	}
	if elapsed < end {
		return middleFactor + (1-middleFactor)*float64(elapsed-middle)/float64(end-middle)
	}
	return 1
}

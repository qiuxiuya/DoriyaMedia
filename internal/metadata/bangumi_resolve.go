package metadata

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"regexp"
	"strconv"
	"strings"
	"time"

	"doriyamedia/internal/models"
)

// ErrEpisodeNotFound reports that a subject (or its sequel chain) exists but
// has no chapter for the requested season/episode. It is distinct from a
// transport error: retrying cannot fix a wrong mapping.
var ErrEpisodeNotFound = errors.New("Bangumi 未找到对应章节")

// Season-aware Bangumi matching and episode resolution.
//
// A media library separates a show's seasons into season items, while Bangumi
// may list each season as its own subject, or may keep a long-running series in
// one subject whose chapters carry a per-season ep number plus a global sort.
// Picking the show's Bangumi subject and then looking up the episode number in
// it silently marks season 2 as season 1's episode 5. The helpers here:
//   - recognise a season number written in a title (第二季, Season 2, II, …),
//   - penalise candidates that declare a different season and prefer the one
//     that declares the season being scraped,
//   - walk the sequel relation chain when a season has no subject of its own,
//   - fall back to ep-field reset segments for one-subject multi-season entries.

var (
	reSeasonCNNum = regexp.MustCompile(`第\s*([0-9０-９]+|[一二三四五六七八九十]+)\s*[季期部]`)
	reSeasonEN    = regexp.MustCompile(`(?i)\bseason\s*(\d{1,2})\b`)
	reSeasonOrd   = regexp.MustCompile(`(?i)\b(\d{1,2})(?:st|nd|rd|th)\s+season\b`)
	reTrailingNum = regexp.MustCompile(`^(.+?[^\d])\s*(\d{1,2})$`)
)

var cnSeasonDigits = map[string]int{
	"零": 0, "〇": 0, "一": 1, "二": 2, "三": 3, "四": 4,
	"五": 5, "六": 6, "七": 7, "八": 8, "九": 9, "十": 10,
}

// parseCNSeason converts 一..九十九 to a number.
func parseCNSeason(s string) int {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0
	}
	if n, err := strconv.Atoi(s); err == nil {
		return n
	}
	if strings.Contains(s, "十") {
		parts := strings.SplitN(s, "十", 2)
		tens := 1
		if parts[0] != "" {
			tens = cnSeasonDigits[parts[0]]
		}
		ones := 0
		if parts[1] != "" {
			ones = cnSeasonDigits[parts[1]]
		}
		if tens > 0 {
			return tens*10 + ones
		}
		return 0
	}
	return cnSeasonDigits[s]
}

func cnNumeral(season int) string {
	digits := []string{"零", "一", "二", "三", "四", "五", "六", "七", "八", "九"}
	if season <= 0 || season > 99 {
		return strconv.Itoa(season)
	}
	if season < 10 {
		return digits[season]
	}
	tens, ones := season/10, season%10
	if ones == 0 {
		return digits[tens] + "十"
	}
	return digits[tens] + "十" + digits[ones]
}

var asciiRomanSeasons = map[string]int{
	"II": 2, "III": 3, "IV": 4, "V": 5, "VI": 6, "VII": 7, "VIII": 8, "IX": 9, "X": 10,
}

// Ordered longest first: "IV" must not be read as "V".
var asciiRomanOrder = []string{"VIII", "VII", "III", "VI", "IV", "II", "IX", "X", "V"}

var cjkRomanSeasons = map[rune]int{
	'Ⅰ': 1, 'Ⅱ': 2, 'Ⅲ': 3, 'Ⅳ': 4, 'Ⅴ': 5, 'Ⅵ': 6,
	'Ⅶ': 7, 'Ⅷ': 8, 'Ⅸ': 9, 'Ⅹ': 10, 'Ⅺ': 11, 'Ⅻ': 12,
}

// trailingRomanSeason reads a Roman season marker at the end of a title. The
// marker must not be glued to Latin letters (so "AIV" is not season 4).
func trailingRomanSeason(title string) (int, bool) {
	s := strings.TrimSpace(title)
	if s == "" {
		return 0, false
	}
	runes := []rune(s)
	if n, ok := cjkRomanSeasons[runes[len(runes)-1]]; ok {
		return n, true
	}
	upper := strings.ToUpper(s)
	for _, suffix := range asciiRomanOrder {
		if !strings.HasSuffix(upper, suffix) {
			continue
		}
		if len(upper) == len(suffix) {
			return 0, false
		}
		prev := rune(upper[len(upper)-len(suffix)-1])
		// A Roman numeral is a separate token: allow whitespace, punctuation,
		// or a CJK character before it, but not another Latin letter.
		if (prev >= 'A' && prev <= 'Z') || (prev >= '0' && prev <= '9') {
			return 0, false
		}
		return asciiRomanSeasons[suffix], true
	}
	return 0, false
}

// isPartLikeTitle reports a title whose trailing number names a part/cour
// ("Part.2", "后篇") rather than a new season.
func isPartLikeTitle(title string) bool {
	low := strings.ToLower(title)
	return strings.Contains(low, "part") || strings.Contains(title, "部分") ||
		strings.Contains(title, "前篇") || strings.Contains(title, "后篇") ||
		strings.Contains(title, "前編") || strings.Contains(title, "後編")
}

// explicitSeasonFromTitle returns the season a title explicitly declares.
func explicitSeasonFromTitle(title string) (int, bool) {
	title = strings.TrimSpace(title)
	if title == "" {
		return 0, false
	}
	for _, re := range []*regexp.Regexp{reSeasonCNNum, reSeasonEN, reSeasonOrd} {
		if m := re.FindStringSubmatch(title); m != nil {
			if n := parseCNSeason(m[1]); n >= 1 && n <= 99 {
				return n, true
			}
		}
	}
	if n, ok := trailingRomanSeason(title); ok {
		return n, true
	}
	// A bare trailing number is a common sequel spelling ("xxx2", "xxx 2").
	// Requiring a body with a non-digit end and a 2..12 range keeps release
	// identifiers like "0083" and titles that are only a number ("86") out.
	if !isPartLikeTitle(title) {
		if m := reTrailingNum.FindStringSubmatch(title); m != nil {
			if n, err := strconv.Atoi(m[2]); err == nil && n >= 2 && n <= 12 {
				if strings.TrimSpace(m[1]) != "" {
					return n, true
				}
			}
		}
	}
	return 0, false
}

// stripSeasonSuffix removes an explicit season marker from a candidate title,
// leaving the base work title for similarity comparison against the query.
func stripSeasonSuffix(title string) string {
	out := reSeasonCNNum.ReplaceAllString(title, " ")
	out = reSeasonEN.ReplaceAllString(out, " ")
	out = reSeasonOrd.ReplaceAllString(out, " ")
	trimmed := strings.TrimSpace(out)
	// Remove a trailing Roman marker.
	if n, ok := trailingRomanSeason(trimmed); ok && n > 0 {
		rs := []rune(trimmed)
		if _, cjk := cjkRomanSeasons[rs[len(rs)-1]]; cjk {
			trimmed = strings.TrimSpace(string(rs[:len(rs)-1]))
		} else {
			upper := strings.ToUpper(trimmed)
			for _, suffix := range asciiRomanOrder {
				if strings.HasSuffix(upper, suffix) && len(upper) > len(suffix) {
					trimmed = strings.TrimSpace(string(rs[:len(rs)-len(suffix)]))
					break
				}
			}
		}
	}
	// Remove a trailing bare sequel number (2..12) when a body remains.
	if !isPartLikeTitle(trimmed) {
		if m := reTrailingNum.FindStringSubmatch(trimmed); m != nil {
			if n, err := strconv.Atoi(m[2]); err == nil && n >= 2 && n <= 12 {
				trimmed = strings.TrimSpace(m[1])
			}
		}
	}
	return trimmed
}

// declaredSeasons lists the seasons a subject's titles explicitly name. Both
// the original and the Chinese title are consulted; duplicates collapse.
func declaredSeasons(name, nameCN string) []int {
	var declared []int
	if n, ok := explicitSeasonFromTitle(name); ok {
		declared = append(declared, n)
	}
	if n, ok := explicitSeasonFromTitle(nameCN); ok {
		dup := false
		for _, d := range declared {
			if d == n {
				dup = true
			}
		}
		if !dup {
			declared = append(declared, n)
		}
	}
	return declared
}

// candidateSeasonAdjustment returns the score adjustment for a candidate and
// whether it may be used at all for the requested season. A candidate that
// explicitly declares another season is rejected rather than merely penalised:
// season 1 and season 2 have nearly identical titles and otherwise tie.
func candidateSeasonAdjustment(name, nameCN string, target int) (int, bool) {
	declared := declaredSeasons(name, nameCN)
	if len(declared) > 0 {
		for _, d := range declared {
			if d == target {
				return 45, true
			}
		}
		return 0, false
	}
	if target <= 1 {
		return 0, true
	}
	// For a later season, a candidate that does not declare that season is
	// likely the base entry (or a single subject that spans seasons). Leaving
	// it out lets the sync layer use the show subject's own season handling
	// instead of pinning a season item to the wrong subject.
	return 0, false
}

// prefixClose reports whether two normalized titles share enough of a leading
// run. Bangumi sequels usually add a suffix or replacement subtitle instead of
// declaring a season ("CLANNAD 〜AFTER STORY〜", "五等分の花嫁∬"), so a candidate
// can start with the query (or vice versa) and still be the right entry when
// the premiere date confirms it.
func prefixClose(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	ra, rb := []rune(a), []rune(b)
	shorter, longer := ra, rb
	if len(shorter) > len(longer) {
		shorter, longer = longer, shorter
	}
	if len(shorter) < 2 {
		return false
	}
	n := 0
	for n < len(shorter) && shorter[n] == longer[n] {
		n++
	}
	if n == len(shorter) {
		return true
	}
	return n >= 4 && float64(n) >= 0.6*float64(len(longer))
}

// parseSeasonDate parses a Bangumi/TMDB YYYY-MM-DD date. Partial dates fail
// and let callers fall back to the year stored beside them.
func parseSeasonDate(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	if len(s) < 10 {
		return time.Time{}, false
	}
	t, err := time.Parse("2006-01-02", s[:10])
	if err != nil {
		return time.Time{}, false
	}
	return t, true
}

// candidateDateBonus compares a candidate's Bangumi air date with the premiere
// reference (TMDB's season air date, or its year as a fallback). strong reports
// a match close enough to identify a season whose title does not declare one;
// a distant same-year OVA/PV is deliberately not strong.
func candidateDateBonus(airDate string, refYear int, r BgmSubject) (bonus int, strong bool) {
	ref, rok := parseSeasonDate(airDate)
	cand, cok := parseSeasonDate(r.EndDate)
	if rok && cok {
		diff := int(ref.Sub(cand).Hours() / 24)
		if diff < 0 {
			diff = -diff
		}
		switch {
		case diff <= 45:
			return 45, true
		case diff <= 180:
			return 30, true
		case ref.Year() == cand.Year():
			return 20, true
		case diff <= 400:
			return 5, false
		}
		return 0, false
	}
	if rok && r.Year > 0 {
		if r.Year == ref.Year() {
			return 30, true
		}
		return 0, false
	}
	if refYear > 0 && r.Year == refYear {
		return 30, true
	}
	return 0, false
}

// isPromoSubject filters PV/CM/misc entries that Bangumi also classifies as
// anime. They match a franchise title and even a season keyword, but must not
// become a season's subject.
func isPromoSubject(r BgmSubject) bool {
	p := strings.TrimSpace(r.Platform)
	if p == "PV" || p == "CM" || p == "其他" {
		return true
	}
	t := strings.ToLower(r.Name + " " + r.NameCN)
	for _, kw := range []string{" pv", " cm", "pv「", "预告", "先导", "ティザー", "teaser", "trailer"} {
		if strings.Contains(t, kw) {
			return true
		}
	}
	return false
}

// pickBGMSeason is pickBGM with season awareness. The base title (season
// marker stripped) must still resemble the query, so a season 2 hit cannot win
// just because its suffix matches.
func pickBGMSeason(query string, year, season int, results []BgmSubject) int {
	return pickBGMSeasonDated(query, year, "", season, results)
}

// pickBGMSeasonDated is pickBGMSeason with a premiere date reference. Bangumi
// sequel entries often carry no season number at all, so a candidate whose
// air date matches the reference may be accepted without an explicit season
// declaration; a candidate declaring a different season is still rejected.
func pickBGMSeasonDated(query string, year int, airDate string, season int, results []BgmSubject) int {
	nq := normTitle(query)
	best, bestScore := -1, 0
	for i, r := range results {
		if r.Type != 0 && r.Type != BgmTypeAnime && r.Type != BgmTypeReal {
			continue
		}
		if isPromoSubject(r) {
			continue
		}
		baseCN := normTitle(stripSeasonSuffix(r.NameCN))
		baseOrig := normTitle(stripSeasonSuffix(r.Name))
		baseScore := 20
		switch {
		case baseCN != "" && baseCN == nq, baseOrig != "" && baseOrig == nq:
			baseScore = 100
		case nearMatch(baseCN, nq), nearMatch(baseOrig, nq),
			titleClose(baseCN, nq), titleClose(baseOrig, nq):
			baseScore = 60
		case prefixClose(baseCN, nq), prefixClose(baseOrig, nq):
			baseScore = 55
		}
		if baseScore < 55 {
			continue
		}
		declared := declaredSeasons(r.Name, r.NameCN)
		adj := 0
		if len(declared) > 0 {
			matched := false
			for _, d := range declared {
				if d == season {
					matched = true
					break
				}
			}
			if !matched {
				continue
			}
			adj = 45
		}
		bonus, strong := candidateDateBonus(airDate, year, r)
		if len(declared) == 0 && season > 1 && !strong {
			continue
		}
		switch strings.TrimSpace(r.Platform) {
		case "TV":
			bonus += 5
		case "OVA", "OAD", "剧场版":
			bonus -= 10
		}
		score := baseScore + adj + bonus
		if score < 60 {
			continue
		}
		if score > bestScore {
			best, bestScore = i, score
		}
	}
	return best
}

// searchBGMForSeason finds the Bangumi entry for one season of a show. Queries
// that name the season are tried first because the search engine ranks the
// base entry first for a bare title.
func (m *Manager) searchBGMForSeason(ctx context.Context, query string, year, season int) (*BgmSubject, error) {
	return m.searchBGMForSeasonDated(ctx, query, year, "", season)
}

// searchBGMForSeasonDated is searchBGMForSeason with a premiere reference used
// to disambiguate sequel entries whose Bangumi titles do not declare a season.
func (m *Manager) searchBGMForSeasonDated(ctx context.Context, query string, year int, airDate string, season int) (*BgmSubject, error) {
	q := strings.TrimSpace(query)
	if q == "" || len([]rune(q)) < 2 {
		return nil, nil
	}
	b := m.bgm()
	if !b.Enabled() {
		return nil, nil
	}
	spellings := searchSpellings(q)
	var queries []string
	seen := map[string]bool{}
	addQuery := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" || seen[s] {
			return
		}
		seen[s] = true
		queries = append(queries, s)
	}
	if season > 1 {
		cn := cnNumeral(season)
		for _, sp := range spellings {
			addQuery(fmt.Sprintf("%s 第%s季", sp, cn))
		}
		for _, sp := range spellings {
			addQuery(fmt.Sprintf("%s Season %d", sp, season))
		}
	}
	for _, sp := range spellings {
		addQuery(sp)
	}
	for _, keyword := range queries {
		throttle("bgm")
		results, err := b.SearchN(ctx, keyword, BgmTypeAnime, 15)
		if err != nil {
			return nil, err
		}
		if sub := m.bgmSubjectForSeason(ctx, b, q, year, airDate, season, results); sub != nil {
			m.logApproxBGM(q, sub)
			return sub, nil
		}
	}
	// One-character variant fallback, same rationale as searchBGM: release
	// names often carry a wrong/extra character.
	tried := map[string]bool{}
	for _, sp := range spellings {
		for _, variant := range bgmQueryVariants(sp) {
			if tried[variant] {
				continue
			}
			tried[variant] = true
			throttle("bgm")
			hits, err := b.SearchN(ctx, variant, BgmTypeAnime, 15)
			if err != nil {
				return nil, err
			}
			if sub := m.bgmSubjectForSeason(ctx, b, q, year, airDate, season, hits); sub != nil {
				m.logApproxBGM(q, sub)
				return sub, nil
			}
		}
	}
	return nil, nil
}

func (m *Manager) bgmSubjectForSeason(ctx context.Context, b *BangumiClient, query string, year int, airDate string, season int, results []BgmSubject) *BgmSubject {
	best := pickBGMSeasonDated(query, year, airDate, season, results)
	if best < 0 {
		return nil
	}
	throttle("bgm")
	if d, err := b.Subject(ctx, results[best].ID); err == nil && d != nil {
		return d
	}
	return &results[best]
}

// bgmIDFillAllowed reports whether the pass should record a Bangumi subject id
// after another provider won: either bgm is one of the scrape sources, or the
// library's FillBGMID switch asks for the id alone.
func bgmIDFillAllowed(lib *models.Library) bool {
	return lib != nil && (providerEnabled(lib, "bgm") || lib.FillBGMID)
}

// searchBGMBest resolves a title against Bangumi, retrying with the original
// title when the localized one found nothing. TMDB writes its zh-CN title into
// Name and keeps original_name in OriginalTitle; Bangumi indexes the original
// title too, so the fallback recovers titles whose Chinese names differ.
func (m *Manager) searchBGMBest(ctx context.Context, name, original string, year, season int) (*BgmSubject, error) {
	return m.searchBGMBestDated(ctx, name, original, year, "", season)
}

// searchBGMBestDated is searchBGMBest with a premiere date reference used when
// matching a season entry.
func (m *Manager) searchBGMBestDated(ctx context.Context, name, original string, year int, airDate string, season int) (*BgmSubject, error) {
	name, original = strings.TrimSpace(name), strings.TrimSpace(original)
	var (
		sub *BgmSubject
		err error
	)
	if name != "" {
		if season > 0 {
			sub, err = m.searchBGMForSeasonDated(ctx, name, year, airDate, season)
		} else {
			sub, err = m.searchBGM(ctx, name, year)
		}
	}
	if err != nil || sub != nil {
		return sub, err
	}
	if original != "" && !strings.EqualFold(original, name) {
		if season > 0 {
			return m.searchBGMForSeasonDated(ctx, original, year, airDate, season)
		}
		return m.searchBGM(ctx, original, year)
	}
	return nil, nil
}

// fillShowBGMIDIfEnabled records a show's Bangumi subject when another provider
// (nfo / TMDB) won the metadata pass but the library asks for Bangumi too.
// Progress sync keys on bgm_id, so leaving it empty because NFO won would make
// the library unsyncable. Only the id is stored; the winning provider's title
// and artwork are preserved. FillBGMID enables the same id-only fill for a
// library that does not scrape from Bangumi.
func (m *Manager) fillShowBGMIDIfEnabled(ctx context.Context, lib *models.Library, show *models.Item) {
	if show == nil || show.BGMID > 0 || !bgmIDFillAllowed(lib) || !m.bgm().Enabled() {
		return
	}
	sub, err := m.searchBGMBest(ctx, show.Name, show.OriginalTitle, show.Year, 1)
	if err != nil || sub == nil {
		return
	}
	show.BGMID = sub.ID
	if err := m.Store.SetItemBGMID(show.ID, sub.ID); err != nil {
		log.Printf("metadata: 保存剧集 %d 的 Bangumi 条目失败: %v", show.ID, err)
	}
}

// fillMovieBGMIDIfEnabled is fillShowBGMIDIfEnabled for films.
func (m *Manager) fillMovieBGMIDIfEnabled(ctx context.Context, lib *models.Library, it *models.Item) {
	if it == nil || it.BGMID > 0 || !bgmIDFillAllowed(lib) || !m.bgm().Enabled() {
		return
	}
	sub, err := m.searchBGMBest(ctx, it.Name, it.OriginalTitle, it.Year, 0)
	if err != nil || sub == nil {
		return
	}
	it.BGMID = sub.ID
	if err := m.Store.SetItemBGMID(it.ID, sub.ID); err != nil {
		log.Printf("metadata: 保存电影 %d 的 Bangumi 条目失败: %v", it.ID, err)
	}
}

// ensureSeasonBGM identifies a season item's own Bangumi subject when the
// season is separate from season 1. Season 1 keeps using the show's subject.
// When the library does not scrape from Bangumi, FillBGMID still records just
// the id so progress sync can resolve the season; no metadata is overwritten.
func (m *Manager) ensureSeasonBGM(ctx context.Context, lib *models.Library, show, season *models.Item) {
	if show == nil || season == nil || season.BGMID > 0 || show.BGMID <= 0 {
		return
	}
	if season.Season <= 1 || season.Season > 90 {
		return
	}
	if !bgmIDFillAllowed(lib) || !m.bgm().Enabled() {
		return
	}
	airDate, refYear := m.seasonMatchReference(ctx, show, season)
	sub, err := m.searchBGMBestDated(ctx, show.Name, show.OriginalTitle, refYear, airDate, season.Season)
	if err != nil {
		return
	}
	if sub == nil {
		return
	}
	if !providerEnabled(lib, "bgm") {
		if err := m.Store.SetItemBGMID(season.ID, sub.ID); err != nil {
			log.Printf("metadata: 保存季度 %d 的 Bangumi 条目失败: %v", season.ID, err)
			return
		}
		season.BGMID = sub.ID
		logApproxSeason(show, season, sub)
		return
	}
	season.BGMID = sub.ID
	if season.Overview == "" {
		season.Overview = sub.Overview
	}
	if season.Rating == 0 {
		season.Rating = sub.Rating
	}
	if len(sub.Genres) > 0 && season.Genres == "" {
		raw, _ := json.Marshal(sub.Genres)
		season.Genres = string(raw)
	}
	if sub.PosterURL != "" && season.PosterPath == "" {
		if name := m.saveBGMImage(ctx, season.ID, "poster", sub.PosterURL); name != "" {
			season.PosterPath = name
		}
	}
	_ = m.Store.UpdateItemMeta(season)
	logApproxSeason(show, season, sub)
}

func logApproxSeason(show, season *models.Item, sub *BgmSubject) {
	if show == nil || season == nil || sub == nil {
		return
	}
	log.Printf("Bangumi 季度识别: %q S%d → #%d《%s》", show.Name, season.Season, sub.ID, preferCN(sub.NameCN, sub.Name))
}

// ResolveBangumiSeasonSubject walks the Sequel chain from subjectID to the
// subject that owns a later local season. A season bound to its own BGM id
// does not need this; it is for shows that inherit the show's subject and let
// progress sync resolve later seasons through sequel relations.
func (m *Manager) ResolveBangumiSeasonSubject(ctx context.Context, subjectID, seasonNumber int) (int, error) {
	if subjectID <= 0 || seasonNumber <= 1 {
		return subjectID, nil
	}
	current := subjectID
	for hop := 1; hop < seasonNumber; hop++ {
		next, ok, err := m.nextSequelSubject(ctx, current)
		if err != nil {
			return 0, err
		}
		if !ok || next <= 0 || next == current {
			return current, nil
		}
		current = next
	}
	return current, nil
}

// ResolveBangumiEpisode maps a local (season, episode) to the actual Bangumi
// subject and chapter. seasonHops is how many sequel edges separate the given
// subject from the target season (0 when subject is already that season).
//
// Resolution order:
//  1. If seasonHops > 0, walk Sequel relations to the target season subject.
//  2. Look for the episode there by ep (falling back to sort), then across
//     split-cour 续集 parts when the local season numbers both parts as one
//     continuous run ("Part 1" / "Part 2" are separate Bangumi subjects).
//  3. Otherwise try the original subject. For a single entry spanning several
//     seasons, split its chapters where ep resets to 1 and use the matching
//     segment, so season 2's episode 5 no longer lands on season 1's episode 5.
func (m *Manager) ResolveBangumiEpisode(ctx context.Context, subjectID, seasonHops, episode int) (int, int, error) {
	if subjectID <= 0 || episode <= 0 {
		return 0, 0, fmt.Errorf("Bangumi 条目或集数无效")
	}
	targetSeason := seasonHops + 1
	if targetSeason < 1 {
		targetSeason = 1
	}
	current := subjectID
	walked := 0
	if seasonHops > 0 {
		for walked < seasonHops {
			next, ok, err := m.nextSequelSubject(ctx, current)
			if err != nil {
				return 0, 0, err
			}
			if !ok || next <= 0 || next == current {
				break
			}
			current = next
			walked++
		}
	}
	if walked == seasonHops && current > 0 {
		id, err := m.findEpisodeFresh(ctx, current, episode, 1)
		if err != nil {
			return 0, 0, err
		}
		if id > 0 {
			return current, id, nil
		}
		if partSubject, partEpisode, ok, err := m.partTarget(ctx, current, episode); err != nil {
			return 0, 0, err
		} else if ok && (partSubject != current || partEpisode != episode) {
			if id, err := m.findEpisodeFresh(ctx, partSubject, partEpisode, 1); err != nil {
				return 0, 0, err
			} else if id > 0 {
				return partSubject, id, nil
			}
		}
		if current == subjectID && targetSeason == 1 {
			return 0, 0, fmt.Errorf("%w: 条目 #%d 中找不到第 %d 集", ErrEpisodeNotFound, subjectID, episode)
		}
	}
	// Fallback: the original subject may itself hold every season.
	id, err := m.findEpisodeFresh(ctx, subjectID, episode, targetSeason)
	if err != nil {
		return 0, 0, err
	}
	if id > 0 {
		return subjectID, id, nil
	}
	return 0, 0, fmt.Errorf("%w: 条目 #%d 中找不到第 %d 季第 %d 集", ErrEpisodeNotFound, subjectID, targetSeason, episode)
}

// partTarget maps a whole-season episode number onto the split-cour Part that
// owns it. Bangumi often stores Part 1 / Part 2 as separate subjects joined by
// 续集, while TMDB numbers one season continuously. It returns the subject and
// the episode's 1-based number inside that part.
func (m *Manager) partTarget(ctx context.Context, startSubject, episode int) (subjectID, localEpisode int, ok bool, err error) {
	current := startSubject
	remaining := episode
	seen := map[int]bool{}
	for part := 0; part < 8 && current > 0; part++ {
		if seen[current] {
			return 0, 0, false, nil
		}
		seen[current] = true
		eps, err := m.BangumiEpisodes(ctx, current)
		if err != nil {
			return 0, 0, false, err
		}
		count := len(eps)
		if count <= 0 {
			return 0, 0, false, nil
		}
		if remaining <= count {
			return current, remaining, true, nil
		}
		next, nextOK, err := m.nextSequelSubject(ctx, current)
		if err != nil {
			return 0, 0, false, err
		}
		if !nextOK || next <= 0 {
			return 0, 0, false, nil
		}
		remaining -= count
		current = next
	}
	return 0, 0, false, nil
}

// findEpisodeFresh looks in the per-run cache first and, on a miss, refreshes
// the chapter list once. An airing show gains episodes after the first scan;
// treating the cached list as final would leave every newly aired episode
// permanently unresolved.
func (m *Manager) findEpisodeFresh(ctx context.Context, subjectID, episode, targetSeason int) (int, error) {
	eps, err := m.BangumiEpisodes(ctx, subjectID)
	if err != nil {
		return 0, err
	}
	if id := findEpisodeInSubject(eps, episode, targetSeason); id > 0 {
		return id, nil
	}
	fresh, err := m.RefreshBangumiEpisodes(ctx, subjectID)
	if err != nil {
		return 0, err
	}
	return findEpisodeInSubject(fresh, episode, targetSeason), nil
}

// nextSequelSubject follows one Sequel relation, preferring anime/real entries.
// A transport error is returned so the worker can retry instead of turning a
// network outage into a permanent "episode not found".
func (m *Manager) nextSequelSubject(ctx context.Context, subjectID int) (int, bool, error) {
	rels, err := m.bgmRelations(ctx, subjectID)
	if err != nil {
		return 0, false, err
	}
	for _, rel := range rels {
		if rel.Relation != "续集" {
			continue
		}
		if rel.Type == 0 || rel.Type == BgmTypeAnime || rel.Type == BgmTypeReal {
			return rel.ID, true, nil
		}
	}
	return 0, false, nil
}

func (m *Manager) bgmRelations(ctx context.Context, subjectID int) ([]bgmRelation, error) {
	m.bgmMu.Lock()
	if m.bgmRelCache == nil {
		m.bgmRelCache = map[int][]bgmRelation{}
	}
	if rels, ok := m.bgmRelCache[subjectID]; ok {
		m.bgmMu.Unlock()
		return rels, nil
	}
	m.bgmMu.Unlock()
	rels, err := m.bgm().Related(ctx, subjectID)
	if err != nil {
		return nil, err
	}
	m.bgmMu.Lock()
	if m.bgmRelCache == nil {
		m.bgmRelCache = map[int][]bgmRelation{}
	}
	m.bgmRelCache[subjectID] = rels
	m.bgmMu.Unlock()
	return rels, nil
}

// findEpisodeInSubject locates one episode among a subject's main chapters.
// targetSeason is 1-based. When ep resets at a season boundary, the subject is
// split into per-season segments. If no segment boundary can be detected, the
// episode is matched directly by ep (then sort).
func findEpisodeInSubject(eps []BgmEpisodeMeta, episode, targetSeason int) int {
	if episode <= 0 || len(eps) == 0 {
		return 0
	}
	if targetSeason < 1 {
		targetSeason = 1
	}
	// Build seasons by watching ep reset. Chapters come back ordered by sort.
	var segments [][]BgmEpisodeMeta
	var cur []BgmEpisodeMeta
	prevEp := 0
	for _, e := range eps {
		if e.Kind != 0 && e.Kind != 1 {
			continue
		}
		if e.Ep <= 0 {
			// No ep data; leave segmentation alone and rely on sort below.
			cur = append(cur, e)
			continue
		}
		if len(cur) > 0 && prevEp > 0 && e.Ep < prevEp {
			segments = append(segments, cur)
			cur = nil
		}
		cur = append(cur, e)
		prevEp = e.Ep
	}
	if len(cur) > 0 {
		segments = append(segments, cur)
	}
	if len(segments) >= targetSeason {
		seg := segments[targetSeason-1]
		for _, e := range seg {
			if e.Ep == episode {
				return e.ID
			}
		}
		// Some entries leave ep empty and only carry sort.
		for _, e := range seg {
			if e.Ep == 0 && e.Sort == episode {
				return e.ID
			}
		}
		return 0
	}
	// No segment for the requested season: only season 1 may fall back to the
	// original subject. Returning a match for season 2 from a one-season subject
	// is exactly the wrong-season mark this helper exists to prevent.
	if targetSeason > 1 {
		return 0
	}
	for _, e := range eps {
		if e.Ep == episode {
			return e.ID
		}
	}
	return findEpisodeBySort(eps, episode)
}

func findEpisodeBySort(eps []BgmEpisodeMeta, episode int) int {
	for _, e := range eps {
		if e.Sort == episode {
			return e.ID
		}
	}
	for _, e := range eps {
		if e.Number == episode {
			return e.ID
		}
	}
	return 0
}

// matchEpisodeMeta finds the chapter whose number is n. When preferEp is true
// (a season-specific Bangumi subject), ep is authoritative; otherwise sort is
// also accepted because a show-level subject may use either.
func matchEpisodeMeta(eps []BgmEpisodeMeta, n int, preferEp bool) *BgmEpisodeMeta {
	if n <= 0 {
		return nil
	}
	for i := range eps {
		if eps[i].Ep == n {
			return &eps[i]
		}
	}
	if !preferEp {
		for i := range eps {
			if eps[i].Sort == n || eps[i].Number == n {
				return &eps[i]
			}
		}
	} else {
		for i := range eps {
			if eps[i].Sort == n || eps[i].Number == n {
				return &eps[i]
			}
		}
	}
	return nil
}

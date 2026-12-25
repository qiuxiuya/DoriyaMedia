package metadata

import (
	"testing"
)

func TestExplicitSeasonFromTitle(t *testing.T) {
	cases := []struct {
		title string
		want  int
		ok    bool
	}{
		{"进击的巨人 第二季", 2, true},
		{"進撃の巨人 Season 2", 2, true},
		{"进击的巨人 2nd Season", 2, true},
		{"偶像大师 II", 2, true},
		{"笨蛋，测验，召唤兽2", 2, true},
		{"进击的巨人 The Final Season Part.2", 0, false},
		{"86", 0, false},
		{"机动战士高达0083", 0, false},
		{"鬼灭之刃", 0, false},
		{"第11季", 11, true},
	}
	for _, tc := range cases {
		got, ok := explicitSeasonFromTitle(tc.title)
		if ok != tc.ok || (ok && got != tc.want) {
			t.Errorf("explicitSeasonFromTitle(%q) = (%d,%v), want (%d,%v)", tc.title, got, ok, tc.want, tc.ok)
		}
	}
}

func TestStripSeasonSuffix(t *testing.T) {
	cases := map[string]string{
		"进击的巨人 第二季":              "进击的巨人",
		"進撃の巨人 Season 2":         "進撃の巨人",
		"偶像大师 II":                "偶像大师",
		"笨蛋，测验，召唤兽2":             "笨蛋，测验，召唤兽",
		"86":                     "86",
		"机动战士高达0083":             "机动战士高达0083",
		"进击的巨人 The Final Season": "进击的巨人 The Final Season",
	}
	for in, want := range cases {
		if got := stripSeasonSuffix(in); got != want {
			t.Errorf("stripSeasonSuffix(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestPickBGMSeason(t *testing.T) {
	results := []BgmSubject{
		{ID: 55770, Type: BgmTypeAnime, Name: "進撃の巨人", NameCN: "进击的巨人", Year: 2013, Platform: "TV"},
		{ID: 118335, Type: BgmTypeAnime, Name: "進撃の巨人 Season 2", NameCN: "进击的巨人 第二季", Year: 2017, Platform: "TV"},
		{ID: 228407, Type: BgmTypeAnime, Name: "劇場版 進撃の巨人 Season2～覚醒の咆哮～", NameCN: "剧场版 进击的巨人 Season2～觉醒的咆哮～", Year: 2018, Platform: "剧场版"},
	}
	if got := pickBGMSeason("进击的巨人", 2013, 1, results); got != 0 {
		t.Fatalf("season 1 picked %d, want 0", got)
	}
	if got := pickBGMSeason("进击的巨人", 2013, 2, results); got != 1 {
		t.Fatalf("season 2 picked %d, want 1", got)
	}
	if got := pickBGMSeason("进击的巨人", 0, 2, results); got != 1 {
		t.Fatalf("season 2 without year picked %d, want 1", got)
	}
	if got := pickBGMSeason("进击的巨人", 0, 3, results); got != -1 {
		t.Fatalf("season 3 picked %d, want -1", got)
	}
}

func TestFindEpisodeInSubjectSplitsByEpReset(t *testing.T) {
	eps := []BgmEpisodeMeta{
		{ID: 1, Ep: 1, Sort: 1, Number: 1},
		{ID: 2, Ep: 5, Sort: 5, Number: 5},
		{ID: 3, Ep: 12, Sort: 12, Number: 12},
		{ID: 4, Ep: 1, Sort: 13, Number: 1},
		{ID: 5, Ep: 5, Sort: 17, Number: 5},
		{ID: 6, Ep: 12, Sort: 24, Number: 12},
	}
	if got := findEpisodeInSubject(eps, 5, 1); got != 2 {
		t.Fatalf("S1E5 = %d, want 2", got)
	}
	if got := findEpisodeInSubject(eps, 5, 2); got != 5 {
		t.Fatalf("S2E5 = %d, want 5", got)
	}
	if got := findEpisodeInSubject(eps, 12, 2); got != 6 {
		t.Fatalf("S2E12 = %d, want 6", got)
	}
	if got := findEpisodeInSubject(eps, 5, 3); got != 0 {
		t.Fatalf("S3E5 = %d, want 0", got)
	}
}

func TestFindEpisodeInSubjectSingleSeasonFallbackToSort(t *testing.T) {
	eps := []BgmEpisodeMeta{
		{ID: 10, Ep: 0, Sort: 1, Number: 1},
		{ID: 20, Ep: 0, Sort: 2, Number: 2},
	}
	if got := findEpisodeInSubject(eps, 2, 1); got != 20 {
		t.Fatalf("sort fallback = %d, want 20", got)
	}
	// A second season cannot be matched against a subject that only has one
	// season's chapters; wrongly returning chapter 2 is the bug this guards.
	if got := findEpisodeInSubject(eps, 2, 2); got != 0 {
		t.Fatalf("wrong-season fallback = %d, want 0", got)
	}
}

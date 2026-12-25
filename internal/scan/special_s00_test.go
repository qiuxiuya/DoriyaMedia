package scan

import "testing"

func TestSpecialZeroSeasonIsSpecials(t *testing.T) {
	for _, name := range []string{"S00", "s00", "Season 0", "Season 00"} {
		disp, num, ok := SpecialSeasonDir(name)
		if !ok || disp != "特别篇" || num != 94 {
			t.Fatalf("SpecialSeasonDir(%q) = %q,%d,%v, want 特别篇,94,true", name, disp, num, ok)
		}
		if n, ok := ParseSeasonDir(name); ok {
			t.Fatalf("ParseSeasonDir(%q) = %d,true, want a refused zero season", name, n)
		}
	}
	if n, ok := ParseSeasonDir("S01"); !ok || n != 1 {
		t.Fatalf("ParseSeasonDir(S01) = %d,%v, want 1,true", n, ok)
	}
	// The bracketed [S0] keeps its own movie meaning.
	if _, season, label, movie := ParseShowDirName("[进击的巨人][S0]"); !movie || season != 0 || label != "" {
		t.Fatalf("[S0] parse = season %d label %q movie %v, want movie", season, label, movie)
	}
	if _, season, label, movie := ParseShowDirName("[进击的巨人][S00]"); movie || season != 94 || label != "特别篇" {
		t.Fatalf("[S00] parse = season %d label %q movie %v, want 94/特别篇", season, label, movie)
	}
}

func TestSpecialZeroSeasonFileNameAndPlan(t *testing.T) {
	p := ParseName("进击的巨人 S00E01.mkv")
	if p.Season != 94 || p.Episode != 1 {
		t.Fatalf("ParseName S00E01 = season %d episode %d, want 94/1", p.Season, p.Episode)
	}

	// The S00 directory names the special card.
	dir := "/剧/进击的巨人/S00"
	if got := showDirFor("/剧", dir); got != "/剧/进击的巨人" {
		t.Fatalf("showDirFor(S00) = %q, want /剧/进击的巨人", got)
	}
	if num, label, ok := seasonMetaFor("/剧/进击的巨人", dir+"/进击的巨人 S00E01.mkv"); !ok || num != 94 || label != "特别篇" {
		t.Fatalf("seasonMetaFor(S00) = %d,%q,%v, want 94,特别篇,true", num, label, ok)
	}
	if showDir, num, label := planShow(map[string]int{}, "/剧", dir, dir+"/进击的巨人 S00E01.mkv", 94); showDir != "/剧/进击的巨人" || num != 94 || label != "特别篇" {
		t.Fatalf("planShow(S00) = %q,%d,%q, want /剧/进击的巨人,94,特别篇", showDir, num, label)
	}

	// A file name that says S00E01 without an S00 folder is a special too.
	dir2 := "/剧/进击的巨人"
	if showDir, num, label := planShow(map[string]int{}, "/剧", dir2, dir2+"/进击的巨人 S00E01.mkv", 94); showDir != "/剧/进击的巨人" || num != 94 || label != "特别篇" {
		t.Fatalf("planShow(S00 filename) = %q,%d,%q, want /剧/进击的巨人,94,特别篇", showDir, num, label)
	}
}

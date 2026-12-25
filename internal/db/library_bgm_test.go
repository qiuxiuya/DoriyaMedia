package db

import (
	"path/filepath"
	"testing"

	"doriyamedia/internal/models"
)

func TestLibraryFillBGMIDRoundTrip(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "library.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.DB.Close()
	src := &models.Source{Name: "local", Type: "local", Config: `{"root":"/tmp"}`}
	if err := store.CreateSource(src); err != nil {
		t.Fatal(err)
	}
	lib := &models.Library{
		Name: "电影", Type: "movie", SourceID: src.ID, Path: "/",
		Providers: `["tmdb"]`, FillBGMID: true,
	}
	if err := store.CreateLibrary(lib); err != nil {
		t.Fatal(err)
	}
	got, err := store.LibraryByID(lib.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !got.FillBGMID {
		t.Fatal("CreateLibrary lost fill_bgm_id")
	}
	got.FillBGMID = false
	if err := store.UpdateLibrary(got); err != nil {
		t.Fatal(err)
	}
	got, _ = store.LibraryByID(lib.ID)
	if got.FillBGMID {
		t.Fatal("UpdateLibrary did not persist false fill_bgm_id")
	}
}

func TestLocalItemsByBGMIDsReturnsTypeForRouting(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "items.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.DB.Close()
	src := &models.Source{Name: "local", Type: "local", Config: `{"root":"/tmp"}`}
	if err := store.CreateSource(src); err != nil {
		t.Fatal(err)
	}
	lib := &models.Library{Name: "番剧", Type: "series", SourceID: src.ID, Path: "/", Providers: `["bgm"]`}
	if err := store.CreateLibrary(lib); err != nil {
		t.Fatal(err)
	}
	show := &models.Item{LibraryID: lib.ID, Type: "show", Name: "第一季", BGMID: 100}
	if err := store.InsertItem(show); err != nil {
		t.Fatal(err)
	}
	season := &models.Item{LibraryID: lib.ID, Type: "season", ParentID: &show.ID, Name: "第二季", Season: 2, BGMID: 200}
	if err := store.InsertItem(season); err != nil {
		t.Fatal(err)
	}
	movie := &models.Item{LibraryID: lib.ID, Type: "movie", Name: "剧场版", BGMID: 300}
	if err := store.InsertItem(movie); err != nil {
		t.Fatal(err)
	}
	refs, err := store.LocalItemsByBGMIDs([]int{100, 200, 300, 999})
	if err != nil {
		t.Fatal(err)
	}
	if refs[100].ID != show.ID || refs[100].Type != "show" {
		t.Fatalf("show ref = %+v", refs[100])
	}
	if refs[200].ID != season.ID || refs[200].Type != "season" {
		t.Fatalf("season ref = %+v, want season type for /season/ routing", refs[200])
	}
	if refs[300].ID != movie.ID || refs[300].Type != "movie" {
		t.Fatalf("movie ref = %+v", refs[300])
	}
	if _, ok := refs[999]; ok {
		t.Fatal("unknown bgm id must not resolve")
	}
}

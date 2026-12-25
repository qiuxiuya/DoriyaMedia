package metadata

import (
	"context"
	"fmt"
	"log"

	"doriyamedia/internal/models"
)

// BGMFillResult summarises one auto-fill pass over a library.
type BGMFillResult struct {
	Total  int `json:"total"`
	Filled int `json:"filled"`
	Failed int `json:"failed"`
}

// FillMissingBGMIDs tries to bind a Bangumi subject to every title in a library
// that has no BGMID yet, using the title and year already stored by TMDB/NFO.
// Only the id is written: the winning provider's title, artwork and overview
// stay untouched, so this is safe for libraries that do not scrape from Bangumi.
func (m *Manager) FillMissingBGMIDs(ctx context.Context, lib *models.Library) (BGMFillResult, error) {
	return m.FillMissingBGMIDsWithProgress(ctx, lib, nil)
}

// FillMissingBGMIDsWithProgress is FillMissingBGMIDs with a progress callback.
// progress is invoked once with (0, total) as soon as the missing list is known
// and again after each processed title, so a dialog can show live progress
// without polling the folder again.
func (m *Manager) FillMissingBGMIDsWithProgress(ctx context.Context, lib *models.Library, progress func(done, total int)) (BGMFillResult, error) {
	return m.fillBGMIDsWithProgress(ctx, lib, false, progress)
}

// RefillBGMIDsWithProgress re-runs matching over the titles that already have a
// Bangumi subject id, overwriting the id when a match is found. A title whose
// rematch fails keeps its current id, so a failed pass never erases a manual or
// earlier mapping.
func (m *Manager) RefillBGMIDsWithProgress(ctx context.Context, lib *models.Library, progress func(done, total int)) (BGMFillResult, error) {
	return m.fillBGMIDsWithProgress(ctx, lib, true, progress)
}

func (m *Manager) fillBGMIDsWithProgress(ctx context.Context, lib *models.Library, filledOnly bool, progress func(done, total int)) (BGMFillResult, error) {
	var res BGMFillResult
	if lib == nil {
		return res, fmt.Errorf("媒体库不存在")
	}
	if !m.bgm().Enabled() {
		return res, fmt.Errorf("Bangumi 未配置")
	}
	var (
		items []models.Item
		err   error
	)
	if filledOnly {
		items, err = m.Store.FilledBGMItems(lib.ID)
	} else {
		items, err = m.Store.MissingBGMItems(lib.ID)
	}
	if err != nil {
		return res, err
	}
	res.Total = len(items)
	if progress != nil {
		progress(0, res.Total)
	}
	for i := range items {
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		filled, err := m.fillMissingBGMID(ctx, &items[i])
		if err != nil {
			return res, err
		}
		if filled {
			res.Filled++
		} else {
			res.Failed++
		}
		if progress != nil {
			progress(i+1, res.Total)
		}
	}
	return res, nil
}

// fillMissingBGMID resolves and stores the Bangumi subject for one title.
func (m *Manager) fillMissingBGMID(ctx context.Context, it *models.Item) (bool, error) {
	name, original, year, season := it.Name, it.OriginalTitle, it.Year, 0
	airDate := ""
	switch it.Type {
	case "movie":
		// season 0 selects the movie search path.
	case "show":
		season = 1
	case "season":
		if it.ParentID == nil {
			return false, nil
		}
		show, err := m.Store.ItemByID(*it.ParentID)
		if err != nil || show.Type != "show" {
			return false, nil
		}
		season = it.Season
		if season > 90 {
			// Special/bonus folders are stored as a high pseudo-season and have
			// no Bangumi season subject; searching "第94季" can never succeed.
			return false, nil
		}
		if season <= 1 {
			season = 1
		}
		name, original = show.Name, show.OriginalTitle
		// The season's own TMDB premiere identifies its Bangumi entry; using
		// the show's first-air year would match the season-1 subject instead.
		airDate, year = m.seasonMatchReference(ctx, show, it)
	default:
		return false, nil
	}
	sub, err := m.searchBGMBestDated(ctx, name, original, year, airDate, season)
	if err != nil {
		return false, err
	}
	if sub == nil {
		return false, nil
	}
	if err := m.Store.SetItemBGMID(it.ID, sub.ID); err != nil {
		log.Printf("metadata: 保存条目 %d 的 Bangumi 条目失败: %v", it.ID, err)
		return false, nil
	}
	it.BGMID = sub.ID
	return true, nil
}

// BindBGMID manually pins an item to a Bangumi subject. The subject is verified
// to exist and to be an anime or live-action entry (what progress sync accepts),
// and only the id is written — the item's existing metadata is preserved.
func (m *Manager) BindBGMID(ctx context.Context, itemID int64, bgmID int) (*models.Item, error) {
	if bgmID <= 0 {
		return nil, fmt.Errorf("Bangumi 条目 ID 无效")
	}
	it, err := m.Store.ItemByID(itemID)
	if err != nil {
		return nil, err
	}
	switch it.Type {
	case "movie", "show", "season":
	default:
		return nil, fmt.Errorf("该类型不支持设置 Bangumi 条目 ID")
	}
	sub, err := m.bgm().Subject(ctx, bgmID)
	if err != nil {
		return nil, err
	}
	if sub.Type != 0 && sub.Type != BgmTypeAnime && sub.Type != BgmTypeReal {
		return nil, fmt.Errorf("Bangumi 条目 #%d 类型为 %d，仅支持动画/三次元", bgmID, sub.Type)
	}
	if err := m.Store.SetItemBGMID(itemID, bgmID); err != nil {
		return nil, err
	}
	it.BGMID = bgmID
	return it, nil
}

// BGMMissingItem is one title returned by a library's missing-BGM-id listing.
// Season rows carry their show's name/year so the settings dialog can label them
// without a second request.
type BGMMissingItem struct {
	models.Item
	ShowName string `json:"show_name,omitempty"`
	ShowYear int    `json:"show_year,omitempty"`
}

// MissingBGMItems lists a library's titles that still lack a Bangumi subject.
func (m *Manager) MissingBGMItems(libraryID int64) ([]BGMMissingItem, error) {
	items, err := m.Store.MissingBGMItems(libraryID)
	if err != nil {
		return nil, err
	}
	return m.bgmItemsWithShow(items), nil
}

// FilledBGMItems lists a library's titles that already have a Bangumi subject.
func (m *Manager) FilledBGMItems(libraryID int64) ([]BGMMissingItem, error) {
	items, err := m.Store.FilledBGMItems(libraryID)
	if err != nil {
		return nil, err
	}
	return m.bgmItemsWithShow(items), nil
}

func (m *Manager) bgmItemsWithShow(items []models.Item) []BGMMissingItem {
	out := make([]BGMMissingItem, 0, len(items))
	shows := map[int64]*models.Item{}
	for _, it := range items {
		row := BGMMissingItem{Item: it}
		if it.Type == "season" && it.ParentID != nil {
			show, ok := shows[*it.ParentID]
			if !ok {
				if loaded, err := m.Store.ItemByID(*it.ParentID); err == nil && loaded.Type == "show" {
					show = loaded
					shows[loaded.ID] = loaded
				}
			}
			if show != nil {
				row.ShowName = show.Name
				row.ShowYear = show.Year
			}
		}
		out = append(out, row)
	}
	return out
}

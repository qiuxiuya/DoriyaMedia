package db

import (
	"encoding/json"
	"time"

	"doriyamedia/internal/models"
)

// Cache only the UI projection, never a raw upstream response or credential.
// A cache miss (including invalid JSON) must not block a live request.
func (s *Store) CachedBangumiPage(userID int64, key string) *models.BangumiCollectionsPage {
	var data []byte
	var fresh bool
	var storedAt int64
	err := s.DB.QueryRow(`SELECT page, stored_at, fresh FROM bangumi_collection_cache
		WHERE user_id=? AND cache_key=?`, userID, key).Scan(&data, &storedAt, &fresh)
	age := time.Since(time.UnixMilli(storedAt))
	var page models.BangumiCollectionsPage
	if err != nil || age > 24*time.Hour || json.Unmarshal(data, &page) != nil {
		return nil
	}
	page.Stale = !fresh || age > 5*time.Minute
	return &page
}

func (s *Store) CacheBangumiPage(a *models.BangumiAccount, key string, page *models.BangumiCollectionsPage) error {
	data, err := json.Marshal(page)
	if err != nil {
		return err
	}
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := time.Now()
	// A late response must not populate another account's cache after a switch.
	if _, err = tx.Exec(`INSERT OR REPLACE INTO bangumi_collection_cache(user_id, cache_key, stored_at, page)
		SELECT user_id, ?, ?, ? FROM bangumi_accounts WHERE user_id=? AND generation=? AND username=?`,
		key, now.UnixMilli(), data, a.UserID, a.Generation, a.Username); err != nil {
		return err
	}
	if _, err = tx.Exec(`DELETE FROM bangumi_collection_cache WHERE user_id=? AND
		(stored_at < ? OR rowid IN (SELECT rowid FROM bangumi_collection_cache WHERE user_id=?
		ORDER BY stored_at DESC, rowid DESC LIMIT -1 OFFSET 64))`, a.UserID, now.Add(-24*time.Hour).UnixMilli(), a.UserID); err != nil {
		return err
	}
	return tx.Commit()
}

// Retain the last page for offline display, but refresh on the next online read.
func (s *Store) ExpireBangumiPages(userID int64) error {
	_, err := s.DB.Exec(`UPDATE bangumi_collection_cache SET fresh=0 WHERE user_id=? AND fresh=1`, userID)
	return err
}

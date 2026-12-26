package api

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"doriyamedia/internal/bangumi"
	"doriyamedia/internal/models"
)

// bangumi_handlers.go: the per-user half of Bangumi integration. The existing
// global BGM config is for metadata scraping only; these routes read and write
// the caller's own credential and never expose its token.

func (s *Server) handleBangumiAccount(w http.ResponseWriter, r *http.Request, user *models.User) {
	st, err := s.BangumiSync.Status(user.ID)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, st)
}

func (s *Server) handleBangumiConnect(w http.ResponseWriter, r *http.Request, user *models.User) {
	var req struct {
		Token string `json:"token"`
	}
	if err := readBody(r, &req); err != nil {
		fail(w, 400, "请求格式错误")
		return
	}
	req.Token = strings.TrimSpace(req.Token)
	if len(req.Token) >= len("Bearer ") && strings.EqualFold(req.Token[:len("Bearer ")], "Bearer ") {
		req.Token = strings.TrimSpace(req.Token[len("Bearer "):])
	}
	if len(req.Token) < 8 || len(req.Token) > 2048 {
		fail(w, 400, "Bangumi 令牌长度不正确")
		return
	}
	st, err := s.BangumiSync.Connect(r.Context(), user.ID, req.Token)
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	writeJSON(w, 200, st)
}

func (s *Server) handleBangumiDisconnect(w http.ResponseWriter, r *http.Request, user *models.User) {
	if err := s.BangumiSync.Disconnect(user.ID); err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) handleBangumiSettings(w http.ResponseWriter, r *http.Request, user *models.User) {
	var req struct {
		SyncEnabled *bool `json:"sync_enabled"`
	}
	if err := readBody(r, &req); err != nil || req.SyncEnabled == nil {
		fail(w, 400, "sync_enabled 必填")
		return
	}
	if err := s.BangumiSync.SetSyncEnabled(user.ID, *req.SyncEnabled); err != nil {
		fail(w, 400, err.Error())
		return
	}
	st, err := s.BangumiSync.Status(user.ID)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, st)
}

// bangumiAutoCompleteView reports the global auto-archive switches plus whether
// the caller may change them. The switches live in the server config, so every
// viewer can see their state, but only an administrator can edit them.
func (s *Server) bangumiAutoCompleteView(user *models.User) map[string]any {
	editable := user != nil && user.IsAdmin()
	return map[string]any{
		"anime_auto_complete":    s.Cfg.BGM.AnimeAutoComplete,
		"movie_auto_complete":    s.Cfg.BGM.MovieAutoComplete,
		"favorite_mark_watching": s.Cfg.BGM.FavoriteMarkWatching,
		"editable":               editable,
	}
}

func (s *Server) handleBangumiAutoComplete(w http.ResponseWriter, r *http.Request, user *models.User) {
	writeJSON(w, 200, s.bangumiAutoCompleteView(user))
}

func (s *Server) handleBangumiAutoCompleteUpdate(w http.ResponseWriter, r *http.Request, user *models.User) {
	var req struct {
		AnimeAutoComplete    *bool `json:"anime_auto_complete"`
		MovieAutoComplete    *bool `json:"movie_auto_complete"`
		FavoriteMarkWatching *bool `json:"favorite_mark_watching"`
	}
	if err := readBody(r, &req); err != nil {
		fail(w, 400, "请求格式错误")
		return
	}
	if req.AnimeAutoComplete == nil && req.MovieAutoComplete == nil && req.FavoriteMarkWatching == nil {
		fail(w, 400, "至少提供一个同步设置")
		return
	}
	oldAnime, oldMovie, oldFavorite := s.Cfg.BGM.AnimeAutoComplete, s.Cfg.BGM.MovieAutoComplete, s.Cfg.BGM.FavoriteMarkWatching
	if req.AnimeAutoComplete != nil {
		s.Cfg.BGM.AnimeAutoComplete = *req.AnimeAutoComplete
	}
	if req.MovieAutoComplete != nil {
		s.Cfg.BGM.MovieAutoComplete = *req.MovieAutoComplete
	}
	if req.FavoriteMarkWatching != nil {
		s.Cfg.BGM.FavoriteMarkWatching = *req.FavoriteMarkWatching
	}
	if err := s.Cfg.Save(s.configFile()); err != nil {
		s.Cfg.BGM.AnimeAutoComplete, s.Cfg.BGM.MovieAutoComplete, s.Cfg.BGM.FavoriteMarkWatching = oldAnime, oldMovie, oldFavorite
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, s.bangumiAutoCompleteView(user))
}

func (s *Server) handleBangumiProbe(w http.ResponseWriter, r *http.Request, user *models.User) {
	checked := s.BangumiSync.ProbeNow()
	st, err := s.BangumiSync.Status(user.ID)
	if err != nil {
		fail(w, 500, "读取 Bangumi 同步状态失败")
		return
	}
	writeJSON(w, 200, map[string]any{"checked": checked, "status": st})
}

func (s *Server) handleBangumiBackfill(w http.ResponseWriter, r *http.Request, user *models.User) {
	n, err := s.BangumiSync.Backfill(user.ID)
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	st, err := s.BangumiSync.Status(user.ID)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"queued": n, "status": st})
}

func (s *Server) handleBangumiCollections(w http.ResponseWriter, r *http.Request, user *models.User) {
	collectionType, offset, limit, refresh, err := bangumiCollectionParams(r)
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	page, err := s.BangumiSync.Collections(r.Context(), user.ID, collectionType, offset, limit, refresh)
	if err != nil {
		if errors.Is(err, bangumi.ErrInvalidCollectionsQuery) {
			fail(w, 400, "Bangumi 收藏分页参数无效")
			return
		}
		if errors.Is(err, bangumi.ErrCollectionsReconnect) {
			fail(w, 401, "Bangumi 令牌已失效，请在追番设置中重新连接 Bangumi")
			return
		}
		if errors.Is(err, bangumi.ErrCollectionsUpstream) {
			fail(w, 502, err.Error())
			return
		}
		// Database or credential decryption details belong in local logs, not a
		// response. In particular, this route must never relay upstream bodies
		// that could echo an authorization token.
		fail(w, 500, "读取 Bangumi 收藏失败")
		return
	}
	writeJSON(w, 200, page)
}

func bangumiCollectionParams(r *http.Request) (collectionType, offset, limit int, refresh bool, err error) {
	q := r.URL.Query()
	collectionType, err = parseBangumiQueryInt(q.Get("type"), 0)
	if err != nil || collectionType < 0 || collectionType > 5 {
		return 0, 0, 0, false, fmt.Errorf("type 必须是 0 到 5 之间的整数")
	}
	offset, err = parseBangumiQueryInt(q.Get("offset"), 0)
	if err != nil || offset < 0 {
		return 0, 0, 0, false, fmt.Errorf("offset 必须是非负整数")
	}
	limit, err = parseBangumiQueryInt(q.Get("limit"), 50)
	if err != nil || limit < 1 || limit > 50 {
		return 0, 0, 0, false, fmt.Errorf("limit 必须是 1 到 50 之间的整数")
	}
	switch strings.ToLower(strings.TrimSpace(q.Get("refresh"))) {
	case "", "0", "false":
		refresh = false
	case "1", "true":
		refresh = true
	default:
		return 0, 0, 0, false, fmt.Errorf("refresh 必须是布尔值")
	}
	return collectionType, offset, limit, refresh, nil
}

func parseBangumiQueryInt(raw string, fallback int) (int, error) {
	if raw == "" {
		return fallback, nil
	}
	return strconv.Atoi(raw)
}

func (s *Server) handleBangumiCover(w http.ResponseWriter, r *http.Request, _ *models.User) {
	rawURL := r.URL.Query().Get("url")
	if rawURL == "" {
		fail(w, 400, "缺少封面地址")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	image, err := s.BangumiSync.FetchCover(ctx, rawURL)
	if err != nil {
		var upstream *bangumi.CoverUpstreamError
		var transport *bangumi.CoverTransportError
		switch {
		case errors.Is(err, bangumi.ErrInvalidCoverURL):
			fail(w, 400, "封面地址无效")
		case errors.Is(err, bangumi.ErrCoverTooLarge), errors.Is(err, bangumi.ErrCoverContentType):
			fail(w, 502, "Bangumi 返回的封面不受支持")
		case errors.As(err, &upstream) && (upstream.Status == http.StatusNotFound || upstream.Status == http.StatusGone):
			fail(w, 404, "封面不存在")
		case errors.As(err, &upstream) && upstream.Status == http.StatusTooManyRequests:
			fail(w, 429, "Bangumi 请求过于频繁,请稍后再试")
		case errors.As(err, &transport):
			log.Printf("Bangumi 封面下载失败 use_proxy=%v api=%s: %v", s.Cfg.BGM.UseProxy, s.Cfg.BGM.APIBase, transport.Err)
			// The server may be unable to reach lain.bgm.tv while the viewer's
			// browser can. Send the image request straight to the validated CDN
			// URL instead of leaving every card blank.
			if direct, ok := bangumi.DirectCoverURL(rawURL); ok {
				w.Header().Set("Referrer-Policy", "no-referrer")
				http.Redirect(w, r, direct, http.StatusFound)
				return
			}
			if errors.Is(err, context.DeadlineExceeded) {
				fail(w, 504, "读取 Bangumi 封面超时")
				return
			}
			fail(w, 502, "读取 Bangumi 封面失败")
		case errors.Is(err, context.DeadlineExceeded):
			log.Printf("Bangumi 封面下载超时 use_proxy=%v: %v", s.Cfg.BGM.UseProxy, err)
			fail(w, 504, "读取 Bangumi 封面超时")
		default:
			log.Printf("Bangumi 封面读取失败: %v", err)
			fail(w, 502, "读取 Bangumi 封面失败")
		}
		return
	}
	w.Header().Set("Content-Type", image.ContentType)
	w.Header().Set("Content-Length", strconv.Itoa(len(image.Data)))
	w.Header().Set("Cache-Control", "private, max-age=86400, stale-while-revalidate=604800")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(image.Data)
}

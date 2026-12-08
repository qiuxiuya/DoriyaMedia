package metadata

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"doriyamedia/internal/config"
)

// apiKeyRe masks credentials that stdlib errors embed via the request URL.
var apiKeyRe = regexp.MustCompile(`(api_key=)[^&"'\s]+`)

// searchTestCap is a safety ceiling on a live search, not a target: the settings
// page shows every hit the engine returns, and this only stops a pathological
// query from walking a provider's pagination forever.
const searchTestCap = 100

// TestHit is one search result shown under a connection test: enough to label
// the row and link straight to the title on the provider's site.
type TestHit struct {
	ID     int    `json:"id"`
	Title  string `json:"title"`
	Year   int    `json:"year,omitempty"`
	Kind   string `json:"kind,omitempty"` // "" | "movie" | "tv"
	URL    string `json:"url"`
	Poster string `json:"poster,omitempty"`
}

// TestTMDBResult is the outcome of a live TMDB connectivity check.
type TestTMDBResult struct {
	OK        bool      `json:"ok"`
	Message   string    `json:"message"`
	Proxy     string    `json:"proxy,omitempty"`
	ViaProxy  bool      `json:"via_proxy"`
	LatencyMS int64     `json:"latency_ms"`
	Results   int       `json:"results"`
	Hits      []TestHit `json:"hits,omitempty"`
}

// TestTMDB runs one real TMDB search with the given settings, so the settings
// page can tell "key wrong" apart from "network/proxy not working".
// apiBase/imgBase/apiKey may be empty → the saved config values are used.
// keyword defaults to a well-known title when empty. kind selects the endpoint:
// "" / "multi" (movies + shows), "movie" only films, "tv" only series.
func TestTMDB(ctx context.Context, saved config.TMDB, apiKey, apiBase, imgBase, keyword, kind, proxyAddr string, useProxy bool) TestTMDBResult {
	res := TestTMDBResult{}

	apiKey = strings.TrimSpace(apiKey)
	if apiKey == "" {
		apiKey = saved.APIKey
	}
	if strings.TrimSpace(apiBase) == "" {
		apiBase = saved.APIBase
	}
	if strings.TrimSpace(imgBase) == "" {
		imgBase = saved.ImgBase
	}
	if strings.TrimSpace(proxyAddr) == "" {
		proxyAddr = saved.Proxy
	}
	if !useProxy {
		proxyAddr = ""
	}
	res.Proxy = proxyAddr
	res.ViaProxy = proxyAddr != ""

	if apiKey == "" {
		res.Message = "还没填 API Key(可填 v3 密钥或 v4 读访问令牌)"
		return res
	}

	keyword = strings.TrimSpace(keyword)
	if keyword == "" {
		keyword = "Inception"
	}
	switch kind {
	case "movie", "tv":
	default:
		kind = "multi"
	}

	// fail fast with a clear message when the local proxy isn't even up
	if err := CheckProxyReachable(proxyAddr, 4*time.Second); err != nil {
		res.Message = err.Error()
		return res
	}

	client, err := HTTPClientFor(proxyAddr, 25*time.Second)
	if err != nil {
		res.Message = err.Error()
		return res
	}
	if client == nil {
		client = &http.Client{Timeout: 25 * time.Second}
	}

	t := NewTMDBClient(apiKey, saved.Language, apiBase, imgBase, client)
	start := time.Now()
	items, err := t.Search(ctx, keyword, kind, searchTestCap)
	res.LatencyMS = time.Since(start).Milliseconds()
	if err != nil {
		res.Message = "请求失败: " + kindNetError(err)
		return res
	}
	res.OK = true
	res.Results = len(items)
	for _, it := range items {
		title := it.Title
		year := yearFromDate(it.ReleaseDate)
		k := it.MediaType
		if k == "tv" || (k == "" && it.Title == "" && it.Name != "") {
			title = it.Name
			year = yearFromDate(it.FirstAirDate)
			k = "tv"
		}
		if strings.TrimSpace(title) == "" {
			title = it.OriginalTitle
		}
		if strings.TrimSpace(title) == "" {
			title = fmt.Sprintf("条目 #%d", it.ID)
		}
		url := fmt.Sprintf("https://www.themoviedb.org/movie/%d", it.ID)
		if k == "tv" {
			url = fmt.Sprintf("https://www.themoviedb.org/tv/%d", it.ID)
		}
		res.Hits = append(res.Hits, TestHit{
			ID:     it.ID,
			Title:  title,
			Year:   year,
			Kind:   k,
			URL:    url,
			Poster: t.ImageURL(it.PosterPath, "w92"),
		})
	}
	where := "直连"
	if res.ViaProxy {
		where = "经代理 " + proxyAddr
	}
	res.Message = fmt.Sprintf("连接成功(%s,耗时 %dms,搜索「%s」返回 %d 条)", where, res.LatencyMS, keyword, len(items))
	if len(items) == 0 {
		res.Message += " — 接口通了但没结果,换个关键词试试"
	}
	return res
}

// TestBGMResult is the outcome of a live Bangumi connectivity check.
type TestBGMResult struct {
	OK        bool      `json:"ok"`
	Message   string    `json:"message"`
	Proxy     string    `json:"proxy,omitempty"`
	ViaProxy  bool      `json:"via_proxy"`
	LatencyMS int64     `json:"latency_ms"`
	Results   int       `json:"results"`
	Hits      []TestHit `json:"hits,omitempty"`
}

// TestBGM runs one real Bangumi search so the settings page can tell a broken
// proxy/DNS apart from an empty result. Keyword defaults to a well-known anime.
func TestBGM(ctx context.Context, saved config.BGMTV, token, apiBase, keyword, proxyAddr string, useProxy bool) TestBGMResult {
	res := TestBGMResult{}

	token = strings.TrimSpace(token)
	if token == "" {
		token = saved.Token
	}
	if strings.TrimSpace(apiBase) == "" {
		apiBase = saved.APIBase
	}
	if strings.TrimSpace(proxyAddr) == "" {
		proxyAddr = saved.Proxy
	}
	if !useProxy {
		proxyAddr = ""
	}
	res.Proxy = proxyAddr
	res.ViaProxy = proxyAddr != ""

	keyword = strings.TrimSpace(keyword)
	if keyword == "" {
		keyword = "孤独摇滚"
	}
	if keyword == "test" {
		keyword = "孤独摇滚"
	}

	// fail fast with a clear message when the local proxy isn't even up
	if err := CheckProxyReachable(proxyAddr, 4*time.Second); err != nil {
		res.Message = err.Error()
		return res
	}

	client, err := HTTPClientFor(proxyAddr, 25*time.Second)
	if err != nil {
		res.Message = err.Error()
		return res
	}
	if client == nil {
		client = &http.Client{Timeout: 25 * time.Second}
	}

	b := NewBangumiClient(token, apiBase, client)
	start := time.Now()
	subs, err := b.SearchN(ctx, keyword, BgmTypeAnime, searchTestCap)
	res.LatencyMS = time.Since(start).Milliseconds()
	if err != nil {
		res.Message = "请求失败: " + kindBGMBError(err)
		return res
	}
	res.OK = true
	res.Results = len(subs)
	for _, s := range subs {
		title := preferCN(s.NameCN, s.Name)
		if strings.TrimSpace(title) == "" {
			title = fmt.Sprintf("条目 #%d", s.ID)
		}
		res.Hits = append(res.Hits, TestHit{
			ID:     s.ID,
			Title:  title,
			Year:   s.Year,
			URL:    fmt.Sprintf("https://bgm.tv/subject/%d", s.ID),
			Poster: BgmImageProxyURL(s.PosterURL, "m"),
		})
	}
	where := "直连"
	if res.ViaProxy {
		where = "经代理 " + proxyAddr
	}
	if token != "" {
		where += ",已带令牌"
	}
	res.Message = fmt.Sprintf("连接成功(%s,耗时 %dms,搜索「%s」返回 %d 条)", where, res.LatencyMS, keyword, len(subs))
	if b.NoAuthFallback {
		res.Message += " — 注意:填的令牌被拒绝(401),已自动改用公开接口,建议清空令牌"
	}
	if len(subs) == 0 {
		res.Message += " — 接口通了但没结果,换个关键词试试"
	}
	return res
}

// yearFromDate pulls the 4-digit year out of an ISO date ("2024-05-01").
func yearFromDate(d string) int {
	if len(d) >= 4 {
		if n, err := strconv.Atoi(d[:4]); err == nil {
			return n
		}
	}
	return 0
}

// kindBGMBError adds Bangumi-specific hints (its API rejects requests without a
// User-Agent, and api.bgm.tv is often DNS-poisoned in mainland China).
func kindBGMBError(err error) string {
	s := err.Error()
	low := strings.ToLower(s)
	switch {
	case strings.Contains(low, "connection refused"):
		return "连接被拒绝(代理未启动或端口不对)— " + s
	case strings.Contains(low, "timeout"), strings.Contains(low, "deadline exceeded"):
		return "超时(api.bgm.tv 在国内常被墙/DNS 污染,请开启代理)— " + s
	case strings.Contains(low, "no such host"), strings.Contains(low, "dns"):
		return "域名解析失败(被污染,请开启代理)— " + s
	case strings.Contains(low, "403"):
		return "被拒绝(403,可能是缺少 User-Agent 或触发了限流)— " + s
	case strings.Contains(low, "certificate"):
		return "TLS 证书问题(可能被中间人劫持,请开代理)— " + s
	default:
		return s
	}
}

// kindNetError turns transport noise into a hint the user can act on.
func kindNetError(err error) string {
	s := apiKeyRe.ReplaceAllString(err.Error(), "api_key=***")
	low := strings.ToLower(s)
	switch {
	case strings.Contains(low, "connection refused"):
		return "连接被拒绝(代理未启动或端口不对)— " + s
	case strings.Contains(low, "timeout"), strings.Contains(low, "deadline exceeded"):
		return "超时(国内直连 TMDB 基本不通,请开启代理)— " + s
	case strings.Contains(low, "no such host"), strings.Contains(low, "dns"):
		return "域名解析失败(可能被污染,请开启代理)— " + s
	case strings.Contains(low, "401"):
		return "API Key 无效(401)— " + s
	case strings.Contains(low, "certificate"):
		return "TLS 证书问题(可能被中间人劫持,请开代理)— " + s
	default:
		return s
	}
}

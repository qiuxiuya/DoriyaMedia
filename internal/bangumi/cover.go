package bangumi

import (
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	maxCoverBytes  = int64(8 << 20)
	maxCoverURLLen = 2048

	// A poster wall asks for dozens of covers at once, and the same cover is
	// reused across the hero mosaic, the grid, reloads and other viewers.
	// Remembering them turns the second visit into local reads only.
	coverCacheBudget  = int64(64 << 20)
	coverCacheTTL     = 12 * time.Hour
	coverDiskMaxAge   = 30 * 24 * time.Hour
	coverFetchTimeout = 15 * time.Second
	coverFetchWorkers = 8
)

var (
	ErrInvalidCoverURL  = errors.New("Bangumi 封面地址无效")
	ErrCoverTooLarge    = errors.New("Bangumi 封面超过大小限制")
	ErrCoverContentType = errors.New("Bangumi 封面格式不受支持")
)

// CoverUpstreamError carries only the upstream HTTP status. The response body
// is intentionally discarded because it is not needed by the image route.
type CoverUpstreamError struct {
	Status int
}

func (e *CoverUpstreamError) Error() string {
	return fmt.Sprintf("Bangumi 封面 HTTP %d", e.Status)
}

type CoverImage struct {
	Data        []byte
	ContentType string
}

// CoverTransportError marks a failure before any upstream HTTP response. The
// image route uses it to let the browser try the image host directly.
type CoverTransportError struct {
	Err error
}

func (e *CoverTransportError) Error() string {
	return "Bangumi 封面连接失败: " + e.Err.Error()
}

func (e *CoverTransportError) Unwrap() error { return e.Err }

// coverStore is a two-level cache for proxied covers: a bounded in-memory LRU
// plus an on-disk copy under <data>/cache/bgm-covers so a restart or another
// browser does not re-download the whole wall. Concurrent requests for the
// same URL share one upstream fetch (singleflight), and a small semaphore keeps
// the proxy/upstream from being hammered by a 50-cover page.
type coverStore struct {
	mu       sync.Mutex
	order    *list.List
	entries  map[string]*list.Element
	bytes    int64
	inflight map[string]*coverCall
	sem      chan struct{}
	dir      string
}

type coverCacheItem struct {
	key     string
	img     *CoverImage
	expires time.Time
}

type coverCall struct {
	done chan struct{}
	img  *CoverImage
	err  error
}

func newCoverStore(dir string) *coverStore {
	return &coverStore{
		order:    list.New(),
		entries:  map[string]*list.Element{},
		inflight: map[string]*coverCall{},
		sem:      make(chan struct{}, coverFetchWorkers),
		dir:      dir,
	}
}

// covers lazily initializes the cache because tests and callers may build a
// Service literal without going through NewService.
func (s *Service) covers() *coverStore {
	s.coverOnce.Do(func() {
		dir := ""
		if s.Cfg != nil && strings.TrimSpace(s.Cfg.DataDir) != "" {
			dir = filepath.Join(s.Cfg.Abs(), "cache", "bgm-covers")
		}
		s.coverCache = newCoverStore(dir)
		if dir != "" {
			go s.coverCache.pruneDisk(coverDiskMaxAge)
		}
	})
	return s.coverCache
}

// FetchCover downloads an image through the same proxy configuration as the
// Bangumi API client. It accepts only Bangumi's image host and revalidates every
// redirect, so this endpoint cannot be used as a general-purpose URL proxy.
func (s *Service) FetchCover(ctx context.Context, rawURL string) (*CoverImage, error) {
	coverURL, err := parseCoverURL(rawURL)
	if err != nil {
		return nil, err
	}
	// 官方响应里的图片地址有时仍是 http，而 lain.bgm.tv 会 301 到 https；
	// 先升级协议，省掉一次不必要的重定向往返。
	coverURL.Scheme = "https"
	key := coverURL.String()
	return s.covers().get(ctx, key, func(fetchCtx context.Context) (*CoverImage, error) {
		return s.downloadCover(fetchCtx, coverURL)
	})
}

func (s *Service) downloadCover(ctx context.Context, coverURL *url.URL) (*CoverImage, error) {
	var base *http.Client
	if s.coverClient != nil {
		base = s.coverClient()
	}
	if base == nil {
		base = bgmHTTPClient(s.Cfg, 20*time.Second)
	}
	client := *base
	previousRedirect := client.CheckRedirect
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 3 {
			return fmt.Errorf("%w: 重定向次数过多", ErrInvalidCoverURL)
		}
		if err := validateCoverURL(req.URL); err != nil {
			return fmt.Errorf("%w: 重定向目标不是 Bangumi 封面域名", ErrInvalidCoverURL)
		}
		if previousRedirect != nil {
			return previousRedirect(req, via)
		}
		return nil
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, coverURL.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidCoverURL, err)
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", "image/avif,image/webp,image/png,image/jpeg,image/gif,image/*;q=0.8")
	resp, err := client.Do(req)
	if err != nil {
		return nil, &CoverTransportError{Err: err}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, &CoverUpstreamError{Status: resp.StatusCode}
	}
	if resp.ContentLength > maxCoverBytes {
		return nil, ErrCoverTooLarge
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxCoverBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxCoverBytes {
		return nil, ErrCoverTooLarge
	}
	contentType := supportedCoverContentType(resp.Header.Get("Content-Type"), data)
	if contentType == "" {
		return nil, ErrCoverContentType
	}
	return &CoverImage{Data: data, ContentType: contentType}, nil
}

func (c *coverStore) get(ctx context.Context, key string, fetch func(context.Context) (*CoverImage, error)) (*CoverImage, error) {
	if img := c.memGet(key); img != nil {
		return img, nil
	}
	if img := c.diskGet(key); img != nil {
		c.memPut(key, img)
		return img, nil
	}

	c.mu.Lock()
	if img := c.memGetLocked(key); img != nil {
		c.mu.Unlock()
		return img, nil
	}
	if call, ok := c.inflight[key]; ok {
		c.mu.Unlock()
		select {
		case <-call.done:
			return call.img, call.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	call := &coverCall{done: make(chan struct{})}
	c.inflight[key] = call
	c.mu.Unlock()

	go func() {
		defer close(call.done)
		img, err := c.fetchShared(fetch)
		c.mu.Lock()
		delete(c.inflight, key)
		call.img, call.err = img, err
		if err == nil && img != nil {
			c.memPutLocked(key, img)
		}
		c.mu.Unlock()
		if err == nil && img != nil {
			c.diskPut(key, img)
		}
	}()

	select {
	case <-call.done:
		return call.img, call.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// fetchShared runs the upstream request with its own deadline, so one browser
// tab closing can still warm the cache for the rest of the wall.
func (c *coverStore) fetchShared(fetch func(context.Context) (*CoverImage, error)) (*CoverImage, error) {
	ctx, cancel := context.WithTimeout(context.Background(), coverFetchTimeout)
	defer cancel()
	select {
	case c.sem <- struct{}{}:
		defer func() { <-c.sem }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return fetch(ctx)
}

func (c *coverStore) memGet(key string) *CoverImage {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.memGetLocked(key)
}

func (c *coverStore) memGetLocked(key string) *CoverImage {
	el, ok := c.entries[key]
	if !ok {
		return nil
	}
	item := el.Value.(*coverCacheItem)
	if time.Now().After(item.expires) {
		c.removeElementLocked(el)
		return nil
	}
	c.order.MoveToFront(el)
	return item.img
}

func (c *coverStore) memPut(key string, img *CoverImage) {
	c.mu.Lock()
	c.memPutLocked(key, img)
	c.mu.Unlock()
}

func (c *coverStore) memPutLocked(key string, img *CoverImage) {
	if img == nil {
		return
	}
	size := int64(len(img.Data))
	if size > coverCacheBudget {
		return
	}
	if el, ok := c.entries[key]; ok {
		item := el.Value.(*coverCacheItem)
		c.bytes -= int64(len(item.img.Data))
		item.img = img
		item.expires = time.Now().Add(coverCacheTTL)
		c.bytes += size
		c.order.MoveToFront(el)
	} else {
		item := &coverCacheItem{key: key, img: img, expires: time.Now().Add(coverCacheTTL)}
		el := c.order.PushFront(item)
		c.entries[key] = el
		c.bytes += size
	}
	for c.bytes > coverCacheBudget && c.order.Len() > 0 {
		c.removeElementLocked(c.order.Back())
	}
}

func (c *coverStore) removeElementLocked(el *list.Element) {
	if el == nil {
		return
	}
	item := el.Value.(*coverCacheItem)
	c.order.Remove(el)
	delete(c.entries, item.key)
	c.bytes -= int64(len(item.img.Data))
}

func coverDiskName(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
}

func (c *coverStore) diskGet(key string) *CoverImage {
	if c.dir == "" {
		return nil
	}
	path := filepath.Join(c.dir, coverDiskName(key))
	info, err := os.Stat(path)
	if err != nil || info.IsDir() || info.Size() <= 0 || info.Size() > maxCoverBytes {
		return nil
	}
	data, err := os.ReadFile(path)
	if err != nil || len(data) == 0 || int64(len(data)) > maxCoverBytes {
		return nil
	}
	contentType := supportedCoverContentType("application/octet-stream", data)
	if contentType == "" {
		return nil
	}
	return &CoverImage{Data: data, ContentType: contentType}
}

func (c *coverStore) diskPut(key string, img *CoverImage) {
	if c.dir == "" || img == nil {
		return
	}
	if err := os.MkdirAll(c.dir, 0o755); err != nil {
		return
	}
	path := filepath.Join(c.dir, coverDiskName(key))
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, img.Data, 0o644); err != nil {
		return
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
	}
}

func (c *coverStore) pruneDisk(maxAge time.Duration) {
	if c.dir == "" {
		return
	}
	entries, err := os.ReadDir(c.dir)
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-maxAge)
	removed := 0
	for _, entry := range entries {
		if entry.IsDir() || strings.HasSuffix(entry.Name(), ".tmp") {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		if info.ModTime().Before(cutoff) {
			_ = os.Remove(filepath.Join(c.dir, entry.Name()))
			removed++
			if removed >= 1000 {
				break
			}
		}
	}
}

// DirectCoverURL returns the validated https URL for a cover. The HTTP route
// uses it as a last-resort redirect when the server itself cannot reach the
// image host but the viewer's browser might.
func DirectCoverURL(rawURL string) (string, bool) {
	u, err := parseCoverURL(rawURL)
	if err != nil {
		return "", false
	}
	u.Scheme = "https"
	return u.String(), true
}

func parseCoverURL(rawURL string) (*url.URL, error) {
	if rawURL == "" || len(rawURL) > maxCoverURLLen {
		return nil, ErrInvalidCoverURL
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidCoverURL, err)
	}
	if err := validateCoverURL(u); err != nil {
		return nil, err
	}
	return u, nil
}

func validateCoverURL(u *url.URL) error {
	if u == nil {
		return ErrInvalidCoverURL
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "https" && scheme != "http" {
		return fmt.Errorf("%w: 仅支持 http/https", ErrInvalidCoverURL)
	}
	if u.User != nil || u.Port() != "" || u.Fragment != "" || u.Opaque != "" {
		return ErrInvalidCoverURL
	}
	if !strings.EqualFold(u.Hostname(), "lain.bgm.tv") {
		return fmt.Errorf("%w: 仅允许 lain.bgm.tv", ErrInvalidCoverURL)
	}
	if u.Path == "" || !strings.HasPrefix(u.Path, "/") {
		return ErrInvalidCoverURL
	}
	return nil
}

func supportedCoverContentType(header string, data []byte) string {
	mediaType, _, _ := mime.ParseMediaType(header)
	mediaType = strings.ToLower(strings.TrimSpace(mediaType))
	if isSupportedCoverType(mediaType) {
		return mediaType
	}
	// Some CDNs label images as a generic byte stream. Sniffing is only used in
	// that case, never to override an explicitly non-image content type.
	if mediaType != "" && mediaType != "application/octet-stream" {
		return ""
	}
	sniffed := strings.ToLower(http.DetectContentType(data))
	if isSupportedCoverType(sniffed) {
		return sniffed
	}
	return ""
}

func isSupportedCoverType(mediaType string) bool {
	switch mediaType {
	case "image/jpeg", "image/png", "image/gif", "image/webp", "image/avif":
		return true
	default:
		return false
	}
}

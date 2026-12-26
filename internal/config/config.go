package config

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

// DefaultTMDBProxy is the usual local SOCKS5 port (Clash/v2rayN default).
const DefaultTMDBProxy = "socks5://127.0.0.1:7890"

// DefaultListen is the address the server binds to when nothing else says
// otherwise: every IPv4 interface, which is what an owner installing on a home
// server expects (the phone has to reach it, not just the machine itself).
const DefaultListen = "0.0.0.0"

// File-browser visibility modes: who may open the raw 文件 browser (存储源 list
// and the /browse route) and its API.
const (
	// FileBrowserAll opens file browsing to every signed-in user.
	FileBrowserAll = "all"
	// FileBrowserAdmin keeps it to administrators (the default). The public
	// library remains the way everyone else watches.
	FileBrowserAdmin = "admin"
	// FileBrowserOff removes it entirely, entry points included.
	FileBrowserOff = "off"
)

// Registration modes for self-service signup.
const (
	// RegistrationOpen lets a visitor register and sign in immediately.
	RegistrationOpen = "open"
	// RegistrationApproval creates the account as pending; an admin approves it
	// from the settings page before it can sign in.
	RegistrationApproval = "approval"
	// RegistrationClosed hides signup entirely: only an admin creates accounts.
	RegistrationClosed = "closed"
)

// DefaultMinPassword matches the floor the first-run setup form has always
// enforced.
const DefaultMinPassword = 4

// SMTP encryption modes.
const (
	// SMTPStartTLS connects in the clear and upgrades on port 587 (the common
	// submission port). The default.
	SMTPStartTLS = "starttls"
	// SMTPImplicitTLS wraps the connection in TLS from the first byte (port 465).
	SMTPImplicitTLS = "tls"
	// SMTPNone suits a local relay on the same machine.
	SMTPNone = "none"
)

// SMTP is the outbound mail server used for address verification and password
// resets. With no host configured the mail features stay off: registration
// never asks for an address and the settings page says so.
type SMTP struct {
	Host     string `json:"host"`
	Port     int    `json:"port"`
	Username string `json:"username"`
	// Password lives in config.json in clear text. That file is already this
	// server's trust boundary (it holds the session secret), so a second secret
	// store would only add one more place to leak.
	Password string `json:"password"`
	// From is the envelope sender; it defaults to Username, because most
	// providers reject a From that is not the authenticated mailbox.
	From     string `json:"from"`
	FromName string `json:"from_name"`
	// Encryption is one of SMTPStartTLS / SMTPImplicitTLS / SMTPNone.
	Encryption string `json:"encryption"`
	// Proxy routes the SMTP connection through socks5:// or http://. Gmail's
	// SMTP is unreachable from mainland China without one.
	Proxy string `json:"proxy"`
	// SkipVerify disables certificate checks, for a self-signed local relay.
	SkipVerify bool `json:"skip_verify"`
}

// Turnstile is Cloudflare's CAPTCHA widget, used on the sign-in and signup
// forms. Both keys are required before it is enforced.
type Turnstile struct {
	Enabled   bool   `json:"enabled"`
	SiteKey   string `json:"site_key"`
	SecretKey string `json:"secret_key"`
	// UseProxy routes the server-side siteverify call. The widget itself is
	// loaded by the visitor's browser, which must be able to reach
	// challenges.cloudflare.com.
	UseProxy bool   `json:"use_proxy"`
	Proxy    string `json:"proxy"`
}

// Users controls who may get an account on this server, and how strong their
// passwords have to be.
type Users struct {
	// Registration is one of RegistrationOpen / RegistrationApproval /
	// RegistrationClosed.
	Registration string `json:"registration"`
	// MinPassword is the shortest password accepted at signup, when an admin
	// creates an account, and when a password is changed.
	MinPassword int `json:"min_password"`
	// RequireEmail makes a self-registration prove it owns an address before it
	// can sign in. It needs a working SMTP server, so it is ignored — and the
	// settings page says so — while none is configured.
	RequireEmail bool `json:"require_email"`
	// BaseURL is the address this server is reached at, used to build the links
	// in outgoing mail. Left empty, the link is built from the request's Host,
	// which is right for a plain LAN address and wrong behind a proxy.
	BaseURL string `json:"base_url"`
}

// MailEnabled reports whether outbound mail can actually be sent.
func (c *Config) MailEnabled() bool { return strings.TrimSpace(c.SMTP.Host) != "" }

// NormalizeListen turns a listen setting into the host part of a listen
// address, and explains itself when it cannot.
//
// Accepted forms: "" (every interface), an IP literal ("127.0.0.1",
// "192.168.1.10", "::"), a hostname ("localhost"), and any of those with a port
// suffix ("127.0.0.1:5666"), whose port is dropped because the port has its own
// setting and letting both exist would make two sources of truth.
//
// Names other than "localhost" are refused: net.Listen would resolve one, and a
// DNS change or a multi-homed host would then silently move the server to a
// different interface at the next restart. An owner who means "this machine"
// can say 127.0.0.1; one who means "my LAN address" can say the address.
func NormalizeListen(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	// A scheme or path is what someone pastes from a browser address bar.
	if strings.Contains(s, "://") || strings.Contains(s, "/") {
		return "", fmt.Errorf("监听地址不要带 http:// 或路径，只写 IP（例如 127.0.0.1）")
	}
	if host, _, err := net.SplitHostPort(s); err == nil {
		s = host
	}
	s = strings.TrimSuffix(strings.TrimPrefix(s, "["), "]")
	switch s {
	case "", "0.0.0.0":
		return DefaultListen, nil
	case "::", "0:0:0:0:0:0:0:0":
		return "::", nil
	case "localhost":
		return "127.0.0.1", nil
	}
	if ip := net.ParseIP(s); ip != nil {
		return ip.String(), nil
	}
	return "", fmt.Errorf("监听地址 %q 不是有效的 IP，只能写 IP（0.0.0.0 表示所有网卡）或 localhost", raw)
}

// ListenAddr is the value to hand net.Listen: the configured host and port.
func (c *Config) ListenAddr() string {
	host := c.Listen
	if host == "" {
		host = DefaultListen
	}
	return net.JoinHostPort(host, fmt.Sprint(c.Port))
}

// ListenIsLocal reports whether the server is bound to loopback only, which is
// what decides whether a LAN address is worth printing at startup.
func (c *Config) ListenIsLocal() bool {
	host := c.Listen
	if host == "" {
		host = DefaultListen
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// EmailVerificationRequired reports whether a new signup has to prove it owns
// its address. The mail server check matters: asking for a verification that
// can never arrive would leave the account unusable and the owner locked out.
func (c *Config) EmailVerificationRequired() bool {
	return c.Users.RequireEmail && c.MailEnabled()
}

// TurnstileEnabled reports whether requests must carry a valid CAPTCHA token.
// A half-filled configuration (enabled but missing a key) counts as off, so a
// typo can never lock everybody out of the sign-in page.
func (c *Config) TurnstileEnabled() bool {
	return c.Turnstile.Enabled && strings.TrimSpace(c.Turnstile.SiteKey) != "" && strings.TrimSpace(c.Turnstile.SecretKey) != ""
}

type TMDB struct {
	APIKey   string `json:"api_key"`
	Language string `json:"language"`
	// APIBase / ImgBase accept either a bare host ("https://api.themoviedb.org")
	// or a base that already carries the version prefix ("…/3"). The /3 and /t/p
	// prefixes are part of TMDB's protocol, so the client appends them when the
	// URL has no path of its own — a mirror mounted at the root keeps working.
	APIBase string `json:"api_base"`
	ImgBase string `json:"img_base"`
	// UseProxy routes TMDB API calls and poster/backdrop downloads through a
	// local proxy — required for api.themoviedb.org / image.tmdb.org from
	// mainland China.
	UseProxy bool   `json:"use_proxy"`
	Proxy    string `json:"proxy"`
}

// BGMTV is the Bangumi (bgm.tv) metadata source — the best Chinese-language
// source for anime titles, episode titles and air dates.
type BGMTV struct {
	// Token is an optional personal access token (next.bgm.tv/demo/access-token).
	// Public search/detail/episode endpoints work without it.
	Token   string `json:"token"`
	APIBase string `json:"api_base"`
	// UseProxy defaults to true: api.bgm.tv is frequently DNS-poisoned from
	// mainland China, so a local proxy is usually the only way to reach it.
	UseProxy bool   `json:"use_proxy"`
	Proxy    string `json:"proxy"`

	// RateLimit is the process-wide request budget for api.bgm.tv, in requests
	// per second, and RateBurst is the token bucket's burst. The official API
	// limits aggressively (429 with a long cooldown), and metadata scraping,
	// progress sync and cover downloads all share the same IP. Defaults: 1/s,
	// burst 3, matching the conservative practice of other Bangumi clients.
	RateLimit float64 `json:"rate_limit"`
	RateBurst int     `json:"rate_burst"`
	// RequestGapMS is the minimum spacing between two Bangumi requests. The
	// token bucket allows a burst; this pacer prevents those tokens from being
	// spent back to back. Defaults to 350ms (~2.8 req/s); lower it only when
	// the cloud budget (about 300 requests/minute/IP) is known to allow it.
	RequestGapMS int `json:"request_gap_ms"`

	// AnimeAutoComplete marks a subject as 看过 once every main episode has been
	// watched. Default off so the user can still mark completion and write a
	// comment themselves; when off, only episode cells are marked.
	AnimeAutoComplete bool `json:"anime_auto_complete"`
	// MovieAutoComplete marks a completed film as 看过 (rather than leaving it
	// at 在看). A movie has no episode cells, so this is its completion action.
	MovieAutoComplete bool `json:"movie_auto_complete"`
	// FavoriteMarkWatching mirrors local favorite changes onto Bangumi: a
	// favorited unfinished title goes to 在看, an unfavorited unfinished title
	// still in 在看 moves to 抛弃, and a finished title becomes 看过 in either
	// case. On by default; turning it off leaves local favorites purely local.
	FavoriteMarkWatching bool `json:"favorite_mark_watching"`
}

type Playback struct {
	ForceMode      string  `json:"force_mode"` // auto | direct | proxy | remux
	SegmentSeconds float64 `json:"segment_seconds"`
	// TranscodeHeight now only bounds a burned-in subtitle's output: the one
	// remaining path that re-encodes video. Ordinary playback never re-encodes.
	TranscodeHeight int `json:"transcode_height"`

	// ProbeSizeMB / ProbeAnalyzeSec bound how much of the source ffprobe pulls
	// before playback can be decided. The historical fixed 50MB/20s values cost
	// roughly 60MB per file, which on a cloud drive meant minutes of waiting
	// before the decision even came back (and every first play paid it again).
	// A small window resolves container/codecs for virtually all real files;
	// the deep values are still used as an automatic fallback when it doesn't.
	ProbeSizeMB     int `json:"probe_size_mb"`
	ProbeAnalyzeSec int `json:"probe_analyze_sec"`

	// PreProbeAfterScan warms the probe cache in the background after a library
	// scan, so opening a file is already decided. PreProbeMaxFiles caps how many
	// files one scan warms (0 = unlimited); PreProbeConcurrency bounds parallel
	// probes so the cloud drive is not hammered.
	PreProbeAfterScan   bool `json:"preprobe_after_scan"`
	PreProbeMaxFiles    int  `json:"preprobe_max_files"`
	PreProbeConcurrency int  `json:"preprobe_concurrency"`

	// AppleHEVCCopy lets Apple clients copy HEVC into MPEG-TS instead of
	// transcoding. It is OFF by default because Apple's HLS stack does not decode
	// HEVC carried in MPEG-TS: such a copy plays audio with no picture. Enable it
	// only on a device that has been verified to play HEVC-in-TS.
	AppleHEVCCopy bool `json:"apple_hevc_copy"`

	// HLSSessionPackager routes HEVC copy for Apple through one long-lived ffmpeg
	// that packages fMP4 HLS — the only form of copied HEVC Apple will play — so
	// copied HEVC needs no transcoding at all. It writes the packaged segments
	// under <data>/cache/hls for the life of a playback session, trading
	// temporary disk space for CPU. Off by default.
	HLSSessionPackager bool `json:"hls_session_packager"`

	// HLSCacheMB bounds the packaged-segment cache under <data>/cache/hls. A
	// session that finished the whole file is kept, so replaying that file needs
	// no packaging at all; the least recently used are evicted to stay inside this
	// budget, and nothing partial survives a restart. 0 turns the cache off, and
	// then a session's output is deleted as soon as it ends.
	HLSCacheMB int `json:"hls_cache_mb"`
}

// Emby controls the optional compatibility adapter, independently of the web UI.
type Emby struct {
	Enabled bool   `json:"enabled"`
	Name    string `json:"name"`
	Icon    string `json:"icon"`
}

func (e Emby) ServerName() string {
	if name := strings.TrimSpace(e.Name); name != "" {
		return name
	}
	return "DoriyaMedia"
}

// ValidateEmbyIcon only accepts client-accessible URLs, never executable schemes.
func ValidateEmbyIcon(icon string) error {
	if icon == "" {
		return nil
	}
	if strings.ContainsAny(icon, "\\\r\n\t") {
		return fmt.Errorf("Emby 图标地址不能包含反斜杠或控制字符")
	}
	u, err := url.Parse(icon)
	if err == nil && u.User == nil {
		if strings.HasPrefix(icon, "/") && !strings.HasPrefix(icon, "//") && u.Host == "" {
			return nil
		}
		if (u.Scheme == "http" || u.Scheme == "https") && u.Hostname() != "" {
			return nil
		}
	}
	return fmt.Errorf("Emby 图标必须是 HTTP(S) 图片地址或以 / 开头的站内路径")
}

type Config struct {
	Port int `json:"port"`
	// Listen is the host the HTTP server binds to for this run, without a port:
	// an IP literal ("127.0.0.1", "192.168.1.10") or "" for every interface.
	//
	// It is deliberately NOT persisted (json:"-"): which interface to bind is a
	// property of how the process is started — `serve -listen 127.0.0.1`, an env
	// var, a systemd unit — not of the installation. A saved value would outlive
	// the `-listen` that put it there and move the server at the next restart,
	// which is the one failure a reverse-proxy setup cannot afford.
	Listen          string    `json:"-"`
	DataDir         string    `json:"data_dir"`
	Secret          string    `json:"secret"`
	FFmpeg          string    `json:"ffmpeg"`
	FFProbe         string    `json:"ffprobe"`
	TMDB            TMDB      `json:"tmdb"`
	BGM             BGMTV     `json:"bgm"`
	Playback        Playback  `json:"playback"`
	Users           Users     `json:"users"`
	SMTP            SMTP      `json:"smtp"`
	Turnstile       Turnstile `json:"turnstile"`
	Emby            Emby      `json:"emby"`
	ScanConcurrency int       `json:"scan_concurrency"`
	DevWebDir       string    `json:"dev_web_dir"`
	// ExcludeKeywords is what a scan refuses to import, matched against each
	// file's name: release furniture (NCED, menus, previews…) and anything else
	// the user wants kept out of the library. A library that keeps its own list
	// replaces this one.
	//
	// It starts empty: which words mean "not an episode" depends on the
	// collection, and a wrong guess silently drops whole shows. Both lists are
	// the user's to fill.
	ExcludeKeywords []string `json:"exclude_keywords"`
	// ExcludeFolders is the same idea one level up: a folder whose own name
	// matches one of these is skipped whole, at any depth below the library's
	// root. Nothing inside it is listed, imported or probed.
	ExcludeFolders []string `json:"exclude_folders"`
	// FileBrowser decides who sees the raw file browser: FileBrowserAll,
	// FileBrowserAdmin (default) or FileBrowserOff. It governs the 文件 entry
	// points and the /api/sources, /api/browse and /api/browseplay endpoints.
	FileBrowser string `json:"file_browser"`
}

// legacyExcludeKeywords is the stock file-name list older builds wrote into every
// config file. It is a constant of the past, not a default: a fresh install now
// starts with both lists empty, because which words mean "not an episode" depends
// on the collection and a wrong guess silently drops whole shows.
var legacyExcludeKeywords = []string{
	"ncop", "nced", "nc-op", "nc-ed", "creditless", "menu", "preview", "trailer", "sample", "pv", "cm", "sp",
}

// dropLegacyExcludeDefaults empties a keyword list that is still exactly the list
// older builds shipped. A list with even one word changed is the user's, and is
// kept as it is.
func (c *Config) dropLegacyExcludeDefaults() {
	if len(c.ExcludeKeywords) != len(legacyExcludeKeywords) {
		return
	}
	for i, k := range legacyExcludeKeywords {
		if !strings.EqualFold(strings.TrimSpace(c.ExcludeKeywords[i]), k) {
			return
		}
	}
	c.ExcludeKeywords = []string{}
}

// RegistrationAllowed reports whether visitors may create their own account,
// either immediately or pending an admin's approval.
func (c *Config) RegistrationAllowed() bool {
	return c.Users.Registration == RegistrationOpen || c.Users.Registration == RegistrationApproval
}

// FileBrowserAccessible reports whether the file browser itself may be opened.
// "all" opens it to everyone; "off" closes it even for an admin; anything else
// (including an unset value) means administrators only.
func (c *Config) FileBrowserAccessible(admin bool) bool {
	switch c.FileBrowser {
	case FileBrowserAll:
		return true
	case FileBrowserOff:
		return false
	default:
		return admin
	}
}

// FileBrowserListed reports whether the 文件 entry points should be shown at all
// for the given role: a viewer sees them only in "all" mode, an admin in "all"
// and "admin" modes but never when the feature is off.
func (c *Config) FileBrowserListed(admin bool) bool {
	switch c.FileBrowser {
	case FileBrowserOff:
		return false
	case FileBrowserAll:
		return true
	default:
		return admin
	}
}

func Defaults() *Config {
	return &Config{
		Port:    5666,
		Listen:  DefaultListen,
		DataDir: "data",
		Secret:  randomSecret(),
		FFmpeg:  "ffmpeg",
		FFProbe: "ffprobe",
		TMDB: TMDB{
			Language: "zh-CN",
			APIBase:  "https://api.themoviedb.org",
			ImgBase:  "https://image.tmdb.org",
			Proxy:    DefaultTMDBProxy,
		},
		BGM: BGMTV{
			APIBase:              "https://api.bgm.tv",
			UseProxy:             true,
			Proxy:                DefaultTMDBProxy,
			RateLimit:            1,
			RateBurst:            3,
			RequestGapMS:         350,
			AnimeAutoComplete:    false,
			MovieAutoComplete:    true,
			FavoriteMarkWatching: true,
		},
		Playback: Playback{
			ForceMode:           "auto",
			SegmentSeconds:      4,
			TranscodeHeight:     1080,
			ProbeSizeMB:         8,
			ProbeAnalyzeSec:     4,
			PreProbeAfterScan:   true,
			PreProbeMaxFiles:    100,
			PreProbeConcurrency: 1,
			HLSCacheMB:          2048,
		},
		Users: Users{
			Registration: RegistrationOpen,
			MinPassword:  DefaultMinPassword,
		},
		SMTP: SMTP{
			Port:       587,
			Encryption: SMTPStartTLS,
			FromName:   "DoriyaMedia",
		},
		Turnstile: Turnstile{
			UseProxy: true,
			Proxy:    DefaultTMDBProxy,
		},
		Emby:            Emby{Enabled: true, Name: "DoriyaMedia"},
		ScanConcurrency: 4,
		ExcludeKeywords: []string{},
		ExcludeFolders:  []string{},
		FileBrowser:     FileBrowserAdmin,
	}
}

func Load(path string) (*Config, error) {
	cfg := Defaults()
	raw, err := os.ReadFile(path)
	if err == nil {
		if err := json.Unmarshal(raw, cfg); err != nil {
			return nil, err
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	cfg.normalize()
	if err := ValidateEmbyIcon(cfg.Emby.Icon); err != nil {
		return nil, err
	}
	if err := cfg.Save(path); err != nil {
		return nil, err
	}
	return cfg, nil
}

func (c *Config) normalize() {
	c.Emby.Name = c.Emby.ServerName()
	c.Emby.Icon = strings.TrimSpace(c.Emby.Icon)
	if c.Port <= 0 || c.Port > 65535 {
		c.Port = 5666
	}
	if c.Listen == "" {
		c.Listen = DefaultListen
	}
	if c.DataDir == "" {
		c.DataDir = "data"
	}
	if c.Secret == "" {
		c.Secret = randomSecret()
	}
	if c.TMDB.Language == "" {
		c.TMDB.Language = "zh-CN"
	}
	if c.TMDB.APIBase == "" {
		c.TMDB.APIBase = "https://api.themoviedb.org"
	}
	if c.TMDB.ImgBase == "" {
		c.TMDB.ImgBase = "https://image.tmdb.org"
	}
	// Trailing slashes are noise: the client joins bases with its own separator,
	// and "…/3/" would otherwise produce "…/3//search/movie".
	c.TMDB.APIBase = strings.TrimRight(strings.TrimSpace(c.TMDB.APIBase), "/")
	c.TMDB.ImgBase = strings.TrimRight(strings.TrimSpace(c.TMDB.ImgBase), "/")
	if c.TMDB.Proxy == "" {
		c.TMDB.Proxy = DefaultTMDBProxy
	}
	if c.BGM.APIBase == "" {
		c.BGM.APIBase = "https://api.bgm.tv"
	}
	c.BGM.APIBase = strings.TrimRight(strings.TrimSpace(c.BGM.APIBase), "/")
	if c.BGM.Proxy == "" {
		c.BGM.Proxy = DefaultTMDBProxy
	}
	if c.BGM.RateLimit <= 0 || math.IsNaN(c.BGM.RateLimit) || math.IsInf(c.BGM.RateLimit, 0) {
		c.BGM.RateLimit = 1
	}
	if c.BGM.RateLimit > 10 {
		c.BGM.RateLimit = 10
	}
	if c.BGM.RateBurst <= 0 {
		c.BGM.RateBurst = 3
	}
	if c.BGM.RateBurst > 20 {
		c.BGM.RateBurst = 20
	}
	if c.BGM.RequestGapMS <= 0 {
		c.BGM.RequestGapMS = 350
	}
	if c.BGM.RequestGapMS < 50 {
		c.BGM.RequestGapMS = 50
	}
	if c.BGM.RequestGapMS > 5000 {
		c.BGM.RequestGapMS = 5000
	}
	if c.Playback.ForceMode == "" {
		c.Playback.ForceMode = "auto"
	}
	if c.Playback.SegmentSeconds <= 0 {
		c.Playback.SegmentSeconds = 4
	}
	if c.Playback.TranscodeHeight <= 0 {
		c.Playback.TranscodeHeight = 1080
	}
	if c.Playback.ProbeSizeMB <= 0 {
		c.Playback.ProbeSizeMB = 8
	}
	if c.Playback.ProbeSizeMB > 512 {
		c.Playback.ProbeSizeMB = 512
	}
	if c.Playback.ProbeAnalyzeSec <= 0 {
		c.Playback.ProbeAnalyzeSec = 4
	}
	if c.Playback.ProbeAnalyzeSec > 120 {
		c.Playback.ProbeAnalyzeSec = 120
	}
	if c.Playback.PreProbeMaxFiles < 0 {
		c.Playback.PreProbeMaxFiles = 0
	}
	if c.Playback.PreProbeConcurrency <= 0 {
		c.Playback.PreProbeConcurrency = 1
	}
	if c.Playback.PreProbeConcurrency > 8 {
		c.Playback.PreProbeConcurrency = 8
	}
	// The cache budget is in MB; an unset value gets the default rather than
	// silently disabling the cache, and a negative one means "off".
	if c.Playback.HLSCacheMB < 0 {
		c.Playback.HLSCacheMB = 0
	}
	if c.Playback.HLSCacheMB > 102400 {
		c.Playback.HLSCacheMB = 102400
	}
	if c.ScanConcurrency <= 0 {
		c.ScanConcurrency = 4
	}
	// An unknown registration mode would silently lock people out of a server
	// whose owner meant to leave signup on, so it falls back to the default.
	switch c.Users.Registration {
	case RegistrationOpen, RegistrationApproval, RegistrationClosed:
	default:
		c.Users.Registration = RegistrationOpen
	}
	// Same rule for file-browser visibility: an unknown value falls back to the
	// safe default (administrators only) rather than exposing the browser to
	// everyone.
	switch c.FileBrowser {
	case FileBrowserAll, FileBrowserAdmin, FileBrowserOff:
	default:
		c.FileBrowser = FileBrowserAdmin
	}
	if c.Users.MinPassword < DefaultMinPassword {
		c.Users.MinPassword = DefaultMinPassword
	}
	if c.Users.MinPassword > 128 {
		c.Users.MinPassword = 128
	}
	// Both exclusion lists are the user's, and they start empty. A config file
	// written by an older build still carries the stock keyword list it used to
	// ship with; clearing it is what "no defaults" means, but only when it is
	// still exactly that list — anything the user touched is left alone.
	c.dropLegacyExcludeDefaults()
	// A link in an email has to be absolute, so a base URL that ends in a slash
	// would produce "//verify-email" — harmless in a browser, ugly in a mail
	// client, and easy to prevent here.
	c.Users.BaseURL = strings.TrimRight(strings.TrimSpace(c.Users.BaseURL), "/")

	if strings.TrimSpace(c.SMTP.Host) != "" {
		c.SMTP.Host = strings.TrimSpace(c.SMTP.Host)
		switch c.SMTP.Encryption {
		case SMTPStartTLS, SMTPImplicitTLS, SMTPNone:
		default:
			c.SMTP.Encryption = SMTPStartTLS
		}
		if c.SMTP.Port <= 0 || c.SMTP.Port > 65535 {
			// The usual port for the chosen mode, so filling in only the host
			// still works.
			if c.SMTP.Encryption == SMTPImplicitTLS {
				c.SMTP.Port = 465
			} else {
				c.SMTP.Port = 587
			}
		}
		if strings.TrimSpace(c.SMTP.From) == "" {
			c.SMTP.From = c.SMTP.Username
		}
		if strings.TrimSpace(c.SMTP.FromName) == "" {
			c.SMTP.FromName = "DoriyaMedia"
		}
	}
	if c.Turnstile.Proxy == "" {
		c.Turnstile.Proxy = DefaultTMDBProxy
	}
	if c.FFmpeg == "" {
		c.FFmpeg = "ffmpeg"
	}
	if c.FFProbe == "" {
		c.FFProbe = "ffprobe"
	}
}

func (c *Config) Save(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	// config.json contains the session secret, SMTP password and API keys. The
	// owner needs read/write; no other local account needs either. The chmod is
	// also applied to an existing file, because WriteFile only uses the mode
	// when it creates one.
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		return err
	}
	return os.Chmod(path, 0o600)
}

func (c *Config) Abs() string {
	if filepath.IsAbs(c.DataDir) {
		return c.DataDir
	}
	wd, _ := os.Getwd()
	return filepath.Join(wd, c.DataDir)
}

func (c *Config) DBPath() string    { return filepath.Join(c.Abs(), "doriyamedia.db") }
func (c *Config) SitePath() string  { return filepath.Join(c.Abs(), "site.json") }
func (c *Config) ImagesDir() string { return filepath.Join(c.Abs(), "images") }
func (c *Config) LogsDir() string   { return filepath.Join(c.Abs(), "logs") }

func randomSecret() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

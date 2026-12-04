package media

import (
	"fmt"
	"strings"
)

// ClientKind is the playback capability class of the requesting client.
type ClientKind string

const (
	ClientSafari  ClientKind = "safari"  // iOS/iPadOS/macOS Safari — native AVPlayer, no MSE
	ClientChrome  ClientKind = "chrome"  // Chrome/Edge/Chromium-based + Android — MSE available
	ClientFirefox ClientKind = "firefox" // no HEVC
)

// ClientCaps is what a client measured about its own playback stack, rather
// than what its User-Agent implies. A browser answers by asking MediaSource and
// its own <video> element about concrete codec strings: whether a given machine
// has, say, a hardware HEVC decoder is a property of the OS and the hardware,
// not of the browser's name, and the per-family tables below can only guess.
//
// A report is trusted as written. When Complete is set, the client measured its
// video, audio and container support and the three sets are the whole answer;
// when it is not set, the client only vouched for a codec or two (an older page)
// and those are used to widen the family tables without narrowing them.
type ClientCaps struct {
	// Complete is the client's own statement that Video/Audio/Containers are the
	// whole answer for it, not a single codec it happened to check.
	Complete bool
	// Video / Audio are ffprobe codec names the client can decode. "h264hi10p"
	// names 10-bit H.264, which has no separate ffprobe name but needs one.
	Video map[string]bool
	Audio map[string]bool
	// Containers are the container families the client can demux straight from a
	// progressive URL: "mp4", "webm", "mkv".
	Containers map[string]bool
}

// videoOK reports whether the client can decode a video codec (an ffprobe name,
// or "h264hi10p" for 10-bit H.264). A complete report stands alone; a partial
// one only ever widens the family's table.
func (c ClientCaps) videoOK(client ClientKind, codec string) bool {
	if codec == "" {
		return false
	}
	if c.Complete {
		return c.Video[codec]
	}
	return familyVideo(client)[codec] || c.Video[codec]
}

// audioOK is videoOK for audio.
func (c ClientCaps) audioOK(client ClientKind, codec string) bool {
	if codec == "" {
		return true // a file with no audio needs no decoder
	}
	if c.Complete {
		return c.Audio[codec]
	}
	return familyAudio(client)[codec] || c.Audio[codec]
}

// containerOK reports whether the client can demux a container family ("mp4",
// "webm", "mkv").
//
// Unlike the codec checks this never narrows to a complete report: whether a
// browser demuxes Matroska is a property of the browser family (Chromium does,
// Safari and Firefox do not), and the element's own canPlayType often answers a
// false negative for it — Chromium demuxes MKV in <video> without advertising
// the type. So the family table stands and the client's report can only widen
// it. An empty (unknown) family is never a match; callers treat that as
// "cannot tell" and fall back to the extension.
func (c ClientCaps) containerOK(client ClientKind, family string) bool {
	if family == "" {
		return false
	}
	return familyContainers(client)[family] || c.Containers[family]
}

// DetectClient maps a User-Agent to a capability class.
func DetectClient(ua string) ClientKind {
	ua = strings.ToLower(ua)
	isIOS := strings.Contains(ua, "iphone") || strings.Contains(ua, "ipad") || strings.Contains(ua, "ipod") ||
		(strings.Contains(ua, "macintosh") && strings.Contains(ua, "touch"))
	if isIOS {
		return ClientSafari
	}
	isSafariDesktop := strings.Contains(ua, "safari") && !strings.Contains(ua, "chrome") &&
		!strings.Contains(ua, "chromium") && !strings.Contains(ua, "edg") && !strings.Contains(ua, "opr")
	if isSafariDesktop {
		return ClientSafari
	}
	if strings.Contains(ua, "firefox") {
		return ClientFirefox
	}
	return ClientChrome
}

// Decision is the playback plan for one file on one client.
//
// Mode is one of:
//
//	direct      — 302 to the source's own URL; nothing touches this server
//	proxy       — the same bytes streamed through this server
//	remux       — video stream copied into HLS (audio re-encoded when needed)
//	unsupported — nothing here can play it: the video codec has no decoding path
//	              on this client, and re-encoding the video on the fly is
//	              deliberately not offered. A realtime H.264 encode that cannot
//	              keep up is worse than an honest refusal — it burns the CPU and
//	              still leaves the viewer watching a spinner. URL stays empty and
//	              Reason says why, so the player can explain itself.
type Decision struct {
	Mode       string  `json:"mode"` // direct | proxy | remux | unsupported
	Kind       string  `json:"kind"` // mp4 | hls
	URL        string  `json:"url,omitempty"`
	MimeType   string  `json:"mime_type,omitempty"`
	Reason     string  `json:"reason"`
	Duration   float64 `json:"duration,omitempty"`
	VideoCodec string  `json:"video_codec,omitempty"`
	AudioCodec string  `json:"audio_codec,omitempty"`
	VideoIndex int     `json:"video_index"`
	AudioIndex int     `json:"audio_index"`
	Container  string  `json:"container,omitempty"`
	Resolution string  `json:"resolution,omitempty"`

	// Alternates are fallback strategies the client may auto-try when the
	// primary one fails, in the order they should be tried. Only strategies that
	// can work for this client are listed — see fallbackPlan.
	Alternates []DecisionAlt `json:"alternates,omitempty"`
}

// DecisionAlt is one fallback playback strategy. Decide fills in the Mode; the
// API layer adds the URL, because building a signed link is its job, not the
// decision engine's.
type DecisionAlt struct {
	Mode     string `json:"mode"`
	URL      string `json:"url"`
	MimeType string `json:"mime_type,omitempty"`
}

// The per-family tables are the fallback for a client that did not measure
// itself. They are deliberately broad — a modern browser of each family plays
// all of these — because a *complete* client report (see ClientCaps) overrides
// them entirely; these only matter for a page too old to have sent one, and a
// table that was too narrow there would refuse files that actually play.
var (
	safariVideo  = map[string]bool{"h264": true, "hevc": true, "av1": true}
	safariAudio  = map[string]bool{"aac": true, "mp3": true, "flac": true, "alac": true}
	chromeVideo  = map[string]bool{"h264": true, "hevc": true, "av1": true, "vp9": true, "vp8": true}
	chromeAudio  = map[string]bool{"aac": true, "mp3": true, "opus": true, "vorbis": true, "flac": true}
	firefoxVideo = map[string]bool{"h264": true, "vp9": true, "vp8": true, "av1": true}
	firefoxAudio = map[string]bool{"aac": true, "mp3": true, "opus": true, "vorbis": true, "flac": true}

	// Container families each client family can demux from a progressive URL.
	safariContainers  = map[string]bool{"mp4": true}
	chromeContainers  = map[string]bool{"mp4": true, "webm": true, "mkv": true}
	firefoxContainers = map[string]bool{"mp4": true, "webm": true}
)

func familyVideo(client ClientKind) map[string]bool {
	switch client {
	case ClientSafari:
		return safariVideo
	case ClientFirefox:
		return firefoxVideo
	default:
		return chromeVideo
	}
}

func familyAudio(client ClientKind) map[string]bool {
	switch client {
	case ClientSafari:
		return safariAudio
	case ClientFirefox:
		return firefoxAudio
	default:
		return chromeAudio
	}
}

func familyContainers(client ClientKind) map[string]bool {
	switch client {
	case ClientSafari:
		return safariContainers
	case ClientFirefox:
		return firefoxContainers
	default:
		return chromeContainers
	}
}

// mp4-family tokens as reported by ffprobe format_name
var mp4Family = map[string]bool{"mov": true, "mp4": true, "m4a": true, "m4v": true, "mj2": true, "3gp": true, "3g2": true}

func containerTokens(formatName string) []string {
	parts := strings.Split(formatName, ",")
	var out []string
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

// containerFamily maps an ffprobe format_name to the family the client tables
// are keyed on — "mp4", "webm" or "mkv" — or "" when it names none of them.
//
// ffprobe's shallow window (-probesize/-analyzeduration) can return the stream
// list of a cold cloud file while format_name is still empty — that field lives
// in the moov box, which a short read may not reach. Callers must not read that
// as "unsupported": a container is only rejected when it is positively known to
// be something the client cannot demux, and the extension is the fallback then
// (see extFamily). Deciding from a missing format_name turned such a file into an
// HLS remux on the first play and a direct play on the second, purely because
// the source had warmed up by then.
func containerFamily(formatName string) string {
	// ffprobe names a WebM file "matroska,webm" and an MKV "matroska"; the plain
	// "webm" token is the one that tells them apart, so it is looked for over the
	// whole list rather than decided by the first token seen.
	mp4, webm, mkv := false, false, false
	for _, t := range containerTokens(formatName) {
		switch {
		case t == "webm":
			webm = true
		case mp4Family[t]:
			mp4 = true
		case t == "matroska":
			mkv = true
		}
	}
	switch {
	case mp4:
		return "mp4"
	case webm:
		return "webm"
	case mkv:
		return "mkv"
	}
	return ""
}

// extFamily maps a file extension to the same families, for when the probe could
// not name the container.
func extFamily(ext string) string {
	switch ext {
	case ".mp4", ".m4v", ".mov", ".m4a", ".3gp", ".3g2":
		return "mp4"
	case ".webm":
		return "webm"
	case ".mkv":
		return "mkv"
	}
	return ""
}

// containerLabel spells a family for the reason shown to the viewer.
func containerLabel(family string) string {
	switch family {
	case "mp4":
		return "MP4"
	case "webm":
		return "WebM"
	case "mkv":
		return "MKV"
	}
	return family
}

// extOf returns lowercase extension (with dot) of a path/URL.
func extOf(path string) string {
	p := path
	if i := strings.IndexAny(p, "?#"); i >= 0 {
		p = p[:i]
	}
	if i := strings.LastIndex(p, "."); i >= 0 && i > strings.LastIndex(p, "/") {
		return strings.ToLower(p[i:])
	}
	return ""
}

// containerUndecided reports that ffprobe could not name the container. Callers
// must not read that as "unsupported": see containerFamily.
func containerUndecided(formatName string) bool {
	return strings.TrimSpace(formatName) == ""
}

// videoCodecKey is the codec token the client reports and the decision compares
// against: ffprobe's name, except that 10-bit H.264 (Hi10P) gets its own key
// because no consumer hardware path decodes it and every "h264" report would
// otherwise look like a yes.
func videoCodecKey(v *ProbeStream) string {
	if v == nil {
		return ""
	}
	if v.CodecName == "h264" && strings.Contains(strings.ToLower(v.Profile), "10") {
		return "h264hi10p"
	}
	return v.CodecName
}

// CanDirectPlay checks whether the probe is playable natively by the client
// straight from a progressive URL (no server-side work).
//
// caps is what the client measured about itself: the codecs and containers its
// own playback stack handles, so a machine with (or without) a hardware decoder
// is answered from what it actually reported rather than from its browser's
// name. A complete report replaces the per-family tables; a partial one only
// widens them; an empty one leaves them exactly as they were, so an older client
// changes nothing.
func CanDirectPlay(probe *Probe, path string, client ClientKind, caps ClientCaps) (bool, string) {
	if probe == nil || probe.Video() == nil {
		return false, "无法识别视频流"
	}
	ext := extOf(path)

	// The container's family, from ffprobe when it named one and from the
	// extension when it could not. An undecided container is not an unsupported
	// one — a shallow probe of a cold cloud file returns the streams while
	// format_name is still empty — so the extension is the honest fallback, and
	// only a family positively known to be unsupported is refused.
	family := containerFamily(probe.Format.FormatName)
	if family == "" {
		family = extFamily(ext)
	}
	if family == "" {
		return false, "容器未知,且扩展名不足以判断能否直连"
	}
	if !caps.containerOK(client, family) {
		return false, "容器 " + containerLabel(family) + " 不支持直连"
	}

	v := probe.Video()

	// Dolby Vision Profile 5 is a cross-compatible base layer no progressive
	// player decodes from the file's own sample entry; it needs a remux. This is
	// a property of the stream, so it holds whatever the client reported.
	if v.CodecName == "hevc" && v.DVProfile() == 5 {
		return false, "杜比视界 Profile 5 需转封装"
	}

	if !caps.videoOK(client, videoCodecKey(v)) {
		return false, fmt.Sprintf("视频编码 %s 不支持直连", strings.ToUpper(v.CodecName))
	}

	// Safari will not take a hev1 sample entry in a progressive file, only hvc1.
	// This is a fact about the file, not about the machine, so it holds whatever
	// the client reported: the client's own probe only ever asked about hvc1, so
	// a "hevc: yes" says nothing about hev1.
	if client == ClientSafari && v.CodecName == "hevc" &&
		strings.EqualFold(v.CodecTagString, "hev1") {
		return false, "HEVC 编码标签为 hev1,Safari 需要 hvc1"
	}

	if a := firstAudio(probe); a != nil {
		if !caps.audioOK(client, a.CodecName) {
			return false, "音频 " + strings.ToUpper(a.CodecName) + " 不支持直连"
		}
	}
	return true, ""
}

// hlsVideoCopyOK reports whether the video stream may be *copied* into the
// HLS output and still be decoded by this client's playback stack.
//
// hls.js (Chrome/Edge/Firefox via MSE) cannot demux HEVC from MPEG-TS at all,
// and Hi10P H.264 is undecodable by consumer hardware paths — both need a real
// transcode to H.264.
//
// HEVC for Apple is gated on appleHEVCCopy because Apple's HLS stack does not
// decode HEVC carried in MPEG-TS: the copy plays audio with no picture at all.
// With the session packager on, the copy is fMP4 with an hvc1 sample entry, which
// is what Apple actually wants — and what a browser may support too, which is why
// an MSE client is allowed to copy HEVC when it says its MediaSource handles it.
// Without that report the safe answer stays "cannot play here" for non-Apple
// clients; Apple keeps its server-side flag until the client measures itself.
func hlsVideoCopyOK(v *ProbeStream, client ClientKind, appleHEVCCopy bool, caps ClientCaps) bool {
	if v == nil {
		return false
	}
	switch v.CodecName {
	case "h264":
		// "High 10" / "Main 10" profiles are 10-bit (key "h264hi10p") — not
		// playable via MSE, and not worth copying for anyone.
		if videoCodecKey(v) != "h264" {
			return false
		}
		return caps.videoOK(client, "h264")
	case "hevc":
		if client == ClientSafari {
			// A Safari client that measured itself and answered "no HEVC" is
			// believed; otherwise the server-side device flag decides.
			if caps.Complete && !caps.Video["hevc"] {
				return false
			}
			return appleHEVCCopy
		}
		// Other clients copy HEVC fMP4 only if their own stack handles it.
		return caps.videoOK(client, "hevc")
	}
	return false
}

// hevcCopyBlockedForApple reports the one case where the video *could* be copied
// but Apple's player will not decode it, so the caller can explain itself
// instead of silently transcoding.
func hevcCopyBlockedForApple(v *ProbeStream, client ClientKind, appleHEVCCopy bool) bool {
	return v != nil && v.CodecName == "hevc" && client == ClientSafari && !appleHEVCCopy
}

// unsupported records a file this client cannot play, carrying the reason the
// player shows the viewer. Kind stays empty: there is no stream to attach.
func unsupported(d *Decision, why string) *Decision {
	d.Mode, d.Kind, d.Reason = "unsupported", "", why
	return d
}

func firstAudio(p *Probe) *ProbeStream {
	streams := p.AudioStreams()
	if len(streams) > 0 {
		return streams[0]
	}
	return nil
}

// DecideOptions carries the inputs to a decision that are not properties of the
// file itself.
type DecideOptions struct {
	// Force is the user's manual override: "" | direct | proxy | remux | transcode.
	Force string
	// HasDirect: the source driver can produce a 302-able URL.
	HasDirect bool
	// DirectHeaders: required headers for the direct link (non-empty means the
	// browser cannot fetch it and we must not 302).
	DirectHeaders map[string]string
	// AppleHEVCCopy allows copying HEVC into MPEG-TS for Apple clients. Off by
	// default: Apple's HLS stack does not decode HEVC from MPEG-TS, so such a
	// stream plays audio with no picture. Turn it on only for a device verified
	// to play HEVC-in-TS. A Safari client that measured itself overrides it.
	AppleHEVCCopy bool
	// Caps is what the client measured about its own playback stack (video and
	// audio codecs, container families). It replaces the per-family tables when
	// Complete, widens them when partial, and leaves them alone when zero.
	Caps ClientCaps
	// MultiPart marks a file whose media is several upstream streams that have
	// to be muxed together (bilibili DASH: the picture and the sound live at two
	// URLs). Direct play and proxying are both impossible for such a file — the
	// single URL a client could be pointed at carries the video only, so either
	// mode plays a silent picture — which leaves a server-side remux as the one
	// honest offer.
	MultiPart bool
}

// Decide produces the playback plan: what to play first, and which strategies are
// worth falling back to if that fails on this client.
func Decide(probe *Probe, path string, client ClientKind, opts DecideOptions) *Decision {
	d := decide(probe, path, client, opts)
	if probe != nil {
		for _, m := range fallbackPlan(probe, path, client, opts, d) {
			// Only the strategy is decided here; the API layer turns each one
			// into a signed URL.
			d.Alternates = append(d.Alternates, DecisionAlt{Mode: m})
		}
	}
	return d
}

// canDirectPlay is the decision's view of CanDirectPlay: the client's measured
// capabilities are already inside CanDirectPlay, so this only forwards.
func canDirectPlay(probe *Probe, path string, client ClientKind, opts DecideOptions) (bool, string) {
	return CanDirectPlay(probe, path, client, opts.Caps)
}

// fallbackPlan lists the strategies a client may try after the primary one fails,
// cheapest first, and only those that could actually work for this client:
//
//	direct   the same bytes over the source's own URL  — only if the client can
//	                                                      natively play the file
//	proxy    the same bytes through this server        — same condition; this is a
//	                                                      transport fallback, not a
//	                                                      codec one
//	remux    video stream copied into HLS              — only if the client's own
//	                                                      stack can decode the copy
//
// Re-encoding is absent on purpose: it is not a fallback but a different (and
// expensive) promise, and a server that cannot encode in realtime would only
// make the viewer wait for a stream that never arrives.
//
// The filtering is the point. Offering "direct" for a file the client cannot
// play is not a fallback but a guaranteed dead end, and it is reached precisely
// when the viewer is already waiting: a slow first segment used to look like a
// failure, and the chain answered with a 302 to a Matroska file on iOS — the one
// thing that client can never open.
func fallbackPlan(probe *Probe, path string, client ClientKind, opts DecideOptions, primary *Decision) []string {
	var out []string
	canDirect, _ := canDirectPlay(probe, path, client, opts)
	// A multi-stream source has no single URL to fall back to: offering direct or
	// proxy would only trade one failed attempt for another, both of them silent.
	if canDirect && !opts.MultiPart {
		if opts.HasDirect && len(opts.DirectHeaders) == 0 && primary.Mode != "direct" {
			out = append(out, "direct")
		}
		if primary.Mode != "proxy" {
			out = append(out, "proxy")
		}
	}
	if primary.Mode != "remux" && hlsVideoCopyOK(probe.Video(), client, opts.AppleHEVCCopy, opts.Caps) {
		out = append(out, "remux")
	}
	return out
}

// decide is the decision proper: the single strategy to start with.
func decide(probe *Probe, path string, client ClientKind, opts DecideOptions) *Decision {
	force := opts.Force
	hasDirect := opts.HasDirect
	directHeaders := opts.DirectHeaders
	d := &Decision{VideoIndex: -1, AudioIndex: -1}
	if probe == nil {
		return unsupported(d, "无法探测媒体信息,无法判断这个文件能不能播")
	}
	v := probe.Video()
	if v != nil {
		d.VideoIndex = v.Index
		d.VideoCodec = v.CodecName
		d.Resolution = fmt.Sprintf("%dx%d", v.Width, v.Height)
	}
	if a := firstAudio(probe); a != nil {
		d.AudioIndex = a.Index
		d.AudioCodec = a.CodecName
	}
	d.Duration = probe.Duration()
	d.Container = probe.Format.FormatName

	if force == "direct" {
		if hasDirect && len(directHeaders) == 0 {
			d.Mode, d.Kind, d.Reason = "direct", "mp4", "手动指定直连"
		} else {
			d.Mode, d.Kind, d.Reason = "proxy", "mp4", "手动指定直连但源不支持,退化为代理"
		}
		return d
	}
	if force == "proxy" {
		d.Mode, d.Kind, d.Reason = "proxy", "mp4", "手动指定代理"
		return d
	}
	// "transcode" is not honoured any more — not even as an override. A client
	// still asking for it (an old bookmark, a stale page) lands on the automatic
	// decision below, which never re-encodes either.
	if force == "remux" {
		// A remux only copies the video stream, which is only useful when this
		// client can actually decode what gets copied. For a codec it cannot
		// (AV1 / VP9 / MPEG-2 / 10-bit H.264 …) the copy would play audio over a
		// black picture — and with video re-encoding off the table, the honest
		// answer is that this file cannot be played here at all.
		if hlsVideoCopyOK(v, client, opts.AppleHEVCCopy, opts.Caps) {
			d.Mode, d.Kind, d.Reason = "remux", "hls", "手动指定转封装"
			return d
		}
		if hevcCopyBlockedForApple(v, client, opts.AppleHEVCCopy) {
			return unsupported(d, "手动指定转封装,但 Apple 不解码 MPEG-TS 里的 HEVC(只有声音没有画面);转码已禁用,无法播放")
		}
		codec := "该视频编码"
		if v != nil && v.CodecName != "" {
			codec = strings.ToUpper(v.CodecName)
		}
		return unsupported(d, fmt.Sprintf("手动指定转封装,但 %s 无法被本机解码(只有声音没有画面);转码已禁用,无法播放", codec))
	}

	can, why := canDirectPlay(probe, path, client, opts)
	if opts.MultiPart {
		// The source publishes the picture and the sound separately, so there is
		// no URL to play directly and no URL to proxy: both would give the client
		// a video-only stream. Muxing them is the only mode that can work, and
		// the client still has to be able to decode the copy.
		if hlsVideoCopyOK(v, client, opts.AppleHEVCCopy, opts.Caps) {
			d.Mode, d.Kind = "remux", "hls"
			d.Reason = "源的音视频是两条流(DASH),服务端合流为 HLS(视频流直拷)"
			return d
		}
		if hevcCopyBlockedForApple(v, client, opts.AppleHEVCCopy) {
			return unsupported(d, "源的音视频是两条流(DASH),需服务端合流,但 Apple 不解码 MPEG-TS 里的 HEVC(只有声音没有画面);转码已禁用,无法播放")
		}
		codec := "该视频编码"
		if v != nil && v.CodecName != "" {
			codec = strings.ToUpper(v.CodecName)
		}
		return unsupported(d, fmt.Sprintf("源的音视频是两条流(DASH),需服务端合流,但 %s 无法被本机解码(只有声音没有画面);转码已禁用,无法播放", codec))
	}
	if can {
		if hasDirect && len(directHeaders) == 0 {
			d.Mode, d.Kind, d.Reason = "direct", "mp4", "客户端原生支持,302 直连"
		} else {
			d.Mode, d.Kind, d.Reason = "proxy", "mp4", "客户端原生支持,源不支持 302,走代理"
		}
		return d
	}

	// Video copy is only possible when the client's HLS stack can actually
	// decode the copied stream; without that there is nothing left to offer.
	if hlsVideoCopyOK(v, client, opts.AppleHEVCCopy, opts.Caps) {
		d.Mode, d.Kind = "remux", "hls"
		d.Reason = why + " → HLS 转封装(视频流直拷)"
		return d
	}
	if hevcCopyBlockedForApple(v, client, opts.AppleHEVCCopy) {
		return unsupported(d, why+" → Apple 不解码 MPEG-TS 里的 HEVC(直拷会只有声音没有画面);转码已禁用,无法播放")
	}
	return unsupported(d, why+" → 需要把视频重新编码才能播,而转码已禁用")
}

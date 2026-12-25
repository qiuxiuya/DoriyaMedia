package source

import (
	"encoding/base64"
	"strings"

	"doriyamedia/internal/ua"
)

// basicAuth builds an HTTP Basic authorization header value.
func basicAuth(user, pass string) string {
	return base64.StdEncoding.EncodeToString([]byte(user + ":" + pass))
}

// ensureDefaultUA adds the browser User-Agent when a driver's response headers
// did not supply one, so ffmpeg/ffprobe see the same UA as the API requests.
func ensureDefaultUA(headers map[string]string) map[string]string {
	if headers == nil {
		headers = make(map[string]string)
	}
	for k := range headers {
		if strings.EqualFold(k, "User-Agent") {
			return headers
		}
	}
	headers["User-Agent"] = ua.Browser
	return headers
}

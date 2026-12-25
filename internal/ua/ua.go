// Package ua holds the User-Agent shared by outgoing HTTP requests.
package ua

// Browser is the single User-Agent sent to upstream services. Several public
// providers reject unfamiliar clients or expect a browser-like identifier.
const Browser = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/126.0.0.0 Safari/537.36"

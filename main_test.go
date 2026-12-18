package main

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func tinyPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.RGBA{R: 83, G: 177, B: 79, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

func TestNowPlayingAndCaching(t *testing.T) {
	coverBytes := tinyPNG(t)
	var tokenCalls atomic.Int32

	var coverServer *httptest.Server
	coverServer = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(coverBytes)
	}))
	defer coverServer.Close()

	spotifyServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			tokenCalls.Add(1)
			user, pass, ok := r.BasicAuth()
			if !ok || user != "cid" || pass != "csecret" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`{"access_token":"tok123","expires_in":3600}`))
		case "/me/player/currently-playing":
			if r.Header.Get("Authorization") != "Bearer tok123" {
				http.Error(w, "bad token", http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`{
				"is_playing": true,
				"item": {
					"name": "Pneuma <Live> & More",
					"artists": [{"name": "TOOL"}],
					"external_urls": {"spotify": "https://open.spotify.com/track/03sEzk1VyrUZSgyhoQR0LZ"},
					"album": {"images": [{"url": "` + coverServer.URL + `/lg"}, {"url": "` + coverServer.URL + `/md"}]}
				}
			}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer spotifyServer.Close()

	client := &SpotifyClient{
		clientID:     "cid",
		clientSecret: "csecret",
		refreshToken: "rtok",
		tokenURL:     spotifyServer.URL + "/token",
		apiBase:      spotifyServer.URL,
		httpClient:   spotifyServer.Client(),
	}
	h := newHandler(client)

	// 1. Dark SVG response
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/now-playing?theme=dark", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "image/svg+xml") {
		t.Fatalf("Content-Type = %q, want image/svg+xml", ct)
	}
	body := rec.Body.String()
	for _, want := range []string{
		"Now playing",
		"Pneuma &lt;Live&gt; &amp; More",
		"TOOL",
		"#121212",
		"data:image/png;base64," + base64.StdEncoding.EncodeToString(coverBytes),
		"@keyframes eq",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("SVG missing %q", want)
		}
	}

	// 2. Redirect reuses cached access token and redirects to Spotify track URL
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, "/api/now-playing?redirect=true", nil))
	if rec2.Code != http.StatusFound {
		t.Fatalf("redirect status = %d, want 302", rec2.Code)
	}
	if loc := rec2.Header().Get("Location"); loc != "https://open.spotify.com/track/03sEzk1VyrUZSgyhoQR0LZ" {
		t.Fatalf("Location = %q", loc)
	}
	if got := tokenCalls.Load(); got != 1 {
		t.Fatalf("tokenCalls = %d, want 1 (cached)", got)
	}
}

func TestRecentlyPlayedFallbackAndLightTheme(t *testing.T) {
	spotifyServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			_, _ = w.Write([]byte(`{"access_token":"tok","expires_in":3600}`))
		case "/me/player/currently-playing":
			w.WriteHeader(http.StatusNoContent)
		case "/me/player/recently-played":
			_, _ = w.Write([]byte(`{
				"items": [{
					"track": {
						"name": "Schism",
						"artists": [{"name": "TOOL"}],
						"external_urls": {"spotify": "https://evil.example.com/phish"},
						"album": {"images": []}
					}
				}]
			}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer spotifyServer.Close()

	client := &SpotifyClient{
		clientID:     "cid",
		clientSecret: "csecret",
		refreshToken: "rtok",
		tokenURL:     spotifyServer.URL + "/token",
		apiBase:      spotifyServer.URL,
		httpClient:   spotifyServer.Client(),
	}
	h := newHandler(client)

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/now-playing?theme=light", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{"Recently played", "Schism", "#ffffff", "#d0d7de"} {
		if !strings.Contains(body, want) {
			t.Errorf("light SVG missing %q", want)
		}
	}
	if strings.Contains(body, "@keyframes eq") {
		t.Errorf("idle SVG should not animate equalizer bars")
	}

	// Non-Spotify redirect URL must fall back to open.spotify.com
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, "/api/now-playing?redirect=true", nil))
	if loc := rec2.Header().Get("Location"); loc != fallbackURL {
		t.Fatalf("unsafe redirect Location = %q, want %q", loc, fallbackURL)
	}
}

func TestUnconfiguredReturnsFallbackSVG(t *testing.T) {
	h := newHandler(&SpotifyClient{})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/now-playing", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "Not playing") {
		t.Fatalf("expected fallback SVG")
	}
}

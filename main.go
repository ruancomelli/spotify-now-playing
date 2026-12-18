package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

const (
	defaultTokenURL = "https://accounts.spotify.com/api/token"
	defaultAPIBase  = "https://api.spotify.com/v1"
	fallbackURL     = "https://open.spotify.com"
	maxJSONBytes    = 1 << 20 // 1 MiB
	maxCoverBytes   = 2 << 20 // 2 MiB
)

type Track struct {
	Name      string
	Artists   string
	URL       string
	CoverURL  string
	CoverData string // data:<mime>;base64,...
	IsPlaying bool
}

type SpotifyClient struct {
	clientID     string
	clientSecret string
	refreshToken string
	tokenURL     string
	apiBase      string
	httpClient   *http.Client

	mu          sync.Mutex
	accessToken string
	tokenExpiry time.Time
}

func NewSpotifyClientFromEnv() *SpotifyClient {
	return &SpotifyClient{
		clientID:     strings.TrimSpace(os.Getenv("SPOTIFY_CLIENT_ID")),
		clientSecret: strings.TrimSpace(os.Getenv("SPOTIFY_CLIENT_SECRET")),
		refreshToken: strings.TrimSpace(os.Getenv("SPOTIFY_REFRESH_TOKEN")),
		tokenURL:     defaultTokenURL,
		apiBase:      defaultAPIBase,
		httpClient:   &http.Client{Timeout: 8 * time.Second},
	}
}

func (c *SpotifyClient) configured() bool {
	return c.clientID != "" && c.clientSecret != "" && c.refreshToken != ""
}

func (c *SpotifyClient) getAccessToken(ctx context.Context) (string, error) {
	c.mu.Lock()
	if c.accessToken != "" && time.Now().Before(c.tokenExpiry) {
		tok := c.accessToken
		c.mu.Unlock()
		return tok, nil
	}
	c.mu.Unlock()

	form := url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {c.refreshToken},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.SetBasicAuth(c.clientID, c.clientSecret)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("token request: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxJSONBytes))
	if err != nil {
		return "", fmt.Errorf("read token response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("token endpoint returned %d", resp.StatusCode)
	}

	var parsed struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return "", fmt.Errorf("decode token response: %w", err)
	}
	if parsed.AccessToken == "" {
		return "", errors.New("empty access token in response")
	}

	ttl := time.Duration(parsed.ExpiresIn)*time.Second - time.Minute
	if ttl < 30*time.Second {
		ttl = 30 * time.Second
	}

	c.mu.Lock()
	c.accessToken = parsed.AccessToken
	c.tokenExpiry = time.Now().Add(ttl)
	c.mu.Unlock()

	return parsed.AccessToken, nil
}

type spotifyTrack struct {
	Name    string `json:"name"`
	Artists []struct {
		Name string `json:"name"`
	} `json:"artists"`
	ExternalURLs struct {
		Spotify string `json:"spotify"`
	} `json:"external_urls"`
	Album struct {
		Images []struct {
			URL    string `json:"url"`
			Width  int    `json:"width"`
			Height int    `json:"height"`
		} `json:"images"`
	} `json:"album"`
}

func (st spotifyTrack) toTrack(isPlaying bool) Track {
	names := make([]string, 0, len(st.Artists))
	for _, a := range st.Artists {
		if a.Name != "" {
			names = append(names, a.Name)
		}
	}
	coverURL := ""
	// Prefer medium (~300px) album art when present; fall back to first available.
	if len(st.Album.Images) > 1 {
		coverURL = st.Album.Images[1].URL
	} else if len(st.Album.Images) == 1 {
		coverURL = st.Album.Images[0].URL
	}
	return Track{
		Name:      st.Name,
		Artists:   strings.Join(names, ", "),
		URL:       st.ExternalURLs.Spotify,
		CoverURL:  coverURL,
		IsPlaying: isPlaying,
	}
}

func (c *SpotifyClient) apiGet(ctx context.Context, accessToken, path string) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.apiBase+path, nil)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxJSONBytes))
	if err != nil {
		return resp.StatusCode, nil, err
	}
	return resp.StatusCode, body, nil
}

// FetchTrack returns the currently playing track, or falls back to the most recently played track.
func (c *SpotifyClient) FetchTrack(ctx context.Context, includeCover bool) (*Track, error) {
	token, err := c.getAccessToken(ctx)
	if err != nil {
		return nil, err
	}

	var track *Track

	status, body, err := c.apiGet(ctx, token, "/me/player/currently-playing")
	if err != nil {
		return nil, fmt.Errorf("currently-playing: %w", err)
	}
	if status == http.StatusOK && len(body) > 0 {
		var current struct {
			IsPlaying bool          `json:"is_playing"`
			Item      *spotifyTrack `json:"item"`
		}
		if err := json.Unmarshal(body, &current); err == nil && current.IsPlaying && current.Item != nil && current.Item.Name != "" {
			t := current.Item.toTrack(true)
			track = &t
		}
	}

	if track == nil {
		status, body, err = c.apiGet(ctx, token, "/me/player/recently-played?limit=1")
		if err != nil {
			return nil, fmt.Errorf("recently-played: %w", err)
		}
		if status != http.StatusOK {
			return nil, fmt.Errorf("recently-played returned %d", status)
		}
		var recent struct {
			Items []struct {
				Track spotifyTrack `json:"track"`
			} `json:"items"`
		}
		if err := json.Unmarshal(body, &recent); err != nil {
			return nil, fmt.Errorf("decode recently-played: %w", err)
		}
		if len(recent.Items) == 0 || recent.Items[0].Track.Name == "" {
			return nil, nil
		}
		t := recent.Items[0].Track.toTrack(false)
		track = &t
	}

	if includeCover && track.CoverURL != "" {
		if dataURI, err := c.fetchCoverDataURI(ctx, track.CoverURL); err == nil {
			track.CoverData = dataURI
		}
	}

	return track, nil
}

func (c *SpotifyClient) fetchCoverDataURI(ctx context.Context, coverURL string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, coverURL, nil)
	if err != nil {
		return "", err
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("cover fetch returned %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxCoverBytes))
	if err != nil || len(data) == 0 {
		return "", errors.New("empty cover image")
	}

	mime := http.DetectContentType(data)
	switch mime {
	case "image/jpeg", "image/png", "image/webp":
	default:
		return "", fmt.Errorf("unsupported cover mime: %s", mime)
	}
	return "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(data), nil
}

type palette struct {
	bg        string
	border    string
	title     string
	artist    string
	statusOff string
	coverBg   string
	bar       string
	barDim    string
}

func themePalette(theme string) palette {
	if strings.EqualFold(theme, "light") {
		return palette{
			bg:        "#ffffff",
			border:    "#d0d7de",
			title:     "#1f2328",
			artist:    "#59636e",
			statusOff: "#6e7781",
			coverBg:   "#eaeef2",
			bar:       "#1db954",
			barDim:    "#d0d7de",
		}
	}
	return palette{
		bg:        "#121212",
		border:    "#282828",
		title:     "#ffffff",
		artist:    "#b3b3b3",
		statusOff: "#8c8c8c",
		coverBg:   "#282828",
		bar:       "#53b14f",
		barDim:    "#3e3e3e",
	}
}

func truncate(s string, maxRunes int) string {
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return strings.TrimSpace(string(runes[:maxRunes-1])) + "…"
}

func renderSVG(track *Track, theme string) string {
	p := themePalette(theme)

	statusText := "Recently played"
	statusColor := p.statusOff
	title := "Not playing"
	artist := "Spotify"
	isPlaying := false
	coverData := ""

	if track != nil {
		title = truncate(track.Name, 32)
		artist = truncate(track.Artists, 38)
		isPlaying = track.IsPlaying
		coverData = track.CoverData
		if isPlaying {
			statusText = "Now playing"
			statusColor = p.bar
		}
	}

	var coverElement string
	if coverData != "" {
		coverElement = fmt.Sprintf(
			`<image href="%s" x="12" y="12" width="76" height="76" clip-path="url(#cover-clip)" preserveAspectRatio="xMidYMid slice"/>`,
			coverData,
		)
	} else {
		// Minimal fallback icon when cover art isn't available.
		coverElement = fmt.Sprintf(
			`<rect x="12" y="12" width="76" height="76" rx="6" fill="%s"/>`+
				`<path d="M56 34v22.5a6.5 6.5 0 1 1-2-4.7V40.5l-12 2.7v17.3a6.5 6.5 0 1 1-2-4.7V38l16-4z" fill="%s"/>`,
			p.coverBg, p.statusOff,
		)
	}

	var bars strings.Builder
	// 24 novatorem-style equalizer bars across the bottom right.
	barDurations := []int{474, 433, 407, 458, 400, 427, 441, 419, 487, 442, 463, 412, 451, 430, 478, 415, 446, 403, 468, 422, 455, 437, 471, 418}
	idleHeights := []int{3, 5, 4, 6, 3, 5, 7, 4, 3, 5, 6, 4, 3, 5, 4, 6, 3, 4, 5, 3, 6, 4, 3, 5}
	for i := range barDurations {
		x := 102 + i*11
		if isPlaying {
			fmt.Fprintf(&bars,
				`<rect class="bar" x="%d" y="76" width="6" height="12" rx="1.5" fill="%s" style="animation-duration:%dms;animation-delay:-%dms"/>`,
				x, p.bar, barDurations[i], (i*97)%400,
			)
		} else {
			h := idleHeights[i]
			fmt.Fprintf(&bars,
				`<rect x="%d" y="%d" width="6" height="%d" rx="1.5" fill="%s"/>`,
				x, 88-h, h, p.barDim,
			)
		}
	}

	var animCSS string
	if isPlaying {
		animCSS = `
    .bar { transform-box: fill-box; transform-origin: bottom; animation: eq 450ms ease-in-out infinite alternate; }
    @keyframes eq { 0% { transform: scaleY(0.22); opacity: 0.55; } 100% { transform: scaleY(1); opacity: 1; } }`
	}

	return fmt.Sprintf(`<svg xmlns="http://www.w3.org/2000/svg" width="400" height="100" viewBox="0 0 400 100" role="img" aria-label="%s - %s">
  <defs>
    <clipPath id="cover-clip"><rect x="12" y="12" width="76" height="76" rx="6"/></clipPath>
    <clipPath id="text-clip"><rect x="102" y="10" width="284" height="64"/></clipPath>
  </defs>
  <style>
    text { font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", Helvetica, Arial, sans-serif; }
    .status { font-size: 10.5px; font-weight: 600; letter-spacing: 0.04em; text-transform: uppercase; }
    .title { font-size: 15px; font-weight: 700; }
    .artist { font-size: 12.5px; font-weight: 400; }%s
  </style>
  <rect x="0.5" y="0.5" width="399" height="99" rx="10" fill="%s" stroke="%s"/>
  %s
  <g clip-path="url(#text-clip)">
    <text x="102" y="24" class="status" fill="%s">%s</text>
    <text x="102" y="45" class="title" fill="%s">%s</text>
    <text x="102" y="63" class="artist" fill="%s">%s</text>
  </g>
  <g transform="translate(370 14) scale(0.75)" aria-hidden="true">
    <circle cx="12" cy="12" r="12" fill="%s"/>
    <path d="M17.3 16.5c-.2.3-.6.4-.9.2-2.6-1.6-5.8-1.9-9.6-1.1-.4.1-.7-.2-.8-.5-.1-.4.2-.7.5-.8 4.2-1 7.8-.6 10.6 1.2.3.2.4.7.2 1zm1.4-3.1c-.3.4-.8.5-1.2.3-2.9-1.8-7.4-2.3-10.8-1.3-.4.1-.9-.1-1-.6-.1-.4.1-.9.6-1 3.9-1.2 8.8-.6 12.2 1.4.3.2.5.8.2 1.2zm.1-3.2c-3.5-2.1-9.3-2.3-12.7-1.2-.5.2-1.1-.1-1.3-.7-.2-.5.1-1.1.7-1.3 3.9-1.2 10.3-1 14.3 1.4.5.3.6.9.4 1.4-.3.5-.9.6-1.4.4z" fill="%s"/>
  </g>
  %s
</svg>`,
		html.EscapeString(title), html.EscapeString(artist),
		animCSS,
		p.bg, p.border,
		coverElement,
		statusColor, html.EscapeString(statusText),
		p.title, html.EscapeString(title),
		p.artist, html.EscapeString(artist),
		p.bar, p.bg,
		bars.String(),
	)
}

func safeSpotifyURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host != "open.spotify.com" {
		return fallbackURL
	}
	return u.String()
}

func newHandler(client *SpotifyClient) http.Handler {
	mux := http.NewServeMux()
	handle := func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}

		q := r.URL.Query()
		redirect := q.Get("redirect") == "true"
		theme := q.Get("theme")

		if !client.configured() {
			if redirect {
				http.Redirect(w, r, fallbackURL, http.StatusFound)
				return
			}
			w.Header().Set("Content-Type", "image/svg+xml; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			_, _ = io.WriteString(w, renderSVG(nil, theme))
			return
		}

		track, err := client.FetchTrack(r.Context(), !redirect)
		if err != nil {
			log.Printf("spotify fetch error: %v", err)
			if redirect {
				http.Redirect(w, r, fallbackURL, http.StatusFound)
				return
			}
			w.Header().Set("Content-Type", "image/svg+xml; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			_, _ = io.WriteString(w, renderSVG(nil, theme))
			return
		}

		if redirect {
			target := fallbackURL
			if track != nil {
				target = safeSpotifyURL(track.URL)
			}
			w.Header().Set("Cache-Control", "no-store")
			http.Redirect(w, r, target, http.StatusFound)
			return
		}

		w.Header().Set("Content-Type", "image/svg+xml; charset=utf-8")
		w.Header().Set("Cache-Control", "public, max-age=0, s-maxage=30, stale-while-revalidate=60")
		_, _ = io.WriteString(w, renderSVG(track, theme))
	}

	mux.HandleFunc("/", handle)
	mux.HandleFunc("/api/now-playing", handle)
	return mux
}

func main() {
	port := os.Getenv("PORT")
	if port == "" {
		port = "3000"
	}
	client := NewSpotifyClientFromEnv()
	srv := &http.Server{
		Addr:              ":" + port,
		Handler:           newHandler(client),
		ReadHeaderTimeout: 5 * time.Second,
	}
	log.Printf("listening on :%s", port)
	log.Fatal(srv.ListenAndServe())
}

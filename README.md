# spotify-now-playing

Self-hosted, zero-dependency Go service for Vercel that renders your currently playing (or most recently played) Spotify track as an SVG card for GitHub READMEs.

## Endpoints

- `GET /api/now-playing` — returns an `image/svg+xml` card (`?theme=dark` default, or `?theme=light`).
- `GET /api/now-playing?redirect=true` — redirects (`302`) to the track on Spotify.

## Setup

1. Create an app in the [Spotify Developer Dashboard](https://developer.spotify.com/dashboard) and add `http://127.0.0.1:8888/callback` as a Redirect URI.
2. Mint a refresh token once locally:
   ```sh
   SPOTIFY_CLIENT_ID=... SPOTIFY_CLIENT_SECRET=... go run ./cmd/auth
   ```
3. Set `SPOTIFY_CLIENT_ID`, `SPOTIFY_CLIENT_SECRET`, and `SPOTIFY_REFRESH_TOKEN` as encrypted environment variables in Vercel.

## Embed in a GitHub README

```html
<a href="https://<your-app>.vercel.app/api/now-playing?redirect=true">
<picture>
<source srcset="https://<your-app>.vercel.app/api/now-playing?theme=dark" media="(prefers-color-scheme: dark)" />
<source srcset="https://<your-app>.vercel.app/api/now-playing?theme=light" media="(prefers-color-scheme: light), (prefers-color-scheme: no-preference)" />
<img src="https://<your-app>.vercel.app/api/now-playing?theme=light" alt="Spotify Now Playing" />
</picture>
</a>
```

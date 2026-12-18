package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

const (
	redirectURI = "http://127.0.0.1:8888/callback"
	scopes      = "user-read-currently-playing user-read-recently-played"
)

func main() {
	clientID := strings.TrimSpace(os.Getenv("SPOTIFY_CLIENT_ID"))
	clientSecret := strings.TrimSpace(os.Getenv("SPOTIFY_CLIENT_SECRET"))
	if clientID == "" || clientSecret == "" {
		log.Fatal("set SPOTIFY_CLIENT_ID and SPOTIFY_CLIENT_SECRET in your environment first")
	}

	stateBytes := make([]byte, 16)
	if _, err := rand.Read(stateBytes); err != nil {
		log.Fatal(err)
	}
	state := hex.EncodeToString(stateBytes)

	authURL := "https://accounts.spotify.com/authorize?" + url.Values{
		"client_id":     {clientID},
		"response_type": {"code"},
		"redirect_uri":  {redirectURI},
		"scope":         {scopes},
		"state":         {state},
	}.Encode()

	done := make(chan error, 1)
	mux := http.NewServeMux()
	srv := &http.Server{Addr: "127.0.0.1:8888", Handler: mux, ReadHeaderTimeout: 5 * time.Second}

	mux.HandleFunc("/callback", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if errMsg := q.Get("error"); errMsg != "" {
			http.Error(w, "Spotify authorization denied: "+errMsg, http.StatusBadRequest)
			done <- fmt.Errorf("spotify error: %s", errMsg)
			return
		}
		if q.Get("state") != state {
			http.Error(w, "invalid state", http.StatusBadRequest)
			done <- fmt.Errorf("state mismatch")
			return
		}

		token, err := exchangeCode(r.Context(), clientID, clientSecret, q.Get("code"))
		if err != nil {
			http.Error(w, "token exchange failed", http.StatusInternalServerError)
			done <- err
			return
		}

		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, "<h2>Authorized!</h2><p>You can close this tab and check your terminal.</p>")
		fmt.Printf("\nSPOTIFY_REFRESH_TOKEN=%s\n\n", token)
		done <- nil
	})

	go func() {
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			done <- err
		}
	}()

	fmt.Println("1. Ensure this Redirect URI is added in your Spotify app settings:")
	fmt.Printf("   %s\n\n", redirectURI)
	fmt.Println("2. Open this URL in your browser and approve access:")
	fmt.Printf("   %s\n", authURL)

	err := <-done
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = srv.Shutdown(ctx)
	if err != nil {
		log.Fatal(err)
	}
}

func exchangeCode(ctx context.Context, clientID, clientSecret, code string) (string, error) {
	form := url.Values{
		"grant_type":   {"authorization_code"},
		"code":         {code},
		"redirect_uri": {redirectURI},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://accounts.spotify.com/api/token", strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.SetBasicAuth(clientID, clientSecret)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("token endpoint returned %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var parsed struct {
		RefreshToken string `json:"refresh_token"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return "", err
	}
	if parsed.RefreshToken == "" {
		return "", fmt.Errorf("no refresh_token in response")
	}
	return parsed.RefreshToken, nil
}

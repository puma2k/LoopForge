package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math/big"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// A unique process secret is safe for tests; deployments set a stable secret.
var processSessionSecret = func() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}()

// Default configuration constants
const (
	DefaultAuthHost  = ""
	DefaultAuthURI   = ""
	DefaultPhotoURI  = ""
	DefaultAppDomain = ""
	DefaultPaaSID    = ""
	DefaultTimeout   = 5 * time.Second
)

// Config holds all settings for the enterprise SSO auth client.
type Config struct {
	PaaSID        string
	AppToken      string
	AuthHost      string
	AuthURI       string
	PhotoURI      string
	AppDomain     string
	LoginURL      string
	SessionSecret string
	Timeout       time.Duration
}

// Client talks to the enterprise SSO auth gateway.
type Client struct {
	cfg        Config
	httpClient *http.Client
	photoCache *photoCache
}

// NewClient creates an auth client from the given config.
func NewClient(cfg Config) *Client {
	if cfg.AuthHost == "" {
		cfg.AuthHost = DefaultAuthHost
	}
	cfg.AuthHost = strings.TrimRight(cfg.AuthHost, "/")
	if cfg.AuthURI == "" {
		cfg.AuthURI = DefaultAuthURI
	}
	if cfg.AuthURI != "" && !strings.HasPrefix(cfg.AuthURI, "/") {
		cfg.AuthURI = "/" + cfg.AuthURI
	}
	if cfg.PhotoURI == "" {
		cfg.PhotoURI = DefaultPhotoURI
	}
	if cfg.PhotoURI != "" && !strings.HasPrefix(cfg.PhotoURI, "/") {
		cfg.PhotoURI = "/" + cfg.PhotoURI
	}
	cfg.PhotoURI = strings.TrimRight(cfg.PhotoURI, "/")
	if cfg.AppDomain == "" {
		cfg.AppDomain = DefaultAppDomain
	}
	if cfg.SessionSecret == "" {
		if cfg.AppToken != "" {
			cfg.SessionSecret = cfg.AppToken
		} else {
			cfg.SessionSecret = processSessionSecret
		}
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = DefaultTimeout
	}
	return &Client{
		cfg: cfg,
		httpClient: &http.Client{
			Timeout: cfg.Timeout,
		},
		photoCache: newPhotoCache(time.Hour, 2000),
	}
}

// NewClientFromEnv reads config from environment variables and creates a Client.
func NewClientFromEnv() *Client {
	paasID := getEnvAny("AGENTFLOW_SSO_PAAS_ID")
	if paasID == "" {
		paasID = DefaultPaaSID
	}
	appToken := getEnvAny("AGENTFLOW_SSO_APP_TOKEN")
	authHost := getEnvAny("AGENTFLOW_SSO_AUTH_HOST")
	authURI := getEnvAny("AGENTFLOW_SSO_AUTH_URI")
	photoURI := getEnvAny("AGENTFLOW_SSO_PHOTO_URI")
	loginURL := getEnvAny("AGENTFLOW_SSO_LOGIN_URL")
	appDomain := getEnvAny("AGENTFLOW_APP_DOMAIN", "APP_DOMAIN")
	sessionSecret := getEnvAny("AGENTFLOW_SESSION_SECRET", "SESSION_SECRET")

	return NewClient(Config{
		PaaSID:        paasID,
		AppToken:      appToken,
		AuthHost:      authHost,
		AuthURI:       authURI,
		PhotoURI:      photoURI,
		AppDomain:     appDomain,
		LoginURL:      loginURL,
		SessionSecret: sessionSecret,
	})
}

// Config returns a copy of the client configuration.
func (c *Client) Config() Config {
	return c.cfg
}

// SetHTTPClient injects a custom http.Client (mainly for test mocks).
func (c *Client) SetHTTPClient(hc *http.Client) {
	if hc != nil {
		c.httpClient = hc
	}
}

// SignUser signs a User token with the client's SessionSecret.
func (c *Client) SignUser(u *User) (string, error) {
	return SignUser(u, c.cfg.SessionSecret)
}

// ParseSignedUser parses and verifies a token signed by SignUser.
func (c *Client) ParseSignedUser(tokenStr string) (*User, error) {
	return ParseSignedUser(tokenStr, c.cfg.SessionSecret)
}

// FallbackGuestUser returns the graceful-degradation guest identity.
func FallbackGuestUser() *User {
	return &User{
		ID:          0,
		StaffID:     0,
		LoginName:   "guest",
		ChineseName: "Guest",
		DeptID:      0,
		DeptName:    "Guest",
		IsGuest:     true,
		AuthTime:    time.Now().UTC(),
	}
}

// LoginURL returns the full enterprise SSO login URL; when SSO is unset it returns the local login page.
func (c *Client) LoginURL(returnURL string) string {
	loginURL := strings.TrimSpace(c.cfg.LoginURL)
	if c.cfg.AppToken == "" || loginURL == "" {
		return "/login.html"
	}
	returnURL = strings.TrimSpace(returnURL)
	if returnURL == "" {
		returnURL = fmt.Sprintf("http://%s/", c.cfg.AppDomain)
	}
	appKey := c.cfg.PaaSID
	if appKey == "" {
		appKey = DefaultPaaSID
	}
	sep := "?"
	if strings.Contains(loginURL, "?") {
		sep = "&"
	}
	return fmt.Sprintf("%s%soauth=true&appkey=%s&url=%s", loginURL, sep,
		url.QueryEscape(appKey), url.QueryEscape(returnURL))
}

// GenerateRIOHeaders builds RIO gateway auth signature headers from a timestamp and nonce.
// Signature rule: SHA256(timestamp + appToken + nonce + timestamp).upper()
func GenerateRIOHeaders(paasID, appToken, timestamp, nonce string) map[string]string {
	signStr := timestamp + appToken + nonce + timestamp
	sum := sha256.Sum256([]byte(signStr))
	sig := strings.ToUpper(hex.EncodeToString(sum[:]))
	return map[string]string{
		"x-rio-paasid":    paasID,
		"x-rio-nonce":     nonce,
		"x-rio-timestamp": timestamp,
		"x-rio-signature": sig,
	}
}

// GenerateRIOHeaders builds RIO headers for the current time.
func (c *Client) GenerateRIOHeaders() map[string]string {
	timestamp := strconv.FormatInt(time.Now().Unix(), 10)
	n, _ := rand.Int(rand.Reader, big.NewInt(9000))
	nonce := fmt.Sprintf("%04d", n.Int64()+1000)
	return GenerateRIOHeaders(c.cfg.PaaSID, c.cfg.AppToken, timestamp, nonce)
}

// newSignedGet builds a GET request with RIO gateway signature headers and the given Accept header.
func (c *Client) newSignedGet(ctx context.Context, reqURL, accept string) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return nil, err
	}
	for k, v := range c.GenerateRIOHeaders() {
		req.Header.Set(k, v)
	}
	req.Header.Set("Accept", accept)
	return req, nil
}

// ExchangeCode exchanges a code for employee info via the enterprise SSO auth gateway.
// Graceful degradation: if the gateway is unavailable, credentials are missing, or auth fails, log and fall back to guest without blocking exceptions.
func (c *Client) ExchangeCode(ctx context.Context, code string) (*User, error) {
	code = strings.TrimSpace(code)
	if code == "" {
		return FallbackGuestUser(), nil
	}

	if c.cfg.PaaSID == "" || c.cfg.AppToken == "" || c.cfg.AuthHost == "" || c.cfg.AuthURI == "" {
		log.Printf("[auth] SSO gateway is not configured, fallback to guest user")
		return FallbackGuestUser(), nil
	}

	reqURL := fmt.Sprintf("%s%s?code=%s", c.cfg.AuthHost, c.cfg.AuthURI, url.QueryEscape(code))
	req, err := c.newSignedGet(ctx, reqURL, "application/json")
	if err != nil {
		log.Printf("[auth] create request failed: %v, fallback to guest", err)
		return FallbackGuestUser(), nil
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		log.Printf("[auth] request SSO endpoint failed: %v, fallback to guest", err)
		return FallbackGuestUser(), nil
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20)) // limit to 1MB
	if err != nil {
		log.Printf("[auth] read response body failed: %v, fallback to guest", err)
		return FallbackGuestUser(), nil
	}

	if resp.StatusCode != http.StatusOK {
		log.Printf("[auth] unexpected status code %d from SSO, body: %s, fallback to guest", resp.StatusCode, string(body))
		return FallbackGuestUser(), nil
	}

	var authResp IOAAuthResponse
	if err := json.Unmarshal(body, &authResp); err != nil {
		log.Printf("[auth] decode auth response JSON failed: %v, body: %s, fallback to guest", err, string(body))
		return FallbackGuestUser(), nil
	}

	if authResp.Ret != 0 || authResp.Data == nil {
		log.Printf("[auth] SSO returned failure: Ret=%d ErrCode=%d ErrMsg=%s, fallback to guest", authResp.Ret, authResp.ErrCode, authResp.ErrMsg)
		return FallbackGuestUser(), nil
	}

	chineseName := strings.TrimSpace(authResp.Data.ChineseName)
	if chineseName == "" {
		chineseName = strings.TrimSpace(authResp.Data.LoginName)
	}

	loginName := strings.TrimSpace(authResp.Data.LoginName)

	user := &User{
		StaffID:     authResp.Data.StaffId,
		LoginName:   loginName,
		ChineseName: chineseName,
		DeptID:      authResp.Data.DeptId,
		DeptName:    strings.TrimSpace(authResp.Data.DeptName),
		IsGuest:     false,
		AuthTime:    time.Now().UTC(),
	}

	return user, nil
}

func getEnvAny(keys ...string) string {
	for _, k := range keys {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			return v
		}
	}
	return ""
}

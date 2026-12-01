package auth

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

var (
	// ErrPhotoNotFound means the SSO avatar service has no photo for this employee.
	ErrPhotoNotFound = errors.New("photo not found")

	// ErrInvalidUsername means the employee English name is empty or contains illegal characters.
	ErrInvalidUsername = errors.New("invalid username")

	// ErrCredentialsNotConfigured means PaaSID or AppToken is not configured.
	ErrCredentialsNotConfigured = errors.New("sso credentials not configured")
)

// NormalizePhotoSpec normalizes any size to one of the avatar service sizes: 48, 100, 150, 500.
// Default or 0 normalizes to 100.
func NormalizePhotoSpec(spec int) int {
	switch {
	case spec <= 0:
		return 100
	case spec <= 74:
		return 48
	case spec <= 125:
		return 100
	case spec <= 300:
		return 150
	default:
		return 500
	}
}

// SanitizeUsername validates and cleans the employee English name, stripping extensions and surrounding whitespace to prevent path traversal.
func SanitizeUsername(raw string) (string, error) {
	name := strings.TrimSpace(raw)
	if name == "" {
		return "", ErrInvalidUsername
	}

	// Strip optional .png / .jpg / .jpeg extensions
	lower := strings.ToLower(name)
	for _, ext := range []string{".png", ".jpg", ".jpeg"} {
		if strings.HasSuffix(lower, ext) {
			name = name[:len(name)-len(ext)]
			break
		}
	}
	name = strings.TrimSpace(name)
	if name == "" || strings.Contains(name, "..") || strings.Contains(name, "/") || strings.Contains(name, "\\") {
		return "", ErrInvalidUsername
	}

	for _, r := range name {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' || r == '.') {
			return "", ErrInvalidUsername
		}
	}

	return name, nil
}

// AvatarURL returns the relative API path for an employee's avatar at the given size.
func AvatarURL(username string, spec int) string {
	cleanName, err := SanitizeUsername(username)
	if err != nil {
		return ""
	}
	normSpec := NormalizePhotoSpec(spec)
	return fmt.Sprintf("/api/auth/photo/%d/%s.png", normSpec, url.PathEscape(cleanName))
}

type photoCacheEntry struct {
	data        []byte
	contentType string
	expireAt    time.Time
}

type photoCache struct {
	mu      sync.RWMutex
	ttl     time.Duration
	maxSize int
	entries map[string]photoCacheEntry
}

func newPhotoCache(ttl time.Duration, maxSize int) *photoCache {
	if ttl <= 0 {
		ttl = time.Hour
	}
	if maxSize <= 0 {
		maxSize = 1000
	}
	return &photoCache{
		ttl:     ttl,
		maxSize: maxSize,
		entries: make(map[string]photoCacheEntry),
	}
}

func (c *photoCache) get(key string) ([]byte, string, bool) {
	if c == nil {
		return nil, "", false
	}
	c.mu.RLock()
	defer c.mu.RUnlock()

	entry, ok := c.entries[key]
	if !ok || time.Now().After(entry.expireAt) {
		return nil, "", false
	}
	return entry.data, entry.contentType, true
}

func (c *photoCache) set(key string, data []byte, contentType string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	// Simple capacity cleanup: when the limit is reached, drop expired keys
	if len(c.entries) >= c.maxSize {
		now := time.Now()
		for k, v := range c.entries {
			if now.After(v.expireAt) {
				delete(c.entries, k)
			}
		}
		// If still over the limit, drop half
		if len(c.entries) >= c.maxSize {
			count := 0
			for k := range c.entries {
				delete(c.entries, k)
				count++
				if count >= c.maxSize/2 {
					break
				}
			}
		}
	}

	c.entries[key] = photoCacheEntry{
		data:        data,
		contentType: contentType,
		expireAt:    time.Now().Add(c.ttl),
	}
}

func (c *photoCache) clear() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries = make(map[string]photoCacheEntry)
}

// ClearPhotoCache clears the in-memory avatar image cache.
func (c *Client) ClearPhotoCache() {
	if c != nil && c.photoCache != nil {
		c.photoCache.clear()
	}
}

// FetchPhoto requests the SSO avatar service (GET {PhotoURI}/{spec}/{username}.png).
// Returns avatar bytes, HTTP Content-Type (e.g. image/png), and any error.
func (c *Client) FetchPhoto(ctx context.Context, rawUsername string, rawSpec int) ([]byte, string, error) {
	username, err := SanitizeUsername(rawUsername)
	if err != nil {
		return nil, "", err
	}
	spec := NormalizePhotoSpec(rawSpec)

	cacheKey := fmt.Sprintf("%d:%s", spec, username)
	if data, ct, ok := c.photoCache.get(cacheKey); ok {
		return data, ct, nil
	}

	photoPath := c.cfg.PhotoURI
	if c.cfg.PaaSID == "" || c.cfg.AppToken == "" || c.cfg.AuthHost == "" || photoPath == "" {
		log.Printf("[auth] SSO photo service is not configured, cannot fetch photo for %s", username)
		return nil, "", ErrCredentialsNotConfigured
	}
	reqURL := fmt.Sprintf("%s%s/%d/%s.png", c.cfg.AuthHost, photoPath, spec, url.PathEscape(username))

	req, err := c.newSignedGet(ctx, reqURL, "image/png,image/*;q=0.8,*/*;q=0.5")
	if err != nil {
		return nil, "", fmt.Errorf("create photo request failed: %w", err)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, "", fmt.Errorf("request SSO photo failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		return nil, "", ErrPhotoNotFound
	}
	if resp.StatusCode != http.StatusOK {
		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return nil, "", fmt.Errorf("unexpected status %d from SSO photo: %s", resp.StatusCode, string(respBody))
	}

	// Limit avatar reads to 5MB
	data, err := io.ReadAll(io.LimitReader(resp.Body, 5<<20))
	if err != nil {
		return nil, "", fmt.Errorf("read photo response body failed: %w", err)
	}
	if len(data) == 0 {
		return nil, "", ErrPhotoNotFound
	}

	contentType := resp.Header.Get("Content-Type")
	if contentType == "" || strings.Contains(contentType, "text/") || strings.Contains(contentType, "application/json") {
		contentType = http.DetectContentType(data)
	}
	if !strings.HasPrefix(contentType, "image/") {
		contentType = "image/png"
	}

	c.photoCache.set(cacheKey, data, contentType)
	return data, contentType, nil
}

package auth

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"agentflow/internal/domain"
)

// User is the current signed-in or degraded employee identity.
type User struct {
	ID              int64     `json:"id"`
	StaffID         int       `json:"staffId"`
	LoginName       string    `json:"loginName"`
	ChineseName     string    `json:"chineseName"`
	DeptID          int       `json:"deptId"`
	DeptName        string    `json:"deptName"`
	IsGuest         bool      `json:"isGuest"`
	IsPlatformAdmin bool      `json:"isPlatformAdmin,omitempty"`
	AuthTime        time.Time `json:"authTime"`
	AvatarURL       string    `json:"avatarUrl,omitempty"`
}

// ToDomain converts auth.User into the persistence entity domain.User.
func (u *User) ToDomain() domain.User {
	if u == nil {
		return domain.User{}
	}
	return domain.User{
		ID:          u.ID,
		StaffID:     u.StaffID,
		LoginName:   u.LoginName,
		ChineseName: u.ChineseName,
		DeptID:      u.DeptID,
		DeptName:    u.DeptName,
	}
}

// IOAAuthResponse is the enterprise SSO AccessToken API response.
type IOAAuthResponse struct {
	Ret        int          `json:"Ret"`
	ErrCode    int          `json:"ErrCode"`
	ErrMsg     string       `json:"ErrMsg"`
	StackTrace string       `json:"StackTrace"`
	Data       *IOAAuthData `json:"Data"`
}

// IOAAuthData holds the SSO-issued ticket and core employee fields.
type IOAAuthData struct {
	Key          string `json:"Key"`
	Expiration   string `json:"Expiration"`
	IsPersistent bool   `json:"IsPersistent"`
	IssueDate    string `json:"IssueDate"`
	StaffId      int    `json:"StaffId"`
	LoginName    string `json:"LoginName"`
	ChineseName  string `json:"ChineseName"`
	DeptId       int    `json:"DeptId"`
	DeptName     string `json:"DeptName"`
	Version      int    `json:"Version"`
	Token        string `json:"Token"`
	Ticket       string `json:"Ticket"`
}

// SignUser builds an HMAC-SHA256-signed User session string for safe Cookie storage.
func SignUser(u *User, secret string) (string, error) {
	if u == nil {
		return "", errors.New("user is nil")
	}
	payload, err := json.Marshal(u)
	if err != nil {
		return "", err
	}
	b64Payload := base64.RawURLEncoding.EncodeToString(payload)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(b64Payload))
	sig := hex.EncodeToString(mac.Sum(nil))
	return fmt.Sprintf("%s.%s", b64Payload, sig), nil
}

// ParseSignedUser parses and verifies a session string signed by SignUser.
func ParseSignedUser(tokenStr, secret string) (*User, error) {
	parts := strings.Split(tokenStr, ".")
	if len(parts) != 2 {
		return nil, errors.New("invalid token format")
	}
	b64Payload, sig := parts[0], parts[1]
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(b64Payload))
	expectedSig := hex.EncodeToString(mac.Sum(nil))
	if !hmac.Equal([]byte(sig), []byte(expectedSig)) {
		return nil, errors.New("invalid token signature")
	}

	raw, err := base64.RawURLEncoding.DecodeString(b64Payload)
	if err != nil {
		return nil, err
	}
	var u User
	if err := json.Unmarshal(raw, &u); err != nil {
		return nil, err
	}
	return &u, nil
}

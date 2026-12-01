package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"agentflow/internal/gitwork"
	"agentflow/internal/gongfeng"

	"github.com/gin-gonic/gin"
)

// Gongfeng (TGit) currently provides a GitLab v3 compatible API (the v4 path does not exist).
// The verification target is the PAT applied by the user on the Gongfeng "Personal Access Token" page, not the private token;
// Repository cloning/push requires two permission scopes: read_repository and write_repository.
// Accessing /personal_access_tokens/self without a token returns 401, indicating that the endpoint exists.
// Gongfeng will also return 404 at this endpoint for usable personal access tokens, and the token type cannot be determined based on this.
// Only the private_token in /user is the same as the filled-in token, which is the private token that cannot be cloned from the repository.
var gongfengAPIBase string

var requiredGitTokenScopes = []string{"read_repository", "write_repository"}

type gitTokenVerifyResult struct {
	Valid              bool     `json:"valid"`
	RepositoryReadable bool     `json:"repositoryReadable,omitempty"`
	Login              string   `json:"login,omitempty"`
	Scopes             []string `json:"scopes,omitempty"`
	Missing            []string `json:"missing,omitempty"`
	Error              string   `json:"error,omitempty"`
}

// verifyGitToken verifies whether the GitHub Git Token of the currently logged in user is valid.
// GET verifies the saved token; POST can bring the unsaved token in body.token.
// Let the user click verify directly after filling in the form. The token is only sent to the fixed GitHub API address and will not be dropped into the database.
// Always return 200+ structured results, based on which the front end displays the verification conclusion.
func (h *usersHandlers) verifyGitToken(c *gin.Context) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		c.JSON(http.StatusBadRequest, gitTokenVerifyResult{Error: "valid user id is required"})
		return
	}
	current, ok := h.requestUser(c.Request, false)
	if !ok || current.ID != id {
		c.JSON(http.StatusForbidden, gitTokenVerifyResult{Error: "Only the credentials of the currently logged in user can be verified"})
		return
	}
	token := ""
	if c.Request.Method == http.MethodPost {
		var req struct {
			Token string `json:"token"`
		}
		if !decode(c, &req) {
			return
		}
		token = strings.TrimSpace(req.Token)
	}
	if token == "" {
		if h.repo == nil {
			c.JSON(http.StatusOK, gitTokenVerifyResult{Error: "Storage is not available"})
			return
		}
		if credential, ok := h.repo.GitHTTPCredentialForHost(c.Request.Context(), id, "github.com"); ok {
			token = credential.Token
		}
	}
	_, token = gitwork.SplitToken(token)
	if token == "" {
		c.JSON(http.StatusOK, gitTokenVerifyResult{Error: "Git Token has not been configured yet, please fill it in personal configuration first"})
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 10*time.Second)
	defer cancel()
	c.JSON(http.StatusOK, verifyGitHubToken(ctx, token))
}

func verifyGitHubToken(ctx context.Context, token string) gitTokenVerifyResult {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.github.com/user", nil)
	if err != nil {
		return gitTokenVerifyResult{Error: "Invalid verification request"}
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	client := &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(req)
	if err != nil {
		return gitTokenVerifyResult{Error: "Could not reach GitHub"}
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return gitTokenVerifyResult{Error: fmt.Sprintf("GitHub returned HTTP %d; check your token", res.StatusCode)}
	}
	var user struct {
		Login string `json:"login"`
	}
	if json.NewDecoder(io.LimitReader(res.Body, 64<<10)).Decode(&user) != nil || user.Login == "" {
		return gitTokenVerifyResult{Error: "Invalid GitHub response"}
	}
	// Fine-grained token permissions are repository-specific; /user validates
	// identity only. Repository access is verified when cloning or importing.
	return gitTokenVerifyResult{Valid: true, Login: user.Login}
}

func verifyGongfengToken(ctx context.Context, token string) gitTokenVerifyResult {
	scopes, login, err := gongfengTokenSelf(ctx, token)
	if err != nil {
		return gitTokenVerifyResult{Valid: false, Error: err.Error()}
	}
	missing := missingGitTokenScopes(scopes, requiredGitTokenScopes)
	return gitTokenVerifyResult{Valid: len(missing) == 0, Login: login, Scopes: scopes, Missing: missing}
}

// gongfengTokenSelf preferentially uses /personal_access_tokens/self to read the permission range.
// This endpoint also returns 404 for valid personal access tokens. At this time, return /user: the private token will appear unchanged in
// private_token field should be rejected; other tokens that can pass /user are considered valid as master.
func gongfengTokenSelf(ctx context.Context, token string) ([]string, string, error) {
	base := gongfengAPIBase
	if base == "" {
		base = gongfeng.ConfigFromEnv().APIBase
	}
	if base == "" {
		return nil, "", errors.New("The server is not configured with a Gongfeng host and cannot verify the Gongfeng token.")
	}
	client := &http.Client{
		Timeout:       10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := gongfengDo(ctx, client, base+"/personal_access_tokens/self", token)
	if err != nil {
		return nil, "", fmt.Errorf("Unable to connect to Gongfeng: %w", err)
	}
	defer resp.Body.Close()
	var info struct {
		Scopes  []string `json:"scopes"`
		Active  bool     `json:"active"`
		Revoked bool     `json:"revoked"`
		User    struct {
			Username string `json:"username"`
		} `json:"user"`
	}
	if resp.StatusCode == http.StatusNotFound {
		login, err := gongfengTokenUser(ctx, client, base, token)
		if err != nil {
			return nil, "", err
		}
		return nil, login, nil
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return nil, "", errors.New("The token is invalid or expired: Please make sure you fill in the Gongfeng \"Personal Access Token\"")
	}
	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("Gongfeng returned HTTP %d", resp.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&info); err != nil {
		return nil, "", fmt.Errorf("GongfengThe returned content cannot be parsed (HTTP %d)", resp.StatusCode)
	}
	if info.Revoked || !info.Active {
		return nil, "", errors.New("Token has been revoked or inactivated")
	}
	return info.Scopes, info.User.Username, nil
}

func gongfengTokenUser(ctx context.Context, client *http.Client, base, token string) (string, error) {
	resp, err := gongfengDo(ctx, client, base+"/user", token)
	if err != nil {
		return "", fmt.Errorf("Unable to connect to Gongfeng: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return "", errors.New("The token is invalid or expired: Please make sure you fill in the Gongfeng \"Personal Access Token\"")
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("Gongfeng returned HTTP %d", resp.StatusCode)
	}
	var user struct {
		Username     string `json:"username"`
		PrivateToken string `json:"private_token"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&user); err != nil {
		return "", errors.New("The user information returned by Gongfeng cannot be parsed, please try again later.")
	}
	if user.PrivateToken != "" && user.PrivateToken == token {
		return "", errors.New("The current configuration is Gongfeng \"Private Token\", which can only be used for API and cannot be cloned or pushed to the repository. Please create a \"Personal Access Token\" in Gongfeng \"Personal Configuration → Account\", check the read_repository and write_repository permissions, then replace and save")
	}
	return user.Username, nil
}

// gongfengDo sends the token as a private token, then retries with a bearer
// header. Personal access tokens use the first form. OAuth access tokens are
// rejected as PRIVATE-TOKEN and accepted as Authorization: Bearer.
func gongfengDo(ctx context.Context, client *http.Client, rawURL, token string) (*http.Response, error) {
	resp, err := gongfengDoOnce(ctx, client, rawURL, token, false)
	if err != nil || (resp.StatusCode != http.StatusUnauthorized && resp.StatusCode != http.StatusForbidden) {
		return resp, err
	}
	resp.Body.Close()
	return gongfengDoOnce(ctx, client, rawURL, token, true)
}

func gongfengDoOnce(ctx context.Context, client *http.Client, rawURL, token string, bearer bool) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	if bearer {
		req.Header.Set("Authorization", "Bearer "+token)
	} else {
		req.Header.Set("PRIVATE-TOKEN", token)
	}
	return client.Do(req)
}

func missingGitTokenScopes(scopes, required []string) []string {
	if len(scopes) == 0 {
		// When the self endpoint does not return a scope, "cannot read" cannot be reported as "lack of permissions".
		return nil
	}
	set := make(map[string]bool, len(scopes))
	for _, s := range scopes {
		set[s] = true
	}
	var missing []string
	for _, s := range required {
		if !set[s] {
			missing = append(missing, s)
		}
	}
	return missing
}

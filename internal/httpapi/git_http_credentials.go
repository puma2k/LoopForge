package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"agentflow/internal/domain"
	"agentflow/internal/gitegress"
	"agentflow/internal/gitwork"
	"agentflow/internal/repo"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// gitHTTPVerifyClient reaches user-configured hosts; tests replace it.
var gitHTTPVerifyClient = gitegress.Client

type gitHTTPCredentialInput struct {
	ID       string `json:"id"`
	Host     string `json:"host"`
	Name     string `json:"name"`
	Platform string `json:"platform"`
	Username string `json:"username"`
	Token    string `json:"token"`
}

func (h *usersHandlers) gitHTTPCredentials(c *gin.Context) {
	id, ok := h.gitHTTPCredentialOwner(c)
	if !ok {
		return
	}
	switch c.Request.Method {
	case http.MethodPut:
		var input gitHTTPCredentialInput
		if !decodeLimit(c, &input, 16<<10) {
			return
		}
		cred, err := h.gitHTTPCredentialFromInput(c.Request.Context(), id, input)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		if err := h.repo.SaveGitHTTPCredential(id, input.ID, cred); err != nil {
			respondGitHTTPCredentialError(c, err)
			return
		}
	case http.MethodDelete:
		if err := h.repo.DeleteGitHTTPCredential(id, c.Param("credID")); err != nil {
			respondGitHTTPCredentialError(c, err)
			return
		}
	}
	creds, err := h.repo.GitHTTPCredentials(id)
	if err != nil {
		respond(c, err)
		return
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, creds)
}

func (h *usersHandlers) gitHTTPCredentialOwner(c *gin.Context) (int64, bool) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "valid user id is required"})
		return 0, false
	}
	if user, ok := h.requestUser(c.Request, false); !ok || user.ID != id {
		c.JSON(http.StatusForbidden, gin.H{"error": "Only the Git access token of the currently logged in user can be managed"})
		return 0, false
	}
	return id, true
}

func respondGitHTTPCredentialError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, repo.ErrGitHTTPTokenRequired), errors.Is(err, repo.ErrGitHTTPCredentialManaged):
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
	case errors.Is(err, repo.ErrGitHTTPCredentialExists):
		c.JSON(http.StatusConflict, gin.H{"error": err.Error()})
	case errors.Is(err, repo.ErrGitHTTPHostUnauthorized):
		c.JSON(http.StatusForbidden, gin.H{"error": err.Error()})
	case errors.Is(err, gorm.ErrRecordNotFound):
		c.JSON(http.StatusNotFound, gin.H{"error": "The access token for this host no longer exists"})
	default:
		respond(c, err)
	}
}

// gitHTTPCredentialFromInput validates the form. The platform defaults to
// GitHub for github.com and "other" elsewhere.
func (h *usersHandlers) gitHTTPCredentialFromInput(ctx context.Context, userID int64, input gitHTTPCredentialInput) (domain.GitHTTPCredentialSecret, error) {
	endpoint, err := domain.ParseGitHTTPEndpoint(input.Host)
	if err != nil {
		return domain.GitHTTPCredentialSecret{}, err
	}
	name := strings.TrimSpace(input.Name)
	if name == "" || utf8.RuneCountInString(name) > 80 {
		return domain.GitHTTPCredentialSecret{}, errors.New("Please enter a credential name between 1 and 80 characters")
	}
	host := endpoint.Scope()
	platform := domain.GitPlatformOther
	if host == "github.com" {
		platform = domain.GitPlatformGitHub
	}
	if endpoint.Scheme != "http" && strings.TrimSpace(input.Platform) != "" {
		var ok bool
		if platform, ok = domain.NormalizeGitPlatform(input.Platform); !ok {
			return domain.GitHTTPCredentialSecret{}, errors.New("The platform can only be github, gitlab or other")
		}
	}
	username := strings.TrimSpace(input.Username)
	if len(username) > 128 || strings.ContainsRune(username, ':') || strings.IndexFunc(username, unicode.IsControl) >= 0 {
		return domain.GitHTTPCredentialSecret{}, errors.New("Username cannot exceed 128 characters and cannot contain colons or control characters")
	}
	token := strings.TrimSpace(input.Token)
	if len(token) > 4096 || strings.IndexFunc(token, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
		return domain.GitHTTPCredentialSecret{}, errors.New("Access token cannot exceed 4096 characters and cannot contain whitespace or control characters")
	}
	return domain.GitHTTPCredentialSecret{
		GitHTTPCredential: domain.GitHTTPCredential{
			Name: name, Platform: platform, Host: host, Username: username},
		Token: token,
	}, nil
}

// verifyGitHTTPCredential checks the provider account or read access to a
// plaintext Git repository.
func (h *usersHandlers) verifyGitHTTPCredential(c *gin.Context) {
	id, ok := h.gitHTTPCredentialOwner(c)
	if !ok {
		return
	}
	cred, ok := h.repo.GitHTTPCredentialByID(c.Request.Context(), id, c.Param("credID"))
	if !ok {
		c.JSON(http.StatusNotFound, gitTokenVerifyResult{Error: "The access token for this host no longer exists"})
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 15*time.Second)
	defer cancel()
	if strings.HasPrefix(cred.Host, "http://") {
		var input struct {
			RepoURL string `json:"repoUrl"`
		}
		if !decodeLimit(c, &input, 8<<10) {
			return
		}
		c.JSON(http.StatusOK, h.verifyPlainGitRepository(ctx, cred, input.RepoURL))
		return
	}
	c.JSON(http.StatusOK, verifyGitHTTPToken(ctx, cred, gitHTTPVerifyClient(h.repo.PlatformGitHTTPSAddresses)))
}

func (h *usersHandlers) verifyPlainGitRepository(ctx context.Context, cred domain.GitHTTPCredentialSecret, raw string) gitTokenVerifyResult {
	remote, _, err := gitwork.GitHTTPRepositoryURL(raw)
	if err != nil {
		return gitTokenVerifyResult{Error: err.Error()}
	}
	endpoint, ok := gitwork.GitHTTPRemoteEndpoint(remote)
	if !ok || endpoint.Scope() != cred.Host || endpoint.Scheme != "http" {
		return gitTokenVerifyResult{Error: "The repository address must be consistent with the HTTP host and port of this token"}
	}
	authorized, err := h.repo.PlatformGitHTTPHostAuthorized(ctx, endpoint.Authority)
	if err != nil {
		return gitTokenVerifyResult{Error: "Unable to read Git host authorization at the moment, please try again later"}
	}
	if !authorized {
		return gitTokenVerifyResult{Error: repo.ErrGitHTTPHostUnauthorized.Error()}
	}
	workspace, err := os.MkdirTemp("", "loopforge-git-access-")
	if err != nil {
		return gitTokenVerifyResult{Error: "The Git verification directory cannot be created at the moment"}
	}
	defer os.RemoveAll(workspace)
	ctx = gitwork.WithHTTPCredentials(ctx, map[string]gitwork.HTTPCredential{
		cred.Host: {Username: cred.GitUsername(), Token: cred.Token},
	})
	if _, err := gitwork.Run(ctx, workspace, "ls-remote", "--", remote); err != nil {
		return gitTokenVerifyResult{Error: "Unable to read the repository, please check the repository address, HTTP host authorization and token read permissions"}
	}
	return gitTokenVerifyResult{RepositoryReadable: true}
}

func verifyGitHTTPToken(ctx context.Context, cred domain.GitHTTPCredentialSecret, client *http.Client) gitTokenVerifyResult {
	if cred.Managed {
		return verifyGongfengToken(ctx, cred.Token)
	}
	base := cred.APIBase()
	if base == "" {
		return gitTokenVerifyResult{Error: "The platform does not support online verification, and the token will be used during Git operations."}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/user", nil)
	if err != nil {
		return gitTokenVerifyResult{Error: "Invalid verification request"}
	}
	req.Header.Set(cred.APIAuthHeader())
	if cred.Platform == domain.GitPlatformGitHub {
		req.Header.Set("Accept", "application/vnd.github+json")
	}
	res, err := client.Do(req)
	switch {
	case errors.Is(err, gitegress.ErrNonPublicAddress):
		return gitTokenVerifyResult{Error: "This Git HTTP host has not been authorized. Please contact the platform administrator to register it in \"Git Host Trust\"."}
	case errors.Is(err, gitegress.ErrHTTPSAddressChanged):
		return gitTokenVerifyResult{Error: "The Git host resolution address has changed. Please contact the platform administrator to update the HTTP authorization of the host."}
	case errors.Is(err, gitegress.ErrHTTPSHostLookup):
		return gitTokenVerifyResult{Error: "Unable to read the Git host authorization at the moment, please try again later."}
	case err != nil:
		return gitTokenVerifyResult{Error: fmt.Sprintf("Unable to connect %s: %v", cred.Host, err)}
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return gitTokenVerifyResult{Error: fmt.Sprintf("%s returns HTTP %d, please check the token", cred.Host, res.StatusCode)}
	}
	var user struct {
		Login    string `json:"login"`
		Username string `json:"username"`
	}
	if json.NewDecoder(io.LimitReader(res.Body, 64<<10)).Decode(&user) != nil {
		return gitTokenVerifyResult{Error: fmt.Sprintf("%s returned an unrecognized response", cred.Host)}
	}
	login := user.Login
	if cred.Platform == domain.GitPlatformGitLab {
		login = user.Username
	}
	if login == "" {
		return gitTokenVerifyResult{Error: fmt.Sprintf("%s returned an unrecognized response", cred.Host)}
	}
	// Repository permissions are per repository; /user proves identity only.
	return gitTokenVerifyResult{Valid: true, Login: login}
}

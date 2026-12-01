package httpapi

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"agentflow/internal/domain"
	"agentflow/internal/gitegress"
	"agentflow/internal/gitwork"
	"agentflow/internal/repo"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

const (
	platformSSHHostRevisionMaxChars     = 64
	platformSSHHostLegacyRevisionPrefix = "~"
)

type sshHostTrustHandlers struct {
	*deps
	hosts          *repo.SSHHostTrustRepo
	runnerControls *runnerControlHub
}

type platformSSHHostInput struct {
	Host       string                `json:"host"`
	PublicKeys string                `json:"publicKeys"`
	Probe      *platformSSHHostProbe `json:"probe"`
}

type platformSSHHostProbe struct {
	RunnerID string `json:"runnerId"`
}

type platformSSHHostView struct {
	repo.PlatformGitSSHHost
	Fingerprints []string `json:"fingerprints"`
	Invalid      bool     `json:"invalid,omitempty"`
	InvalidHost  bool     `json:"invalidHost,omitempty"`
}

func (h *sshHostTrustHandlers) list(c *gin.Context) {
	if !h.isPlatformAdmin(c.Request) {
		c.JSON(http.StatusForbidden, gin.H{"error": "Only platform administrators can manage Git SSH host trusts"})
		return
	}
	hosts, err := h.hosts.ListPlatformGitSSHHosts(c.Request.Context())
	if err != nil {
		respond(c, err)
		return
	}
	views := make([]platformSSHHostView, 0, len(hosts))
	for _, host := range hosts {
		host.Revision = platformSSHHostRevisionToken(host.Revision)
		scope, scopeErr := gitwork.SSHHostScope(host.Host)
		invalidHost := scopeErr != nil || scope != host.Host
		view, err := platformSSHHostWithFingerprints(host)
		if err != nil || invalidHost {
			host.PublicKeys = ""
			view = platformSSHHostView{PlatformGitSSHHost: host, Fingerprints: []string{}, Invalid: true, InvalidHost: invalidHost}
		}
		views = append(views, view)
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, views)
}

func readPlatformSSHHostInput(c *gin.Context) (platformSSHHostInput, bool) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 2*gitwork.MaxSSHHostPublicKeyBytes)
	var input platformSSHHostInput
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid Git SSH host trust configuration"})
		return platformSSHHostInput{}, false
	}
	if pathHost := c.Param("host"); pathHost != "" {
		input.Host = pathHost
	}
	host, err := gitwork.SSHHostScope(input.Host)
	if err != nil || len(host) > 260 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Please enter the SSH hostname, optionally with port"})
		return platformSSHHostInput{}, false
	}
	input.Host = host
	return input, true
}

func platformSSHHostWithFingerprints(host repo.PlatformGitSSHHost) (platformSSHHostView, error) {
	keys, fingerprints, err := gitwork.NormalizeSSHHostPublicKeys(host.PublicKeys)
	host.PublicKeys = keys
	return platformSSHHostView{PlatformGitSSHHost: host, Fingerprints: fingerprints}, err
}

func (h *sshHostTrustHandlers) preview(c *gin.Context) {
	if !h.platformAdminWrite(c) {
		return
	}
	input, ok := readPlatformSSHHostInput(c)
	if !ok {
		return
	}
	if input.Probe != nil {
		if strings.TrimSpace(input.PublicKeys) != "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "Please choose to read the host public key or check the manually entered public key"})
			return
		}
		key, err := h.probeSSHHostKey(c.Request, input.Host, strings.TrimSpace(input.Probe.RunnerID))
		if err != nil {
			respond(c, err)
			return
		}
		input.PublicKeys = key
	}
	entry, err := platformSSHHostWithFingerprints(repo.PlatformGitSSHHost{Host: input.Host, PublicKeys: input.PublicKeys})
	if err != nil {
		status := http.StatusBadRequest
		if input.Probe != nil {
			status = http.StatusBadGateway
		}
		c.JSON(status, gin.H{"error": err.Error()})
		return
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, entry)
}

func (h *sshHostTrustHandlers) probeSSHHostKey(r *http.Request, host, runnerID string) (string, error) {
	if runnerID == "" {
		key, err := gitwork.ProbeSSHHostPublicKey(r.Context(), host, gitegress.DialContext)
		if err != nil {
			return "", HTTPError{Status: http.StatusBadGateway, Message: err.Error()}
		}
		return key, nil
	}
	user, authenticated := h.requestUser(r, true)
	if !authenticated || user.ID <= 0 {
		return "", HTTPError{Status: http.StatusForbidden, Message: "Please select the execution machine you bind to"}
	}
	runner, found := h.repo.Runner(runnerID)
	if !found {
		return "", HTTPError{Status: http.StatusNotFound, Message: "The execution machine does not exist"}
	}
	if runner.OwnerUserID != user.ID {
		return "", HTTPError{Status: http.StatusForbidden, Message: "Please select the execution machine you bind to"}
	}
	if runner.Status != domain.RunnerStatusOnline || h.runnerControls == nil {
		return "", HTTPError{Status: http.StatusServiceUnavailable, Message: "The execution machine is not connected yet, please try again later."}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()
	response, err := h.runnerControls.requestWorkspace(ctx, runner.ID, domain.RunnerWorkspaceRequest{
		Operation:         domain.RunnerWorkspaceOperationSSHHostKeyProbe,
		SSHHostKeyAddress: host, SSHHostKeyOwnerID: user.ID,
	})
	if errors.Is(err, context.DeadlineExceeded) {
		return "", HTTPError{Status: http.StatusGatewayTimeout, Message: "Executing machine read SSH Host public key timed out"}
	}
	if err != nil {
		return "", HTTPError{Status: http.StatusServiceUnavailable, Message: "Unable to connect to the execution machine, please try again later."}
	}
	if response.Error != "" && response.Status >= 400 && response.Status < 600 {
		return "", HTTPError{Status: response.Status, Message: response.Error}
	}
	var key string
	if response.Status != http.StatusOK || len(response.Payload) > 2*gitwork.MaxSSHHostPublicKeyBytes ||
		json.Unmarshal(response.Payload, &key) != nil {
		return "", HTTPError{Status: http.StatusBadGateway, Message: "The execution machine returned an invalid SSH host public key"}
	}
	return key, nil
}

// Generated revisions already fit in an HTTP entity-tag. Encode legacy values
// with characters that browsers cannot put in an If-Match header.
func platformSSHHostRevisionToken(revision string) string {
	if !strings.HasPrefix(revision, platformSSHHostLegacyRevisionPrefix) &&
		strings.IndexFunc(revision, func(c rune) bool {
			return c <= ' ' || c > '~' || c == '"' || c == '\\'
		}) == -1 {
		return revision
	}
	return platformSSHHostLegacyRevisionPrefix + base64.RawURLEncoding.EncodeToString([]byte(revision))
}

func readPlatformGitHostRevision(c *gin.Context) (string, bool) {
	value := strings.TrimSpace(c.GetHeader("If-Match"))
	if value == "" {
		c.JSON(http.StatusPreconditionRequired, gin.H{"error": "reopen the host trust record before continuing"})
		return "", false
	}
	token, unquoteErr := strconv.Unquote(value)
	revision := token
	var decodeErr error
	if encoded, ok := strings.CutPrefix(token, platformSSHHostLegacyRevisionPrefix); ok {
		var raw []byte
		raw, decodeErr = base64.RawURLEncoding.Strict().DecodeString(encoded)
		revision = string(raw)
	}
	if unquoteErr != nil || decodeErr != nil || utf8.RuneCountInString(revision) > platformSSHHostRevisionMaxChars ||
		value != strconv.Quote(token) || token != platformSSHHostRevisionToken(revision) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid host trust record version"})
		return "", false
	}
	return revision, true
}

func respondPlatformSSHHostWriteError(c *gin.Context, err error) {
	if errors.Is(err, repo.ErrPlatformGitSSHHostChanged) {
		c.JSON(http.StatusPreconditionFailed, gin.H{
			"code":  "ssh_host_trust_changed",
			"error": "host trust record changed; reopen the record and verify the public key",
		})
		return
	}
	respond(c, err)
}

func (h *sshHostTrustHandlers) save(c *gin.Context) {
	if !h.platformAdminWrite(c) {
		return
	}
	input, ok := readPlatformSSHHostInput(c)
	if !ok {
		return
	}
	if input.Probe != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "verify the fingerprint before submitting the public key"})
		return
	}
	entry, err := platformSSHHostWithFingerprints(repo.PlatformGitSSHHost{Host: input.Host, PublicKeys: input.PublicKeys})
	if err != nil {
		respond(c, err)
		return
	}
	ctx := c.Request.Context()
	if c.Request.Method == http.MethodPost {
		err := h.hosts.CreatePlatformGitSSHHost(ctx, &entry.PlatformGitSSHHost)
		if errors.Is(err, gorm.ErrDuplicatedKey) {
			c.JSON(http.StatusConflict, gin.H{"error": "this host is already registered; update the existing record"})
			return
		}
		if err != nil {
			respond(c, err)
			return
		}
		c.Header("ETag", strconv.Quote(entry.Revision))
		c.JSON(http.StatusCreated, entry)
		return
	}
	revision, ok := readPlatformGitHostRevision(c)
	if !ok {
		return
	}
	if err := h.hosts.UpdatePlatformGitSSHHost(ctx, &entry.PlatformGitSSHHost, revision); err != nil {
		respondPlatformSSHHostWriteError(c, err)
		return
	}
	c.Header("ETag", strconv.Quote(entry.Revision))
	c.JSON(http.StatusOK, entry)
}

func (h *sshHostTrustHandlers) remove(c *gin.Context) {
	if !h.platformAdminWrite(c) {
		return
	}
	var host string
	if pathHost := c.Param("host"); pathHost != "" {
		var err error
		host, err = gitwork.SSHHostScope(pathHost)
		if err != nil || len(host) > 260 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "Please enter the SSH hostname, optionally with port"})
			return
		}
	} else {
		// Use the stored identifier even when it cannot be normalized to an SSH endpoint.
		hosts := c.QueryArray("host")
		if len(hosts) != 1 || utf8.RuneCountInString(hosts[0]) > 260 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "provide exactly one hostname for the host trust record"})
			return
		}
		host = hosts[0]
	}
	revision, ok := readPlatformGitHostRevision(c)
	if !ok {
		return
	}
	if err := h.hosts.DeletePlatformGitSSHHost(c.Request.Context(), host, revision); err != nil {
		respondPlatformSSHHostWriteError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

package httpapi

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"agentflow/internal/gitwork"
	"agentflow/internal/repo"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

func (h *usersHandlers) gitSSHKeys(c *gin.Context) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "valid user id is required"})
		return
	}
	if user, ok := h.requestUser(c.Request, false); !ok || user.ID != id {
		c.JSON(http.StatusForbidden, gin.H{"error": "Only the Git SSH key of the currently logged in user can be managed"})
		return
	}
	switch c.Request.Method {
	case http.MethodPut:
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 32<<10)
		var input struct {
			ID         string `json:"id"`
			Host       string `json:"host"`
			Name       string `json:"name"`
			PrivateKey string `json:"privateKey"`
		}
		if !decode(c, &input) {
			return
		}
		host, err := gitwork.SSHHostScope(input.Host)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		name := strings.TrimSpace(input.Name)
		if name == "" || utf8.RuneCountInString(name) > 80 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "Please enter a key name between 1 and 80 characters"})
			return
		}
		privateKey := strings.TrimSpace(input.PrivateKey)
		if privateKey != "" {
			privateKey, err = gitwork.NormalizeSSHPrivateKey(privateKey)
			if err != nil {
				c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
				return
			}
		}
		if err := h.repo.SaveGitSSHKey(id, input.ID, host, name, privateKey); err != nil {
			if errors.Is(err, gitwork.ErrSSHKeyRequired) {
				c.JSON(http.StatusBadRequest, gin.H{"error": "Please paste the private key when adding the key"})
				return
			}
			if errors.Is(err, repo.ErrGitSSHKeyExists) {
				c.JSON(http.StatusConflict, gin.H{"error": err.Error()})
				return
			}
			if errors.Is(err, gorm.ErrRecordNotFound) {
				c.JSON(http.StatusNotFound, gin.H{"error": "The key for this host no longer exists"})
				return
			}
			respond(c, err)
			return
		}
	case http.MethodDelete:
		if err := h.repo.DeleteGitSSHKey(id, c.Param("keyID")); err != nil {
			respond(c, err)
			return
		}
	}
	keys, err := h.repo.GitSSHKeyDescriptions(id)
	if err != nil {
		respond(c, err)
		return
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, keys)
}

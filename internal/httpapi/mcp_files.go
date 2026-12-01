package httpapi

import (
	"fmt"
	"mime/multipart"
	"net/http"
	"path"
	"strings"

	"agentflow/internal/domain"
	"agentflow/internal/repo"

	"github.com/gin-gonic/gin"
)

func (h *mcpHandlers) editableMCP(c *gin.Context, id string) (domain.MCPServerDefinition, bool) {
	server, ok := h.repo.MCPServer(id)
	if !ok {
		c.JSON(http.StatusNotFound, map[string]string{"error": "MCP does not exist"})
		return server, false
	}
	if !h.allowMCPServerWrite(c, server) {
		return server, false
	}
	if server.MarketID != "" {
		c.JSON(http.StatusBadRequest, map[string]string{"error": "Market MCP Unable to upload custom programs"})
		return server, false
	}
	return server, true
}

// mcpFiles accepts a folder upload or ZIP and replaces the MCP source tree.
func (h *mcpHandlers) mcpFiles(c *gin.Context) {
	id := strings.TrimSpace(c.Param("id"))
	if _, ok := h.editableMCP(c, id); !ok {
		return
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, skillUploadBodyLimit)
	if err := c.Request.ParseMultipartForm(32 << 20); err != nil {
		c.JSON(400, map[string]string{"error": "The upload content is invalid or exceeds the 65MB request limit"})
		return
	}
	form, _ := c.MultipartForm()
	headers := form.File["files"]
	if len(headers) == 0 {
		c.JSON(400, map[string]string{"error": "Missing upload file named files"})
		return
	}
	logical := form.Value["paths"]
	if len(logical) > 0 && len(logical) != len(headers) {
		c.JSON(400, map[string]string{"error": "The number of paths is inconsistent with the number of files"})
		return
	}
	type plainPart struct {
		path   string
		header *multipart.FileHeader
	}
	var plain []plainPart
	var inputs []repo.SkillFileInput
	seen := map[string]bool{}
	for i, header := range headers {
		name := header.Filename
		if i < len(logical) && strings.TrimSpace(logical[i]) != "" {
			name = logical[i]
		}
		if strings.EqualFold(path.Ext(name), ".zip") {
			items, err := readSkillZip(header, seen, domain.MCPFileMaxBytes)
			if err != nil {
				c.JSON(400, map[string]string{"error": err.Error()})
				return
			}
			inputs = append(inputs, items...)
			continue
		}
		clean, err := cleanUploadPath(name)
		if err != nil {
			c.JSON(400, map[string]string{"error": err.Error()})
			return
		}
		plain = append(plain, plainPart{clean, header})
	}
	names := make([]string, len(plain))
	for i, p := range plain {
		names[i] = p.path
	}
	names, err := stripUploadTopDir(names)
	if err != nil {
		c.JSON(400, map[string]string{"error": err.Error()})
		return
	}
	for i := range plain {
		plain[i].path = names[i]
	}
	for _, part := range plain {
		if seen[part.path] {
			c.JSON(409, map[string]string{"error": fmt.Sprintf("Duplicate path exists in upload %s", part.path)})
			return
		}
		seen[part.path] = true
		content, err := readBoundedPart(part.header, domain.MCPFileMaxBytes)
		if err != nil {
			c.JSON(400, map[string]string{"error": err.Error()})
			return
		}
		inputs = append(inputs, repo.SkillFileInput{Path: part.path, Content: content})
	}
	var total int64
	for _, item := range inputs {
		total += int64(len(item.Content))
	}
	if len(inputs) > domain.MCPMaxFileCount || total > domain.MCPTotalMaxBytes {
		c.JSON(400, map[string]string{"error": "MCP The number or total number of files exceeds the limit"})
		return
	}
	if err := h.repo.PutMCPFiles(id, inputs); err != nil {
		respond(c, err)
		return
	}
	saved, _ := h.repo.MCPServer(id)
	c.JSON(200, domain.PublicMCPServer(saved))
}

func (h *mcpHandlers) mcpFile(c *gin.Context) {
	id := strings.TrimSpace(c.Param("id"))
	filePath := strings.TrimPrefix(c.Param("path"), "/")
	if _, ok := h.editableMCP(c, id); !ok {
		return
	}
	if err := domain.ValidateRelativeFilePath(filePath); err != nil {
		c.JSON(400, map[string]string{"error": err.Error()})
		return
	}
	switch c.Request.Method {
	case http.MethodGet:
		content, ok := h.repo.MCPFileContent(id, filePath)
		if !ok {
			c.JSON(404, map[string]string{"error": "file not found"})
			return
		}
		c.Header("Content-Disposition", fmt.Sprintf("attachment; filename*=UTF-8''%s", pathEscapeRFC5987(path.Base(filePath))))
		c.Data(200, "application/octet-stream", content)
	case http.MethodDelete:
		if err := h.repo.DeleteMCPFile(id, filePath); err != nil {
			respond(c, err)
			return
		}
		saved, _ := h.repo.MCPServer(id)
		c.JSON(200, domain.PublicMCPServer(saved))
	default:
		c.JSON(405, map[string]string{"error": "method not allowed"})
	}
}

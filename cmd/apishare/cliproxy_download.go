package main

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"mime"
	"net/http"
	"os"
	"strings"
	"unicode"

	"github.com/gin-gonic/gin"
)

func downloadPoolCredentials(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	c.Header("X-Content-Type-Options", "nosniff")
	// A cross-origin HTML form must not trigger an authenticated download.
	if c.ContentType() != "application/json" {
		c.JSON(415, gin.H{"error": "请使用 JSON 请求下载凭据"})
		return
	}
	var req struct {
		Names []string `json:"names"`
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 32<<10)
	if c.ShouldBindJSON(&req) != nil || len(req.Names) == 0 || len(req.Names) > 100 {
		c.JSON(400, gin.H{"error": "每次请选择 1–100 个账号"})
		return
	}
	seen := make(map[string]bool, len(req.Names))
	for _, name := range req.Names {
		key := strings.ToLower(name)
		if !validCoreCredentialName(name) || strings.IndexFunc(name, unicode.IsControl) >= 0 || seen[key] {
			c.JSON(400, gin.H{"error": "凭据文件名无效或重复"})
			return
		}
		seen[key] = true
	}

	// Validate the entire selection before sending any attachment bytes.
	manager := requestCLIProxyCore(c)
	files := make([][]byte, len(req.Names))
	total := 0
	for i, name := range req.Names {
		document, err := manager.ReadCredentialDocument(name)
		if os.IsNotExist(err) {
			c.JSON(404, gin.H{"error": "所选凭据不在当前账号池，请刷新后重试"})
			return
		}
		if err != nil {
			c.JSON(422, gin.H{"error": "无法读取所选凭据，请检查文件格式和大小"})
			return
		}
		// The gateway may have injected a separate proxy username/password.
		delete(document, "proxy_url")
		delete(document, "proxy-url")
		delete(document, migrationMarker)
		files[i], err = json.Marshal(document)
		if err != nil || len(document) == 0 {
			c.JSON(422, gin.H{"error": "所选凭据没有可下载的有效内容"})
			return
		}
		total += len(files[i])
		if total > 16<<20 {
			c.JSON(413, gin.H{"error": "所选凭据超过 16 MB，请分批下载"})
			return
		}
	}
	filename, mediaType, data := req.Names[0], "application/json", files[0]
	if len(files) > 1 {
		filename = fmt.Sprintf("cliproxy-pool-%d.zip", requestCLIProxyPoolID(c))
		mediaType = "application/zip"
		var err error
		data, err = poolCredentialArchive(req.Names, files)
		if err != nil {
			c.JSON(500, gin.H{"error": "凭据打包失败，请重试"})
			return
		}
	}
	c.Header("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": filename}))
	c.Data(http.StatusOK, mediaType, data)
}

func poolCredentialArchive(names []string, files [][]byte) ([]byte, error) {
	var buf bytes.Buffer
	archive := zip.NewWriter(&buf)
	for i, name := range names {
		header := &zip.FileHeader{Name: name, Method: zip.Deflate}
		header.SetMode(0600)
		entry, err := archive.CreateHeader(header)
		if err != nil {
			return nil, err
		}
		if _, err := entry.Write(files[i]); err != nil {
			return nil, err
		}
	}
	if err := archive.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

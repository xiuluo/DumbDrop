package server

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"dumbdrop/internal/config"
	"dumbdrop/internal/upload"
)

func newTestServer(t *testing.T, pin string) (*httptest.Server, string) {
	t.Helper()
	dir := t.TempDir()
	cfg := &config.Config{
		Port:             3000,
		SiteTitle:        "DumbDrop",
		MaxFileSizeMB:    10,
		MaxFileSizeBytes: 10 * 1024 * 1024,
		PIN:              pin,
		AutoUpload:       true,
		ShowFileList:     true,
		UploadDir:        dir,
		BaseURL:          "http://localhost:3000",
		MaxRetries:       3,
		ChunkMaxBytes:    2 * 1024 * 1024,
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	mgr, err := upload.NewManager(cfg, logger)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	t.Cleanup(func() { _ = mgr.Close() })

	srv, err := New(cfg, mgr, logger)
	if err != nil {
		t.Fatalf("New server: %v", err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return ts, dir
}

func TestEndToEndChineseUploadDownloadRenameDelete(t *testing.T) {
	ts, dir := newTestServer(t, "")
	client := ts.Client()

	// 1. Healthcheck
	resp, err := client.Get(ts.URL + "/health")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("healthcheck failed: %v", err)
	}
	resp.Body.Close()

	// 2. Init chunked upload with Chinese filename
	payload := []byte("# NAS 运维冷启动手册\n测试内容 1234567890\n")
	initBody, _ := json.Marshal(map[string]any{
		"filename": "NAS-运维冷启动手册.md",
		"fileSize": len(payload),
	})
	resp, err = client.Post(ts.URL+"/api/upload/init", "application/json", bytes.NewReader(initBody))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("upload init failed: status=%d err=%v", resp.StatusCode, err)
	}
	var initRes struct {
		UploadID string `json:"uploadId"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&initRes)
	resp.Body.Close()
	if initRes.UploadID == "" {
		t.Fatal("empty uploadId")
	}

	// 3. Send 2 chunks
	mid := len(payload) / 2
	for i, chunk := range [][]byte{payload[:mid], payload[mid:]} {
		resp, err = client.Post(ts.URL+"/api/upload/chunk/"+initRes.UploadID, "application/octet-stream", bytes.NewReader(chunk))
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("chunk %d failed: status=%d err=%v", i, resp.StatusCode, err)
		}
		var chunkRes struct {
			Complete bool   `json:"complete"`
			Filename string `json:"filename"`
		}
		_ = json.NewDecoder(resp.Body).Decode(&chunkRes)
		resp.Body.Close()
		if i == 1 && (!chunkRes.Complete || chunkRes.Filename != "NAS-运维冷启动手册.md") {
			t.Fatalf("final chunk mismatch: %+v", chunkRes)
		}
	}

	// Verify exact file on disk
	if _, err := os.Stat(filepath.Join(dir, "NAS-运维冷启动手册.md")); err != nil {
		t.Fatalf("file missing on disk: %v", err)
	}

	// 4. List files
	resp, err = client.Get(ts.URL + "/api/files")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("list files failed: %v", err)
	}
	var listRes upload.FileListResponse
	_ = json.NewDecoder(resp.Body).Decode(&listRes)
	resp.Body.Close()
	if listRes.TotalFiles != 1 || listRes.Items[0].Name != "NAS-运维冷启动手册.md" {
		t.Fatalf("unexpected file list: %+v", listRes)
	}

	// 5. Download with Range header + UTF-8 Content-Disposition
	encoded := url.PathEscape("NAS-运维冷启动手册.md")
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/files/download/"+encoded, nil)
	req.Header.Set("Range", "bytes=0-9")
	resp, err = client.Do(req)
	if err != nil || resp.StatusCode != http.StatusPartialContent {
		t.Fatalf("range download failed: status=%d err=%v", resp.StatusCode, err)
	}
	part, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !bytes.Equal(part, payload[:10]) {
		t.Fatalf("range mismatch: got %q", string(part))
	}
	if !strings.Contains(resp.Header.Get("Content-Disposition"), "filename*=UTF-8''") {
		t.Fatalf("missing RFC 5987 Content-Disposition: %s", resp.Header.Get("Content-Disposition"))
	}

	// 6. Rename to another Chinese filename
	renameBody, _ := json.Marshal(map[string]string{"newName": "飞牛NAS-冷启动指南.md"})
	req, _ = http.NewRequest(http.MethodPut, ts.URL+"/api/files/rename/"+encoded, bytes.NewReader(renameBody))
	req.Header.Set("Content-Type", "application/json")
	resp, err = client.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("rename failed: status=%d err=%v", resp.StatusCode, err)
	}
	resp.Body.Close()

	// 7. Delete renamed file
	req, _ = http.NewRequest(http.MethodDelete, ts.URL+"/api/files/"+url.PathEscape("飞牛NAS-冷启动指南.md"), nil)
	resp, err = client.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("delete failed: status=%d err=%v", resp.StatusCode, err)
	}
	resp.Body.Close()
}

func TestPINProtectedFlow(t *testing.T) {
	ts, _ := newTestServer(t, "8899")
	client := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	// Unauthenticated GET / redirects to /login.html
	resp, err := client.Get(ts.URL + "/")
	if err != nil || resp.StatusCode != http.StatusFound {
		t.Fatalf("expected 302 redirect, got %d %v", resp.StatusCode, err)
	}
	resp.Body.Close()

	// Unauthenticated /api/files returns 401
	resp, err = client.Get(ts.URL + "/api/files")
	if err != nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d %v", resp.StatusCode, err)
	}
	resp.Body.Close()

	// Verify PIN and obtain cookie
	body, _ := json.Marshal(map[string]string{"pin": "8899"})
	resp, err = client.Post(ts.URL+"/api/auth/verify-pin", "application/json", bytes.NewReader(body))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("verify-pin failed: %d %v", resp.StatusCode, err)
	}
	cookies := resp.Cookies()
	resp.Body.Close()
	if len(cookies) == 0 {
		t.Fatal("expected auth cookie")
	}

	// Authenticated /api/files succeeds
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/files", nil)
	req.AddCookie(cookies[0])
	resp, err = client.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("authenticated /api/files failed: %d %v", resp.StatusCode, err)
	}
	resp.Body.Close()
}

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
	"time"

	"dumbdrop/internal/config"
	"dumbdrop/internal/upload"
)

func newTestServer(t *testing.T, pin string) (*httptest.Server, string) {
	t.Helper()
	return newTestServerWithCleanup(t, pin, false, 0)
}

func newTestServerWithCleanup(t *testing.T, pin string, autoCleanup bool, ttl time.Duration) (*httptest.Server, string) {
	t.Helper()
	ts, dir, _ := newTestServerFull(t, pin, autoCleanup, ttl)
	return ts, dir
}

func newTestServerFull(t *testing.T, pin string, autoCleanup bool, ttl time.Duration) (*httptest.Server, string, *upload.Manager) {
	t.Helper()
	dir := t.TempDir()
	cfg := &config.Config{
		Port:               3000,
		SiteTitle:          "DumbDrop",
		MaxFileSizeMB:      10,
		MaxFileSizeBytes:   10 * 1024 * 1024,
		PIN:                pin,
		AutoUpload:         true,
		ShowFileList:       true,
		UploadDir:          dir,
		BaseURL:            "http://localhost:3000",
		MaxRetries:         3,
		ChunkMaxBytes:      2 * 1024 * 1024,
		AutoCleanupEnabled: autoCleanup,
		AutoCleanupAfter:   ttl,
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
	return ts, dir, mgr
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

	if _, err := os.Stat(filepath.Join(dir, "NAS-运维冷启动手册.md")); err != nil {
		t.Fatalf("file missing on disk: %v", err)
	}

	// 4. List files (auto-cleanup disabled by default)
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
	if listRes.AutoCleanupEnabled || listRes.Items[0].ExpiresAt != "" {
		t.Fatalf("expected autoCleanup disabled by default: %+v", listRes)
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

func TestAutoCleanupRemainingTimeAndExpiry(t *testing.T) {
	ts, dir, mgr := newTestServerFull(t, "", true, 2*time.Hour)

	// Create one fresh file and one expired file inside a subdirectory
	freshPath := filepath.Join(dir, "新文件.txt")
	if err := os.WriteFile(freshPath, []byte("fresh"), 0o644); err != nil {
		t.Fatal(err)
	}
	oldDir := filepath.Join(dir, "旧目录")
	if err := os.MkdirAll(oldDir, 0o755); err != nil {
		t.Fatal(err)
	}
	oldPath := filepath.Join(oldDir, "过期文件.txt")
	if err := os.WriteFile(oldPath, []byte("expired"), 0o644); err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-3 * time.Hour)
	_ = os.Chtimes(oldPath, past, past)
	_ = os.Chtimes(oldDir, past, past)

	// Check /api/files returns autoCleanupEnabled + remaining time
	resp, err := ts.Client().Get(ts.URL + "/api/files")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/files failed: %v", err)
	}
	var listRes upload.FileListResponse
	_ = json.NewDecoder(resp.Body).Decode(&listRes)
	resp.Body.Close()

	if !listRes.AutoCleanupEnabled || listRes.AutoCleanupAfter != "2 小时" {
		t.Fatalf("unexpected autoCleanup metadata: enabled=%v after=%q", listRes.AutoCleanupEnabled, listRes.AutoCleanupAfter)
	}
	var foundFresh bool
	for _, it := range listRes.Items {
		if it.Name == "新文件.txt" {
			foundFresh = true
			if it.ExpiresAt == "" || it.RemainingSeconds == nil || *it.RemainingSeconds <= 0 || it.FormattedRemaining == "" {
				t.Fatalf("missing remaining time on fresh file: %+v", it)
			}
		}
	}
	if !foundFresh {
		t.Fatal("fresh file not listed")
	}

	// Trigger cleanup -> removes expired file and its now-empty directory, keeps fresh file
	rf, rd := mgr.CleanupExpiredFiles()
	if rf != 1 || rd != 1 {
		t.Fatalf("CleanupExpiredFiles = (%d, %d), want (1, 1)", rf, rd)
	}
	if _, err := os.Stat(oldPath); !os.IsNotExist(err) {
		t.Fatal("expired file should be removed")
	}
	if _, err := os.Stat(oldDir); !os.IsNotExist(err) {
		t.Fatal("empty expired dir should be removed")
	}
	if _, err := os.Stat(freshPath); err != nil {
		t.Fatalf("fresh file should remain: %v", err)
	}
}

func TestParseCleanupDuration(t *testing.T) {
	cases := []struct {
		in   string
		want time.Duration
	}{
		{"30m", 30 * time.Minute},
		{"24h", 24 * time.Hour},
		{"24", 24 * time.Hour},
		{"7d", 7 * 24 * time.Hour},
		{"1d12h", 36 * time.Hour},
	}
	for _, tc := range cases {
		got, err := config.ParseCleanupDuration(tc.in)
		if err != nil || got != tc.want {
			t.Errorf("ParseCleanupDuration(%q) = (%v, %v), want %v", tc.in, got, err, tc.want)
		}
	}
}

func TestPINProtectedFlow(t *testing.T) {
	ts, _ := newTestServer(t, "8899")
	client := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	resp, err := client.Get(ts.URL + "/")
	if err != nil || resp.StatusCode != http.StatusFound {
		t.Fatalf("expected 302 redirect, got %d %v", resp.StatusCode, err)
	}
	resp.Body.Close()

	resp, err = client.Get(ts.URL + "/api/files")
	if err != nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d %v", resp.StatusCode, err)
	}
	resp.Body.Close()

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

	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/files", nil)
	req.AddCookie(cookies[0])
	resp, err = client.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("authenticated /api/files failed: %d %v", resp.StatusCode, err)
	}
	resp.Body.Close()
}

package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"dumbdrop/internal/config"
	"dumbdrop/internal/sanitize"
	"dumbdrop/internal/security"
	"dumbdrop/internal/upload"
	"dumbdrop/web"
)

const Version = "2.0.0-go"

// Server handles HTTP requests for DumbDrop's UI, auth, uploads, and file APIs.
type Server struct {
	cfg        *config.Config
	mgr        *upload.Manager
	pin        *security.PINManager
	authLimit  *security.RateLimiter
	chunkLimit *security.RateLimiter
	staticFS   fs.FS
	indexHTML  []byte
	loginHTML  []byte
	manifestJS []byte
	logger     *slog.Logger
	handler    http.Handler
}

// New constructs a Server with pre-rendered HTML templates and middleware.
func New(cfg *config.Config, mgr *upload.Manager, logger *slog.Logger) (*Server, error) {
	staticFS := web.StaticFS()

	rawIndex, err := fs.ReadFile(staticFS, "index.html")
	if err != nil {
		return nil, fmt.Errorf("read embedded index.html: %w", err)
	}
	rawLogin, err := fs.ReadFile(staticFS, "login.html")
	if err != nil {
		return nil, fmt.Errorf("read embedded login.html: %w", err)
	}

	s := &Server{
		cfg:        cfg,
		mgr:        mgr,
		pin:        security.NewPINManager(cfg.PIN),
		authLimit:  security.NewRateLimiter(20, time.Minute),
		chunkLimit: security.NewRateLimiter(600, time.Minute),
		staticFS:   staticFS,
		indexHTML:  renderIndex(rawIndex, cfg),
		loginHTML:  renderLogin(rawLogin, cfg),
		manifestJS: buildManifest(cfg),
		logger:     logger,
	}
	s.handler = s.buildHandler()
	return s, nil
}

// Handler returns the root http.Handler.
func (s *Server) Handler() http.Handler {
	return s.handler
}

// CleanupMaintenance purges expired auth lockouts and rate-limiter buckets.
func (s *Server) CleanupMaintenance() {
	s.pin.Cleanup()
	s.authLimit.Cleanup(15 * time.Minute)
	s.chunkLimit.Cleanup(15 * time.Minute)
}

func (s *Server) buildHandler() http.Handler {
	mux := http.NewServeMux()

	// Health check (always public)
	mux.HandleFunc("GET /health", s.handleHealth)

	// HTML & PWA routes
	mux.HandleFunc("GET /{$}", s.handleIndex)
	mux.HandleFunc("GET /login.html", s.handleLogin)
	mux.HandleFunc("GET /login", s.handleLogin)
	mux.HandleFunc("GET /manifest.json", s.handleManifest)

	// Embedded static assets
	fileServer := http.FileServer(http.FS(s.staticFS))
	mux.Handle("GET /styles.css", cacheStatic(fileServer))
	mux.Handle("GET /service-worker.js", cacheStatic(fileServer))
	mux.Handle("GET /assets/", cacheStatic(fileServer))
	mux.Handle("GET /toastify/", cacheStatic(fileServer))

	// Auth API
	mux.HandleFunc("GET /api/auth/pin-required", s.handlePINRequired)
	mux.HandleFunc("POST /api/auth/verify-pin", s.handleVerifyPIN)
	mux.HandleFunc("POST /api/auth/logout", s.handleLogout)

	// Upload API
	mux.HandleFunc("POST /api/upload/init", s.requirePIN(s.handleUploadInit))
	mux.HandleFunc("POST /api/upload/chunk/{uploadId}", s.requirePIN(s.handleUploadChunk))
	mux.HandleFunc("POST /api/upload/cancel/{uploadId}", s.requirePIN(s.handleUploadCancel))

	// Files API
	mux.HandleFunc("GET /api/files", s.requirePIN(s.handleListFiles))
	mux.HandleFunc("GET /api/files/info/{path...}", s.requirePIN(s.handleFileInfo))
	mux.HandleFunc("GET /api/files/download/{path...}", s.requirePIN(s.handleFileDownload))
	mux.HandleFunc("PUT /api/files/rename/{path...}", s.requirePIN(s.handleFileRename))
	mux.HandleFunc("DELETE /api/files/{path...}", s.requirePIN(s.handleFileDelete))

	return s.securityMiddleware(mux)
}

func (s *Server) securityMiddleware(next http.Handler) http.Handler {
	allowedOrigin := ""
	if u, err := url.Parse(s.cfg.BaseURL); err == nil && u.Scheme != "" && u.Host != "" {
		allowedOrigin = u.Scheme + "://" + u.Host
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "SAMEORIGIN")
		h.Set("Referrer-Policy", "strict-origin-when-cross-origin")

		origin := r.Header.Get("Origin")
		if origin != "" && allowedOrigin != "" && strings.EqualFold(origin, allowedOrigin) {
			h.Set("Access-Control-Allow-Origin", origin)
			h.Set("Access-Control-Allow-Credentials", "true")
			h.Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
			h.Set("Access-Control-Allow-Headers", "Content-Type, X-Batch-ID")
			if r.Method == http.MethodOptions {
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}

		next.ServeHTTP(w, r)
	})
}

func (s *Server) requirePIN(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.pin.IsAuthenticated(r) {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "Unauthorized"})
			return
		}
		next(w, r)
	}
}

func (s *Server) clientIP(r *http.Request) string {
	return security.ClientIP(r, s.cfg.TrustProxy, s.cfg.TrustedProxyCIDRs)
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"version": Version,
	})
}

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	if s.pin.Required() && !s.pin.IsAuthenticated(r) {
		http.Redirect(w, r, "/login.html", http.StatusFound)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = w.Write(s.indexHTML)
}

func (s *Server) handleLogin(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate, private")
	_, _ = w.Write(s.loginHTML)
}

func (s *Server) handleManifest(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/manifest+json; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=3600")
	_, _ = w.Write(s.manifestJS)
}

func (s *Server) handlePINRequired(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"required": s.pin.Required(),
		"length":   s.pin.Length(),
	})
}

func (s *Server) handleVerifyPIN(w http.ResponseWriter, r *http.Request) {
	ip := s.clientIP(r)
	if !s.authLimit.Allow(ip) {
		writeJSON(w, http.StatusTooManyRequests, map[string]any{
			"success": false,
			"error":   "Too many PIN verification attempts. Please try again later.",
		})
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	var req struct {
		PIN string `json:"pin"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"success": false,
			"error":   "Invalid request body",
		})
		return
	}

	ok, locked, _ := s.pin.Verify(ip, req.PIN)
	if locked {
		writeJSON(w, http.StatusTooManyRequests, map[string]any{
			"success": false,
			"error":   "Too many PIN verification attempts. Please try again later.",
		})
		return
	}
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]any{
			"success": false,
			"error":   "Invalid PIN",
		})
		return
	}

	if s.pin.Required() {
		http.SetCookie(w, &http.Cookie{
			Name:     security.CookieName,
			Value:    s.pin.CookieToken(),
			Path:     "/",
			HttpOnly: true,
			Secure:   s.cfg.CookieSecure,
			SameSite: http.SameSiteStrictMode,
			MaxAge:   86400 * 7,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"success": true,
		"error":   nil,
	})
}

func (s *Server) handleLogout(w http.ResponseWriter, _ *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     security.CookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		Secure:   s.cfg.CookieSecure,
		SameSite: http.SameSiteStrictMode,
		MaxAge:   -1,
	})
	writeJSON(w, http.StatusOK, map[string]any{"success": true})
}

func (s *Server) handleUploadInit(w http.ResponseWriter, r *http.Request) {
	if !s.chunkLimit.Allow(s.clientIP(r)) {
		writeJSON(w, http.StatusTooManyRequests, map[string]any{"error": "Too many upload requests"})
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, 64*1024)
	var req struct {
		Filename string `json:"filename"`
		FileSize int64  `json:"fileSize"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "Invalid JSON body"})
		return
	}
	if strings.TrimSpace(req.Filename) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "Filename is required"})
		return
	}

	batchID := strings.TrimSpace(r.Header.Get("X-Batch-ID"))
	uploadID, complete, finalName, err := s.mgr.InitUpload(req.Filename, req.FileSize, batchID)
	if err != nil {
		s.writeUploadError(w, err)
		return
	}
	if complete {
		writeJSON(w, http.StatusOK, map[string]any{
			"uploadId": "",
			"complete": true,
			"progress": 100,
			"filename": finalName,
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"uploadId": uploadID})
}

func (s *Server) handleUploadChunk(w http.ResponseWriter, r *http.Request) {
	if !s.chunkLimit.Allow(s.clientIP(r)) {
		writeJSON(w, http.StatusTooManyRequests, map[string]any{"error": "Too many upload requests"})
		return
	}

	uploadID := r.PathValue("uploadId")
	if uploadID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "Missing uploadId"})
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, s.cfg.ChunkMaxBytes)
	progress, complete, finalName, err := s.mgr.WriteChunk(uploadID, r.Body)
	if err != nil {
		s.writeUploadError(w, err)
		return
	}

	resp := map[string]any{
		"progress": progress,
		"complete": complete,
	}
	if complete {
		resp["filename"] = finalName
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleUploadCancel(w http.ResponseWriter, r *http.Request) {
	uploadID := r.PathValue("uploadId")
	if uploadID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "Missing uploadId"})
		return
	}
	if err := s.mgr.CancelUpload(uploadID); err != nil && !errors.Is(err, upload.ErrUploadNotFound) {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"message": "Upload cancelled"})
}

func (s *Server) handleListFiles(w http.ResponseWriter, _ *http.Request) {
	res, err := s.mgr.ListFiles()
	if err != nil {
		s.logger.Error("list files failed", "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "Failed to list files"})
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleFileInfo(w http.ResponseWriter, r *http.Request) {
	relPath := r.PathValue("path")
	info, err := s.mgr.StatFile(relPath)
	if err != nil {
		s.writeFileError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, info)
}

func (s *Server) handleFileDownload(w http.ResponseWriter, r *http.Request) {
	relPath := r.PathValue("path")
	f, info, baseName, err := s.mgr.OpenDownload(relPath)
	if err != nil {
		s.writeFileError(w, err)
		return
	}
	defer f.Close()

	w.Header().Set("Content-Disposition", sanitize.ContentDisposition(baseName))
	w.Header().Set("Content-Type", "application/octet-stream")
	http.ServeContent(w, r, baseName, info.ModTime(), f)
}

func (s *Server) handleFileRename(w http.ResponseWriter, r *http.Request) {
	relPath := r.PathValue("path")
	r.Body = http.MaxBytesReader(w, r.Body, 16*1024)
	var req struct {
		NewName string `json:"newName"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "Invalid JSON body"})
		return
	}
	if strings.TrimSpace(req.NewName) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "New name is required"})
		return
	}

	oldName, newName, newPath, err := s.mgr.RenameItem(relPath, req.NewName)
	if err != nil {
		s.writeFileError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"message": "Renamed successfully",
		"oldName": oldName,
		"newName": newName,
		"newPath": newPath,
	})
}

func (s *Server) handleFileDelete(w http.ResponseWriter, r *http.Request) {
	relPath := r.PathValue("path")
	if err := s.mgr.DeleteItem(relPath); err != nil {
		s.writeFileError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"message": "Deleted successfully"})
}

func (s *Server) writeUploadError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, upload.ErrTooLarge):
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{
			"error": fmt.Sprintf("File exceeds maximum size limit of %d MB", s.cfg.MaxFileSizeMB),
		})
	case errors.Is(err, upload.ErrExtensionRejected):
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "File extension is not allowed"})
	case errors.Is(err, sanitize.ErrInvalidPath):
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "Invalid file path"})
	case errors.Is(err, upload.ErrUploadNotFound):
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "Upload session not found"})
	default:
		s.logger.Error("upload error", "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "Upload failed"})
	}
}

func (s *Server) writeFileError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, upload.ErrNotFound):
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "File or directory not found"})
	case errors.Is(err, upload.ErrConflict):
		writeJSON(w, http.StatusConflict, map[string]any{"error": "A file or folder with that name already exists"})
	case errors.Is(err, upload.ErrExtensionRejected):
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "File extension is not allowed"})
	case errors.Is(err, upload.ErrIsDirectory):
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "Cannot download a directory directly"})
	case errors.Is(err, sanitize.ErrInvalidPath):
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "Invalid file path"})
	default:
		s.logger.Error("file operation error", "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "File operation failed"})
	}
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func cacheStatic(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=86400")
		next.ServeHTTP(w, r)
	})
}

func renderIndex(raw []byte, cfg *config.Config) []byte {
	replacer := strings.NewReplacer(
		"{{SITE_TITLE}}", htmlEscape(cfg.SiteTitle),
		"{{AUTO_UPLOAD}}", strconv.FormatBool(cfg.AutoUpload),
		"{{MAX_RETRIES}}", strconv.Itoa(cfg.MaxRetries),
		"{{SHOW_FILE_LIST}}", strconv.FormatBool(cfg.ShowFileList),
		"{{BASE_URL}}", cfg.BaseURL,
	)
	return []byte(replacer.Replace(string(raw)))
}

func renderLogin(raw []byte, cfg *config.Config) []byte {
	return []byte(strings.ReplaceAll(string(raw), "{{SITE_TITLE}}", htmlEscape(cfg.SiteTitle)))
}

func buildManifest(cfg *config.Config) []byte {
	data, _ := json.MarshalIndent(map[string]any{
		"name":             cfg.SiteTitle,
		"short_name":       cfg.SiteTitle,
		"start_url":        "/",
		"display":          "standalone",
		"background_color": "#ffffff",
		"theme_color":      "#3b82f6",
		"icons": []map[string]string{
			{"src": "/assets/icon.png", "sizes": "192x192", "type": "image/png"},
			{"src": "/assets/icon.svg", "sizes": "any", "type": "image/svg+xml"},
		},
	}, "", "  ")
	return data
}

func htmlEscape(s string) string {
	return strings.NewReplacer(
		"&", "&amp;",
		"<", "&lt;",
		">", "&gt;",
		`"`, "&quot;",
		"'", "&#39;",
	).Replace(s)
}

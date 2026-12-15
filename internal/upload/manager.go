package upload

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"dumbdrop/internal/config"
	"dumbdrop/internal/sanitize"
)

var (
	ErrTooLarge          = errors.New("file size exceeds limit")
	ErrExtensionRejected = errors.New("file extension not allowed")
	ErrUploadNotFound    = errors.New("upload session not found")
	ErrNotFound          = errors.New("file or directory not found")
	ErrConflict          = errors.New("a file or folder with that name already exists")
	ErrIsDirectory       = errors.New("path is a directory")
)

const (
	tmpPrefix   = ".dumbdrop-tmp-"
	copyBufSize = 64 * 1024
)

var bufPool = sync.Pool{
	New: func() any {
		b := make([]byte, copyBufSize)
		return &b
	},
}

type session struct {
	mu            sync.Mutex
	id            string
	relPath       string
	tmpName       string
	file          *os.File
	expectedSize  int64
	bytesReceived int64
	lastActivity  time.Time
}

type batchEntry struct {
	folderMap map[string]string
	lastUsed  time.Time
}

// FileItem matches the JSON schema expected by DumbDrop's frontend file list.
type FileItem struct {
	Name               string      `json:"name"`
	Type               string      `json:"type"`
	Path               string      `json:"path"`
	Size               int64       `json:"size"`
	FormattedSize      string      `json:"formattedSize"`
	UploadDate         string      `json:"uploadDate"`
	Extension          string      `json:"extension,omitempty"`
	Children           []*FileItem `json:"children,omitempty"`
	ExpiresAt          string      `json:"expiresAt,omitempty"`
	RemainingSeconds   *int64      `json:"remainingSeconds,omitempty"`
	FormattedRemaining string      `json:"formattedRemaining,omitempty"`
}

// FileListResponse is the response payload for GET /api/files.
type FileListResponse struct {
	Items              []*FileItem `json:"items"`
	TotalFiles         int         `json:"totalFiles"`
	TotalSize          int64       `json:"totalSize"`
	FormattedTotalSize string      `json:"formattedTotalSize"`
	AutoCleanupEnabled bool        `json:"autoCleanupEnabled"`
	AutoCleanupAfter   string      `json:"autoCleanupAfter,omitempty"`
}

// FileInfoResponse is the response payload for GET /api/files/info/*.
type FileInfoResponse struct {
	Name               string `json:"name"`
	Path               string `json:"path"`
	Size               int64  `json:"size"`
	FormattedSize      string `json:"formattedSize"`
	UploadDate         string `json:"uploadDate"`
	Extension          string `json:"extension"`
	IsDirectory        bool   `json:"isDirectory"`
	ExpiresAt          string `json:"expiresAt,omitempty"`
	RemainingSeconds   *int64 `json:"remainingSeconds,omitempty"`
	FormattedRemaining string `json:"formattedRemaining,omitempty"`
}

// Manager coordinates safe file storage using Go 1.24 os.Root, constant-memory
// chunked uploads with atomic rename finalization, optional TTL auto-cleanup,
// and optional webhook alerts.
type Manager struct {
	cfg        *config.Config
	root       *os.Root
	logger     *slog.Logger
	httpClient *http.Client

	mu       sync.Mutex
	sessions map[string]*session
	batches  map[string]*batchEntry
}

// NewManager creates the upload directory if needed and opens an os.Root handle.
func NewManager(cfg *config.Config, logger *slog.Logger) (*Manager, error) {
	if err := os.MkdirAll(cfg.UploadDir, 0o755); err != nil {
		return nil, fmt.Errorf("create upload dir %s: %w", cfg.UploadDir, err)
	}
	root, err := os.OpenRoot(cfg.UploadDir)
	if err != nil {
		return nil, fmt.Errorf("open os.Root %s: %w", cfg.UploadDir, err)
	}
	return &Manager{
		cfg:    cfg,
		root:   root,
		logger: logger,
		httpClient: &http.Client{
			Timeout: 10 * time.Second,
		},
		sessions: make(map[string]*session),
		batches:  make(map[string]*batchEntry),
	}, nil
}

// Close releases active upload handles and closes the os.Root handle.
func (m *Manager) Close() error {
	m.mu.Lock()
	for id, s := range m.sessions {
		s.mu.Lock()
		if s.file != nil {
			_ = s.file.Close()
			s.file = nil
		}
		_ = m.root.Remove(s.tmpName)
		s.mu.Unlock()
		delete(m.sessions, id)
	}
	m.mu.Unlock()
	return m.root.Close()
}

// InitUpload validates a new upload and either creates a 0-byte file immediately
// or opens a temporary .part file inside os.Root and returns an uploadId.
func (m *Manager) InitUpload(rawFilename string, fileSize int64, batchID string) (uploadID string, complete bool, finalRel string, err error) {
	if fileSize < 0 || fileSize > m.cfg.MaxFileSizeBytes {
		return "", false, "", ErrTooLarge
	}

	relPath, err := sanitize.RelPath(rawFilename)
	if err != nil {
		return "", false, "", err
	}
	if !m.cfg.IsExtensionAllowed(path.Base(relPath)) {
		return "", false, "", ErrExtensionRejected
	}

	relPath = m.applyBatchFolderMapping(relPath, batchID)

	if fileSize == 0 {
		finalRel, err = m.createEmptyFile(relPath)
		if err != nil {
			return "", false, "", err
		}
		m.notifyAsync(finalRel, 0)
		return "", true, finalRel, nil
	}

	id := newUploadID()
	tmpName := tmpPrefix + id + ".part"
	f, err := m.root.OpenFile(tmpName, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return "", false, "", fmt.Errorf("create temp upload file: %w", err)
	}

	m.mu.Lock()
	m.sessions[id] = &session{
		id:           id,
		relPath:      relPath,
		tmpName:      tmpName,
		file:         f,
		expectedSize: fileSize,
		lastActivity: time.Now(),
	}
	m.mu.Unlock()
	return id, false, "", nil
}

// WriteChunk streams a chunk into the session's .part file using a pooled 64KiB
// buffer and atomically renames the file to its final location once complete.
func (m *Manager) WriteChunk(uploadID string, r io.Reader) (progress float64, complete bool, finalName string, err error) {
	m.mu.Lock()
	s, ok := m.sessions[uploadID]
	m.mu.Unlock()
	if !ok {
		return 0, false, "", ErrUploadNotFound
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.file == nil {
		return 0, false, "", ErrUploadNotFound
	}

	remaining := s.expectedSize - s.bytesReceived
	if remaining < 0 {
		remaining = 0
	}

	limited := io.LimitReader(r, remaining+1)
	bufPtr := bufPool.Get().(*[]byte)
	n, copyErr := io.CopyBuffer(s.file, limited, *bufPtr)
	bufPool.Put(bufPtr)

	if copyErr != nil {
		return 0, false, "", fmt.Errorf("write chunk: %w", copyErr)
	}
	if n > remaining {
		m.abortLocked(s)
		return 0, false, "", ErrTooLarge
	}

	s.bytesReceived += n
	s.lastActivity = time.Now()

	if s.bytesReceived < s.expectedSize {
		pct := (float64(s.bytesReceived) / float64(s.expectedSize)) * 100
		return pct, false, "", nil
	}

	if err := s.file.Close(); err != nil {
		m.abortLocked(s)
		return 0, false, "", fmt.Errorf("close temp file: %w", err)
	}
	s.file = nil

	finalRel, err := m.finalizeTempFile(s.tmpName, s.relPath)
	if err != nil {
		_ = m.root.Remove(s.tmpName)
		m.deleteSession(s.id)
		return 0, false, "", err
	}
	m.deleteSession(s.id)

	m.notifyAsync(finalRel, s.bytesReceived)
	return 100, true, finalRel, nil
}

// CancelUpload aborts an in-progress upload and removes its temporary .part file.
func (m *Manager) CancelUpload(uploadID string) error {
	m.mu.Lock()
	s, ok := m.sessions[uploadID]
	m.mu.Unlock()
	if !ok {
		return ErrUploadNotFound
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	m.abortLocked(s)
	return nil
}

func (m *Manager) abortLocked(s *session) {
	if s.file != nil {
		_ = s.file.Close()
		s.file = nil
	}
	_ = m.root.Remove(s.tmpName)
	m.deleteSession(s.id)
}

func (m *Manager) deleteSession(id string) {
	m.mu.Lock()
	delete(m.sessions, id)
	m.mu.Unlock()
}

// CleanupStale removes abandoned upload sessions and orphaned .part files.
func (m *Manager) CleanupStale(maxAge time.Duration) {
	now := time.Now()
	var stale []*session
	m.mu.Lock()
	for _, s := range m.sessions {
		stale = append(stale, s)
	}
	for bid, b := range m.batches {
		if now.Sub(b.lastUsed) > maxAge {
			delete(m.batches, bid)
		}
	}
	m.mu.Unlock()

	for _, s := range stale {
		s.mu.Lock()
		if now.Sub(s.lastActivity) > maxAge {
			m.abortLocked(s)
		}
		s.mu.Unlock()
	}

	entries, err := os.ReadDir(m.cfg.UploadDir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), tmpPrefix) || !strings.HasSuffix(e.Name(), ".part") {
			continue
		}
		id := strings.TrimSuffix(strings.TrimPrefix(e.Name(), tmpPrefix), ".part")
		m.mu.Lock()
		_, active := m.sessions[id]
		m.mu.Unlock()
		if active {
			continue
		}
		if info, err := e.Info(); err == nil && now.Sub(info.ModTime()) > maxAge {
			_ = m.root.Remove(e.Name())
		}
	}
}

// CleanupExpiredFiles deletes uploaded files older than AutoCleanupAfter and
// prunes directories that become empty as a result (or empty expired dirs).
func (m *Manager) CleanupExpiredFiles() (removedFiles int, removedDirs int) {
	if !m.cfg.AutoCleanupEnabled || m.cfg.AutoCleanupAfter <= 0 {
		return 0, 0
	}
	now := time.Now()
	fCount, dCount, _ := m.cleanupDir("", now)
	if fCount > 0 || dCount > 0 {
		m.logger.Info("auto-cleanup removed expired items",
			"removed_files", fCount,
			"removed_dirs", dCount,
			"ttl", m.cfg.AutoCleanupAfter.String(),
		)
	}
	return fCount, dCount
}

func (m *Manager) cleanupDir(relDir string, now time.Time) (removedFiles int, removedDirs int, remaining int) {
	target := m.cfg.UploadDir
	if relDir != "" {
		var err error
		target, err = m.safeAbsPath(relDir)
		if err != nil {
			return 0, 0, 0
		}
	}
	entries, err := os.ReadDir(target)
	if err != nil {
		return 0, 0, 0
	}

	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		childRel := name
		if relDir != "" {
			childRel = relDir + "/" + name
		}
		info, err := m.root.Lstat(childRel)
		if err != nil || info.Mode()&os.ModeSymlink != 0 {
			remaining++
			continue
		}
		if info.IsDir() {
			subF, subD, subRem := m.cleanupDir(childRel, now)
			removedFiles += subF
			removedDirs += subD
			if subRem == 0 && (subF > 0 || subD > 0 || now.Sub(info.ModTime()) >= m.cfg.AutoCleanupAfter) {
				if err := m.root.Remove(childRel); err == nil {
					removedDirs++
				} else {
					remaining++
				}
			} else {
				remaining++
			}
		} else if info.Mode().IsRegular() {
			if now.Sub(info.ModTime()) >= m.cfg.AutoCleanupAfter {
				if err := m.root.Remove(childRel); err == nil {
					removedFiles++
				} else {
					remaining++
				}
			} else {
				remaining++
			}
		}
	}
	return removedFiles, removedDirs, remaining
}

func (m *Manager) applyBatchFolderMapping(relPath, batchID string) string {
	if batchID == "" || !strings.Contains(relPath, "/") {
		return relPath
	}
	parts := strings.Split(relPath, "/")
	topDir := parts[0]

	m.mu.Lock()
	defer m.mu.Unlock()
	entry, ok := m.batches[batchID]
	if !ok {
		entry = &batchEntry{folderMap: make(map[string]string)}
		m.batches[batchID] = entry
	}
	entry.lastUsed = time.Now()

	mapped, exists := entry.folderMap[topDir]
	if !exists {
		mapped = m.uniqueDirNameLocked(topDir)
		entry.folderMap[topDir] = mapped
	}
	parts[0] = mapped
	return strings.Join(parts, "/")
}

func (m *Manager) uniqueDirNameLocked(base string) string {
	candidate := base
	for i := 1; i < 10000; i++ {
		if _, err := m.root.Lstat(candidate); errors.Is(err, os.ErrNotExist) {
			return candidate
		}
		candidate = fmt.Sprintf("%s (%d)", base, i)
	}
	return fmt.Sprintf("%s-%d", base, time.Now().UnixNano())
}

func (m *Manager) createEmptyFile(relPath string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if dir := path.Dir(relPath); dir != "." && dir != "" {
		if err := m.mkdirAllRoot(dir); err != nil {
			return "", err
		}
	}
	uniqueRel := m.uniqueFilePathLocked(relPath)
	f, err := m.root.OpenFile(uniqueRel, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return "", err
	}
	_ = f.Close()
	return uniqueRel, nil
}

func (m *Manager) finalizeTempFile(tmpName, relPath string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if dir := path.Dir(relPath); dir != "." && dir != "" {
		if err := m.mkdirAllRoot(dir); err != nil {
			return "", err
		}
	}
	uniqueRel := m.uniqueFilePathLocked(relPath)

	srcAbs, err := m.safeAbsPath(tmpName)
	if err != nil {
		return "", err
	}
	dstAbs, err := m.safeAbsPath(uniqueRel)
	if err != nil {
		return "", err
	}
	if err := os.Rename(srcAbs, dstAbs); err != nil {
		return "", fmt.Errorf("atomic rename: %w", err)
	}
	return uniqueRel, nil
}

func (m *Manager) uniqueFilePathLocked(relPath string) string {
	if _, err := m.root.Lstat(relPath); errors.Is(err, os.ErrNotExist) {
		return relPath
	}
	dir := path.Dir(relPath)
	base := path.Base(relPath)
	ext := filepath.Ext(base)
	stem := strings.TrimSuffix(base, ext)

	for i := 1; i < 10000; i++ {
		name := fmt.Sprintf("%s (%d)%s", stem, i, ext)
		cand := name
		if dir != "." && dir != "" {
			cand = dir + "/" + name
		}
		if _, err := m.root.Lstat(cand); errors.Is(err, os.ErrNotExist) {
			return cand
		}
	}
	fallback := fmt.Sprintf("%s-%d%s", stem, time.Now().UnixNano(), ext)
	if dir != "." && dir != "" {
		return dir + "/" + fallback
	}
	return fallback
}

func (m *Manager) mkdirAllRoot(relDir string) error {
	parts := strings.Split(relDir, "/")
	cur := ""
	for _, p := range parts {
		if p == "" || p == "." {
			continue
		}
		if cur == "" {
			cur = p
		} else {
			cur = cur + "/" + p
		}
		if err := m.root.Mkdir(cur, 0o755); err != nil && !errors.Is(err, os.ErrExist) {
			if st, statErr := m.root.Stat(cur); statErr != nil || !st.IsDir() {
				return fmt.Errorf("mkdir %s: %w", cur, err)
			}
		}
	}
	return nil
}

func (m *Manager) safeAbsPath(rel string) (string, error) {
	cleaned := filepath.Clean(filepath.FromSlash(rel))
	if filepath.IsAbs(cleaned) || cleaned == ".." || strings.HasPrefix(cleaned, ".."+string(filepath.Separator)) {
		return "", sanitize.ErrInvalidPath
	}
	abs := filepath.Join(m.cfg.UploadDir, cleaned)
	check, err := filepath.Rel(m.cfg.UploadDir, abs)
	if err != nil || check == ".." || strings.HasPrefix(check, ".."+string(filepath.Separator)) {
		return "", sanitize.ErrInvalidPath
	}
	return abs, nil
}

// ListFiles walks UploadDir recursively, returning the sorted file tree and
// optional auto-cleanup expiration metadata when enabled.
func (m *Manager) ListFiles() (*FileListResponse, error) {
	now := time.Now()
	items, totalFiles, totalSize, err := m.walkDir("", now)
	if err != nil {
		return nil, err
	}
	resp := &FileListResponse{
		Items:              items,
		TotalFiles:         totalFiles,
		TotalSize:          totalSize,
		FormattedTotalSize: sanitize.FormatBytes(totalSize, ""),
		AutoCleanupEnabled: m.cfg.AutoCleanupEnabled,
	}
	if m.cfg.AutoCleanupEnabled {
		resp.AutoCleanupAfter = formatDurationCN(m.cfg.AutoCleanupAfter)
	}
	return resp, nil
}

func (m *Manager) walkDir(relDir string, now time.Time) ([]*FileItem, int, int64, error) {
	target := m.cfg.UploadDir
	if relDir != "" {
		var err error
		target, err = m.safeAbsPath(relDir)
		if err != nil {
			return nil, 0, 0, err
		}
	}
	entries, err := os.ReadDir(target)
	if err != nil {
		return nil, 0, 0, err
	}

	items := make([]*FileItem, 0, len(entries))
	totalFiles := 0
	var totalSize int64

	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		childRel := name
		if relDir != "" {
			childRel = relDir + "/" + name
		}
		info, err := m.root.Lstat(childRel)
		if err != nil {
			continue
		}
		if info.Mode()&os.ModeSymlink != 0 {
			continue
		}
		if info.IsDir() {
			children, subFiles, subSize, err := m.walkDir(childRel, now)
			if err != nil {
				continue
			}
			totalFiles += subFiles
			totalSize += subSize
			item := &FileItem{
				Name:          name,
				Type:          "directory",
				Path:          childRel,
				Size:          subSize,
				FormattedSize: sanitize.FormatBytes(subSize, ""),
				UploadDate:    info.ModTime().UTC().Format(time.RFC3339),
				Children:      children,
			}
			if m.cfg.AutoCleanupEnabled && m.cfg.AutoCleanupAfter > 0 {
				latestExp := info.ModTime().Add(m.cfg.AutoCleanupAfter)
				for _, ch := range children {
					if ch.ExpiresAt != "" {
						if t, err := time.Parse(time.RFC3339, ch.ExpiresAt); err == nil && t.After(latestExp) {
							latestExp = t
						}
					}
				}
				m.populateExpiry(item, latestExp, now)
			}
			items = append(items, item)
		} else if info.Mode().IsRegular() {
			sz := info.Size()
			totalFiles++
			totalSize += sz
			item := &FileItem{
				Name:          name,
				Type:          "file",
				Path:          childRel,
				Size:          sz,
				FormattedSize: sanitize.FormatBytes(sz, ""),
				UploadDate:    info.ModTime().UTC().Format(time.RFC3339),
				Extension:     strings.ToLower(filepath.Ext(name)),
			}
			if m.cfg.AutoCleanupEnabled && m.cfg.AutoCleanupAfter > 0 {
				m.populateExpiry(item, info.ModTime().Add(m.cfg.AutoCleanupAfter), now)
			}
			items = append(items, item)
		}
	}

	sort.Slice(items, func(i, j int) bool {
		if items[i].Type != items[j].Type {
			return items[i].Type == "directory"
		}
		return strings.ToLower(items[i].Name) < strings.ToLower(items[j].Name)
	})

	return items, totalFiles, totalSize, nil
}

func (m *Manager) populateExpiry(item *FileItem, expiresAt, now time.Time) {
	rem := expiresAt.Sub(now)
	sec := int64(rem.Seconds())
	if sec < 0 {
		sec = 0
	}
	item.ExpiresAt = expiresAt.UTC().Format(time.RFC3339)
	item.RemainingSeconds = &sec
	item.FormattedRemaining = formatRemainingCN(rem)
}

func formatRemainingCN(d time.Duration) string {
	if d <= 0 {
		return "即将清理"
	}
	if d < time.Minute {
		return "不足 1 分钟"
	}
	totalMin := int64(d.Minutes())
	days := totalMin / (60 * 24)
	hours := (totalMin % (60 * 24)) / 60
	mins := totalMin % 60
	switch {
	case days > 0 && hours > 0:
		return fmt.Sprintf("%d 天 %d 小时", days, hours)
	case days > 0:
		return fmt.Sprintf("%d 天", days)
	case hours > 0 && mins > 0:
		return fmt.Sprintf("%d 小时 %d 分钟", hours, mins)
	case hours > 0:
		return fmt.Sprintf("%d 小时", hours)
	default:
		return fmt.Sprintf("%d 分钟", mins)
	}
}

func formatDurationCN(d time.Duration) string {
	if d < time.Minute {
		return fmt.Sprintf("%d 秒", int64(d.Seconds()))
	}
	return formatRemainingCN(d)
}

// StatFile returns metadata for a single file or directory inside UploadDir.
func (m *Manager) StatFile(rawRel string) (*FileInfoResponse, error) {
	rel, err := sanitize.ValidateExistingRelPath(rawRel)
	if err != nil {
		return nil, err
	}
	info, err := m.root.Lstat(rel)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, sanitize.ErrInvalidPath
	}
	resp := &FileInfoResponse{
		Name:          path.Base(rel),
		Path:          rel,
		Size:          info.Size(),
		FormattedSize: sanitize.FormatBytes(info.Size(), ""),
		UploadDate:    info.ModTime().UTC().Format(time.RFC3339),
		Extension:     strings.ToLower(filepath.Ext(rel)),
		IsDirectory:   info.IsDir(),
	}
	if m.cfg.AutoCleanupEnabled && m.cfg.AutoCleanupAfter > 0 {
		now := time.Now()
		exp := info.ModTime().Add(m.cfg.AutoCleanupAfter)
		rem := exp.Sub(now)
		sec := int64(rem.Seconds())
		if sec < 0 {
			sec = 0
		}
		resp.ExpiresAt = exp.UTC().Format(time.RFC3339)
		resp.RemainingSeconds = &sec
		resp.FormattedRemaining = formatRemainingCN(rem)
	}
	return resp, nil
}

// OpenDownload safely opens a regular file inside os.Root for zero-copy streaming.
func (m *Manager) OpenDownload(rawRel string) (*os.File, os.FileInfo, string, error) {
	rel, err := sanitize.ValidateExistingRelPath(rawRel)
	if err != nil {
		return nil, nil, "", err
	}
	f, err := m.root.Open(rel)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil, "", ErrNotFound
		}
		return nil, nil, "", err
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, nil, "", err
	}
	if info.IsDir() {
		_ = f.Close()
		return nil, nil, "", ErrIsDirectory
	}
	return f, info, path.Base(rel), nil
}

// RenameItem safely renames a file or directory within its parent folder.
func (m *Manager) RenameItem(rawRel, rawNewName string) (oldName, newName, newRel string, err error) {
	rel, err := sanitize.ValidateExistingRelPath(rawRel)
	if err != nil {
		return "", "", "", err
	}
	cleanNew := sanitize.Filename(rawNewName)
	if cleanNew == "" || cleanNew == "." || cleanNew == ".." {
		return "", "", "", sanitize.ErrInvalidPath
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	info, err := m.root.Lstat(rel)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", "", "", ErrNotFound
		}
		return "", "", "", err
	}
	if !info.IsDir() && !m.cfg.IsExtensionAllowed(cleanNew) {
		return "", "", "", ErrExtensionRejected
	}

	dir := path.Dir(rel)
	oldName = path.Base(rel)
	if dir == "." || dir == "" {
		newRel = cleanNew
	} else {
		newRel = dir + "/" + cleanNew
	}
	if newRel == rel {
		return oldName, cleanNew, newRel, nil
	}
	if _, err := m.root.Lstat(newRel); err == nil {
		return "", "", "", ErrConflict
	}

	srcAbs, err := m.safeAbsPath(rel)
	if err != nil {
		return "", "", "", err
	}
	dstAbs, err := m.safeAbsPath(newRel)
	if err != nil {
		return "", "", "", err
	}
	if err := os.Rename(srcAbs, dstAbs); err != nil {
		return "", "", "", err
	}
	return oldName, cleanNew, newRel, nil
}

// DeleteItem removes a file or recursively removes a directory inside UploadDir.
func (m *Manager) DeleteItem(rawRel string) error {
	rel, err := sanitize.ValidateExistingRelPath(rawRel)
	if err != nil {
		return err
	}
	info, err := m.root.Lstat(rel)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return ErrNotFound
		}
		return err
	}
	if !info.IsDir() {
		return m.root.Remove(rel)
	}
	return m.removeAllInRoot(rel)
}

func (m *Manager) removeAllInRoot(relDir string) error {
	absDir, err := m.safeAbsPath(relDir)
	if err != nil {
		return err
	}
	entries, err := os.ReadDir(absDir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		childRel := relDir + "/" + e.Name()
		if e.IsDir() {
			if err := m.removeAllInRoot(childRel); err != nil {
				return err
			}
		} else {
			if err := m.root.Remove(childRel); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
	}
	return m.root.Remove(relDir)
}

func (m *Manager) notifyAsync(relPath string, fileSize int64) {
	if m.cfg.AppriseURL == "" {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		msg := m.cfg.AppriseMessage
		msg = strings.ReplaceAll(msg, "{filename}", relPath)
		msg = strings.ReplaceAll(msg, "{size}", sanitize.FormatBytes(fileSize, m.cfg.AppriseSizeUnit))
		msg = strings.ReplaceAll(msg, "{storage}", m.cfg.UploadDir)

		payload, _ := json.Marshal(map[string]string{
			"title": m.cfg.SiteTitle,
			"body":  msg,
		})
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.cfg.AppriseURL, bytes.NewReader(payload))
		if err != nil {
			return
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := m.httpClient.Do(req)
		if err != nil {
			m.logger.Warn("apprise notification failed", "err", err)
			return
		}
		_ = resp.Body.Close()
	}()
}

func newUploadID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}

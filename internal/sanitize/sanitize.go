package sanitize

import (
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"
)

const maxFilenameBytes = 200

var (
	ErrInvalidPath = errors.New("invalid file path")
	reservedNames  = map[string]struct{}{
		"CON": {}, "PRN": {}, "AUX": {}, "NUL": {},
		"COM1": {}, "COM2": {}, "COM3": {}, "COM4": {}, "COM5": {},
		"COM6": {}, "COM7": {}, "COM8": {}, "COM9": {},
		"LPT1": {}, "LPT2": {}, "LPT3": {}, "LPT4": {}, "LPT5": {},
		"LPT6": {}, "LPT7": {}, "LPT8": {}, "LPT9": {},
	}
)

// Filename cleans a single path segment (file or directory name) while fully
// preserving Unicode/CJK/Chinese characters, preventing traversal and OS
// forbidden characters, and truncating safely on UTF-8 rune boundaries.
func Filename(raw string) string {
	name := strings.TrimSpace(raw)
	if name == "" {
		return "unnamed_file"
	}

	var b strings.Builder
	b.Grow(len(name))
	lastUnderscore := false
	for _, r := range name {
		if r == 0 || r == '/' || r == '\\' || unicode.IsControl(r) {
			continue
		}
		switch r {
		case '<', '>', ':', '"', '|', '?', '*':
			if !lastUnderscore {
				b.WriteByte('_')
				lastUnderscore = true
			}
			continue
		}
		if unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsMark(r) ||
			r == ' ' || r == '.' || r == '-' || r == '_' ||
			r == '(' || r == ')' || r == '[' || r == ']' ||
			r == '+' || r == '&' || r == ',' || r == '\'' {
			b.WriteRune(r)
			lastUnderscore = (r == '_')
		} else if !lastUnderscore {
			b.WriteByte('_')
			lastUnderscore = true
		}
	}

	cleaned := strings.Trim(b.String(), " ._")
	for strings.Contains(cleaned, "..") {
		cleaned = strings.ReplaceAll(cleaned, "..", ".")
	}
	cleaned = strings.Trim(cleaned, " ._")
	if cleaned == "" {
		return "unnamed_file"
	}

	ext := filepath.Ext(cleaned)
	stem := strings.TrimSuffix(cleaned, ext)
	if stem == "" {
		// Hidden dotfile-like name reduced to only extension
		stem = "unnamed_file"
	}

	if _, isReserved := reservedNames[strings.ToUpper(stem)]; isReserved {
		stem = "_" + stem
	}

	cleaned = stem + ext
	if len(cleaned) > maxFilenameBytes {
		cleaned = truncateUTF8(stem, ext, maxFilenameBytes)
	}
	return cleaned
}

func truncateUTF8(stem, ext string, maxBytes int) string {
	if len(ext) >= maxBytes-4 {
		// Extremely long extension fallback
		return cutBytes(stem+ext, maxBytes)
	}
	allowedStem := maxBytes - len(ext)
	return strings.TrimRight(cutBytes(stem, allowedStem), " ._") + ext
}

func cutBytes(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	n := 0
	for _, r := range s {
		rl := utf8.RuneLen(r)
		if rl < 0 {
			rl = 1
		}
		if n+rl > maxBytes {
			break
		}
		n += rl
	}
	return s[:n]
}

// RelPath sanitizes a relative slash-separated file path (supporting nested
// directories from folder uploads) and rejects traversal attempts.
func RelPath(raw string) (string, error) {
	if strings.ContainsRune(raw, 0) {
		return "", ErrInvalidPath
	}
	normalized := strings.ReplaceAll(raw, "\\", "/")
	parts := strings.Split(normalized, "/")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		trimmed := strings.TrimSpace(p)
		if trimmed == "" {
			continue
		}
		if trimmed == "." || trimmed == ".." {
			return "", ErrInvalidPath
		}
		safe := Filename(trimmed)
		if safe == "" || safe == "." || safe == ".." {
			return "", ErrInvalidPath
		}
		out = append(out, safe)
	}
	if len(out) == 0 {
		return "", ErrInvalidPath
	}
	return strings.Join(out, "/"), nil
}

// ValidateExistingRelPath validates a relative path supplied to download, info,
// rename, or delete endpoints without altering valid Unicode characters.
func ValidateExistingRelPath(raw string) (string, error) {
	if strings.ContainsRune(raw, 0) {
		return "", ErrInvalidPath
	}
	normalized := strings.ReplaceAll(raw, "\\", "/")
	parts := strings.Split(normalized, "/")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p == "" {
			continue
		}
		if p == "." || p == ".." || strings.HasPrefix(p, ".dumbdrop-tmp-") || p == ".metadata" {
			return "", ErrInvalidPath
		}
		out = append(out, p)
	}
	if len(out) == 0 {
		return "", ErrInvalidPath
	}
	return strings.Join(out, "/"), nil
}

// ContentDisposition builds an RFC 6266 + RFC 5987 Content-Disposition header
// so browsers preserve full UTF-8 / Chinese filenames on download.
func ContentDisposition(filename string) string {
	var ascii strings.Builder
	for _, r := range filename {
		if r >= 0x20 && r <= 0x7E && r != '"' && r != '\\' && r != ';' {
			ascii.WriteRune(r)
		} else {
			ascii.WriteByte('_')
		}
	}
	fallback := ascii.String()
	if strings.Trim(fallback, "_") == "" {
		fallback = "download" + filepath.Ext(filename)
	}
	// RFC 5987 percent-encoding (spaces as %20, not +)
	encoded := strings.ReplaceAll(url.QueryEscape(filename), "+", "%20")
	return fmt.Sprintf(`attachment; filename="%s"; filename*=UTF-8''%s`, fallback, encoded)
}

// FormatBytes formats a byte size into human-readable units.
func FormatBytes(bytes int64, forcedUnit string) string {
	if bytes <= 0 {
		return "0 B"
	}
	units := []string{"B", "KB", "MB", "GB", "TB"}
	if forcedUnit != "" {
		u := strings.ToUpper(forcedUnit)
		for i, name := range units {
			if name == u {
				val := float64(bytes) / float64(int64(1)<<(10*i))
				if i == 0 {
					return fmt.Sprintf("%d B", bytes)
				}
				return fmt.Sprintf("%.2f %s", val, name)
			}
		}
	}
	val := float64(bytes)
	idx := 0
	for val >= 1024 && idx < len(units)-1 {
		val /= 1024
		idx++
	}
	if idx == 0 {
		return fmt.Sprintf("%d B", bytes)
	}
	return fmt.Sprintf("%.2f %s", val, units[idx])
}

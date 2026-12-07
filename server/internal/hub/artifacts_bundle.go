package hub

import (
	"archive/zip"
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/lazyre"
)

type artifactFileInput struct {
	Path        string
	ContentType string
	Bytes       []byte
}

var artifactAllowedExtMIME = map[string]string{
	".html":        "text/html; charset=utf-8",
	".htm":         "text/html; charset=utf-8",
	".js":          "text/javascript; charset=utf-8",
	".mjs":         "text/javascript; charset=utf-8",
	".css":         "text/css; charset=utf-8",
	".json":        "application/json; charset=utf-8",
	".webmanifest": "application/manifest+json; charset=utf-8",
	".map":         "application/json; charset=utf-8",
	".svg":         "image/svg+xml",
	".xml":         "application/xml; charset=utf-8",
	".txt":         "text/plain; charset=utf-8",
	".md":          "text/markdown; charset=utf-8",
	".csv":         "text/csv; charset=utf-8",
	".wasm":        "application/wasm",
	".png":         "image/png",
	".jpg":         "image/jpeg",
	".jpeg":        "image/jpeg",
	".gif":         "image/gif",
	".webp":        "image/webp",
	".avif":        "image/avif",
	".ico":         "image/x-icon",
	".woff2":       "font/woff2",
	".woff":        "font/woff",
	".ttf":         "font/ttf",
	".otf":         "font/otf",
	".mp3":         "audio/mpeg",
	".wav":         "audio/wav",
	".ogg":         "audio/ogg",
	".m4a":         "audio/mp4",
	".mp4":         "video/mp4",
	".webm":        "video/webm",
	".vtt":         "text/vtt; charset=utf-8",
}

func artifactMIMEForPath(relPath string) (string, bool) {
	ext := strings.ToLower(path.Ext(relPath))
	ct, ok := artifactAllowedExtMIME[ext]
	return ct, ok
}

func isArtifactCredentialPath(relPath string) bool {
	parts := strings.Split(relPath, "/")
	for _, seg := range parts {
		low := strings.ToLower(seg)
		if low == ".git" || low == ".ssh" || low == ".aws" || low == ".gnupg" || low == ".kube" {
			return true
		}
		if low == ".env" || strings.HasPrefix(low, ".env.") {
			return true
		}
		if strings.HasSuffix(low, ".pem") || strings.HasSuffix(low, ".key") || strings.HasSuffix(low, ".p12") || strings.HasSuffix(low, ".pfx") {
			return true
		}
		if identity.TransferSecretName(seg) {
			return true
		}
	}
	return false
}

func cleanArtifactRelPath(raw string) (string, error) {
	if raw == "" {
		return "", errors.New("empty file path")
	}
	if len(raw) > 512 {
		return "", fmt.Errorf("file path too long: %q", raw)
	}
	if strings.HasPrefix(raw, "/") || strings.Contains(raw, "\\") {
		return "", fmt.Errorf("invalid file path %q", raw)
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] < 0x20 || raw[i] == 0x7f {
			return "", fmt.Errorf("control character in file path %q", raw)
		}
	}
	parts := strings.Split(raw, "/")
	if len(parts) > 16 {
		return "", fmt.Errorf("file path nested too deeply: %q", raw)
	}
	for _, seg := range parts {
		if seg == "" || seg == "." || seg == ".." {
			return "", fmt.Errorf("invalid path segment in %q", raw)
		}
	}
	cleaned := strings.Join(parts, "/")
	if isArtifactCredentialPath(cleaned) {
		return "", fmt.Errorf("credential or private file %q is not allowed in a published site", cleaned)
	}
	return cleaned, nil
}

var rootRelativeAssetRE = lazyre.New(`(?i)\b(?:src|href)\s*=\s*["'](/[A-Za-z0-9_.-][^"']*)["']`)

func detectAbsoluteAssetWarnings(files []artifactFileInput) []assistantwire.ArtifactWarning {
	var warnings []assistantwire.ArtifactWarning
	for _, f := range files {
		ext := strings.ToLower(path.Ext(f.Path))
		if ext != ".html" && ext != ".htm" {
			continue
		}
		matches := rootRelativeAssetRE.FindAllSubmatch(f.Bytes, 5)
		for _, m := range matches {
			ref := string(m[1])
			if strings.HasPrefix(ref, "//") {
				continue
			}
			warnings = append(warnings, assistantwire.ArtifactWarning{
				Kind:    assistantwire.ArtifactWarningAbsoluteAssetPath,
				File:    f.Path,
				Snippet: ref,
				Message: "Root-relative path " + ref + " may break in path mode; use relative paths (e.g. ./assets/ or Vite --base ./)",
			})
			break
		}
	}
	return warnings
}

// validateArtifactFiles checks path hygiene, MIME allowlist, credential filter,
// size/count limits, and presence of index.html. Returns sorted manifest entries and
// non-blocking warnings (such as root-relative paths in path mode).
func validateArtifactFiles(files []artifactFileInput, limits ArtifactsLimitsConfig, mode string) ([]assistantwire.ArtifactFileEntry, []assistantwire.ArtifactWarning, error) {
	limits = limits.effective()
	if len(files) == 0 {
		return nil, nil, errors.New("site must include at least index.html")
	}
	if len(files) > limits.MaxFilesPerSite {
		return nil, nil, fmt.Errorf("too many files (%d > limit %d)", len(files), limits.MaxFilesPerSite)
	}
	seen := make(map[string]bool, len(files))
	entries := make([]assistantwire.ArtifactFileEntry, 0, len(files))
	cleanedInputs := make([]artifactFileInput, 0, len(files))
	var totalBytes int64
	hasIndex := false

	for _, f := range files {
		rel, err := cleanArtifactRelPath(f.Path)
		if err != nil {
			return nil, nil, err
		}
		low := strings.ToLower(rel)
		if seen[low] {
			return nil, nil, fmt.Errorf("duplicate file path %q", rel)
		}
		seen[low] = true
		ct, ok := artifactMIMEForPath(rel)
		if !ok {
			return nil, nil, fmt.Errorf("file type not allowed for published site: %q", rel)
		}
		sz := int64(len(f.Bytes))
		if sz > limits.MaxFileBytes {
			return nil, nil, fmt.Errorf("file %q exceeds max_file_bytes (%d > %d)", rel, sz, limits.MaxFileBytes)
		}
		totalBytes += sz
		if totalBytes > limits.MaxSiteBytes {
			return nil, nil, fmt.Errorf("site exceeds max_site_bytes (%d > %d)", totalBytes, limits.MaxSiteBytes)
		}
		if rel == "index.html" {
			hasIndex = true
		}
		sum := sha256.Sum256(f.Bytes)
		entries = append(entries, assistantwire.ArtifactFileEntry{
			Path:        rel,
			SHA256:      hex.EncodeToString(sum[:]),
			SizeBytes:   sz,
			ContentType: assistantwire.ArtifactMIME(ct),
		})
		cleanedInputs = append(cleanedInputs, artifactFileInput{
			Path:        rel,
			ContentType: ct,
			Bytes:       f.Bytes,
		})
	}
	if !hasIndex {
		return nil, nil, errors.New("site must contain index.html at root")
	}
	slices.SortFunc(entries, func(a, b assistantwire.ArtifactFileEntry) int {
		return cmp.Compare(a.Path, b.Path)
	})

	var warnings []assistantwire.ArtifactWarning
	if mode == "" || mode == artifactModePath {
		warnings = append(warnings, detectAbsoluteAssetWarnings(cleanedInputs)...)
	}
	return entries, warnings, nil
}

// validateArtifactManifestEntries validates pre-uploaded manifest entries (used by bus draft.submit).
func validateArtifactManifestEntries(entries []assistantwire.ArtifactFileEntry, limits ArtifactsLimitsConfig) ([]assistantwire.ArtifactFileEntry, int64, error) {
	limits = limits.effective()
	if len(entries) == 0 {
		return nil, 0, errors.New("site must include at least index.html")
	}
	if len(entries) > limits.MaxFilesPerSite {
		return nil, 0, fmt.Errorf("too many files (%d > limit %d)", len(entries), limits.MaxFilesPerSite)
	}
	seen := make(map[string]bool, len(entries))
	out := make([]assistantwire.ArtifactFileEntry, 0, len(entries))
	var totalBytes int64
	hasIndex := false
	for _, e := range entries {
		rel, err := cleanArtifactRelPath(e.Path)
		if err != nil {
			return nil, 0, err
		}
		low := strings.ToLower(rel)
		if seen[low] {
			return nil, 0, fmt.Errorf("duplicate file path %q", rel)
		}
		seen[low] = true
		ct, ok := artifactMIMEForPath(rel)
		if !ok {
			return nil, 0, fmt.Errorf("file type not allowed for published site: %q", rel)
		}
		if !isValidArtifactSHA256(e.SHA256) {
			return nil, 0, fmt.Errorf("invalid sha256 for %q", rel)
		}
		if e.SizeBytes < 0 || e.SizeBytes > limits.MaxFileBytes {
			return nil, 0, fmt.Errorf("file %q exceeds max_file_bytes", rel)
		}
		totalBytes += e.SizeBytes
		if totalBytes > limits.MaxSiteBytes {
			return nil, 0, fmt.Errorf("site exceeds max_site_bytes")
		}
		if rel == "index.html" {
			hasIndex = true
		}
		out = append(out, assistantwire.ArtifactFileEntry{
			Path:        rel,
			SHA256:      e.SHA256,
			SizeBytes:   e.SizeBytes,
			ContentType: assistantwire.ArtifactMIME(ct),
		})
	}
	if !hasIndex {
		return nil, 0, errors.New("site must contain index.html at root")
	}
	slices.SortFunc(out, func(a, b assistantwire.ArtifactFileEntry) int {
		return cmp.Compare(a.Path, b.Path)
	})
	return out, totalBytes, nil
}

// computeArtifactContentSHA256 produces a deterministic digest binding the exact
// sorted file manifest, network_level, and allow_downloads so confirmation verifies
// nothing changed between preview and publish.
func computeArtifactContentSHA256(entries []assistantwire.ArtifactFileEntry, networkLevel string, allowDownloads bool) string {
	sorted := slices.Clone(entries)
	slices.SortFunc(sorted, func(a, b assistantwire.ArtifactFileEntry) int {
		return cmp.Compare(a.Path, b.Path)
	})
	payload, _ := json.Marshal(struct {
		NetworkLevel   string                            `json:"network_level"`
		AllowDownloads bool                              `json:"allow_downloads"`
		Files          []assistantwire.ArtifactFileEntry `json:"files"`
	}{
		NetworkLevel:   networkLevel,
		AllowDownloads: allowDownloads,
		Files:          sorted,
	})
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:])
}

// extractArtifactZip unpacks an uploaded .zip archive in memory with strict zip-bomb
// bounds, symlink rejection, and optional stripping of a single top-level wrapper folder
// (such as dist/index.html -> index.html).
func extractArtifactZip(raw []byte, limits ArtifactsLimitsConfig) ([]artifactFileInput, error) {
	limits = limits.effective()
	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return nil, fmt.Errorf("invalid zip archive: %w", err)
	}
	type rawEntry struct {
		name  string
		bytes []byte
	}
	var extracted []rawEntry
	var totalBytes int64
	for _, f := range zr.File {
		name := strings.ReplaceAll(f.Name, "\\", "/")
		if strings.HasPrefix(name, "__MACOSX/") || strings.HasSuffix(name, "/.DS_Store") || name == ".DS_Store" {
			continue
		}
		mode := f.Mode()
		if mode&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("symlinks are not allowed in zip archive: %q", f.Name)
		}
		if f.FileInfo().IsDir() || strings.HasSuffix(name, "/") {
			continue
		}
		if mode != 0 && !mode.IsRegular() {
			return nil, fmt.Errorf("special file not allowed in zip archive: %q", f.Name)
		}
		if len(extracted) >= limits.MaxFilesPerSite {
			return nil, fmt.Errorf("zip archive exceeds max_files_per_site (%d)", limits.MaxFilesPerSite)
		}
		rc, err := f.Open()
		if err != nil {
			return nil, fmt.Errorf("open zip entry %q: %w", f.Name, err)
		}
		remaining := limits.MaxSiteBytes - totalBytes
		capRead := min(limits.MaxFileBytes, remaining)
		data, readErr := io.ReadAll(io.LimitReader(rc, capRead+1))
		_ = rc.Close()
		if readErr != nil {
			return nil, fmt.Errorf("read zip entry %q: %w", f.Name, readErr)
		}
		if int64(len(data)) > limits.MaxFileBytes {
			return nil, fmt.Errorf("zip entry %q exceeds max_file_bytes (%d)", f.Name, limits.MaxFileBytes)
		}
		totalBytes += int64(len(data))
		if totalBytes > limits.MaxSiteBytes {
			return nil, fmt.Errorf("zip archive uncompressed size exceeds max_site_bytes (%d)", limits.MaxSiteBytes)
		}
		extracted = append(extracted, rawEntry{name: strings.TrimPrefix(name, "./"), bytes: data})
	}
	if len(extracted) == 0 {
		return nil, errors.New("zip archive is empty")
	}

	// If no root index.html exists, check if all files share one top-level folder (e.g. dist/).
	hasRootIndex := false
	firstPrefix := ""
	allSharePrefix := true
	for _, e := range extracted {
		if e.name == "index.html" {
			hasRootIndex = true
			break
		}
		head, rest, hasSlash := strings.Cut(e.name, "/")
		if !hasSlash || head == "" || rest == "" {
			allSharePrefix = false
			continue
		}
		if firstPrefix == "" {
			firstPrefix = head + "/"
		} else if !strings.HasPrefix(e.name, firstPrefix) {
			allSharePrefix = false
		}
	}

	out := make([]artifactFileInput, 0, len(extracted))
	for _, e := range extracted {
		p := e.name
		if !hasRootIndex && allSharePrefix && firstPrefix != "" {
			p = strings.TrimPrefix(p, firstPrefix)
		}
		out = append(out, artifactFileInput{Path: p, Bytes: e.bytes})
	}
	return out, nil
}

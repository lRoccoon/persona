package webpublishadapt

import (
	"archive/zip"
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	blobUploadChunkBytes = 256 << 10 // 256 KiB per bus frame
	defaultMaxSiteBytes  = 50 << 20
	defaultMaxFileBytes  = 10 << 20
	defaultMaxFiles      = 500
)

type bundleLimits struct {
	maxSiteBytes int64
	maxFileBytes int64
	maxFiles     int
}

func limitsFromConfig(cfg assistantwire.ArtifactBusConfig) bundleLimits {
	l := bundleLimits{
		maxSiteBytes: cfg.MaxSiteBytes,
		maxFileBytes: cfg.MaxFileBytes,
		maxFiles:     cfg.MaxFilesPerSite,
	}
	if l.maxSiteBytes <= 0 {
		l.maxSiteBytes = defaultMaxSiteBytes
	}
	if l.maxFileBytes <= 0 {
		l.maxFileBytes = defaultMaxFileBytes
	}
	if l.maxFiles <= 0 {
		l.maxFiles = defaultMaxFiles
	}
	return l
}

type bundleFile struct {
	path        string
	contentType string
	sha256      string
	bytes       []byte
}

var allowedExtMIME = map[string]string{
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

func isCredentialPath(relPath string) bool {
	for _, seg := range strings.Split(relPath, "/") {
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

func cleanRelPath(raw string) (string, error) {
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
	if isCredentialPath(cleaned) {
		return "", fmt.Errorf("credential or private file %q is not allowed in a published site", cleaned)
	}
	return cleaned, nil
}

func wrapHTMLIfFragment(raw, title string) []byte {
	trimmed := strings.TrimSpace(raw)
	low := strings.ToLower(trimmed)
	if strings.HasPrefix(low, "<!doctype") || strings.HasPrefix(low, "<html") {
		return []byte(raw)
	}
	if title == "" {
		title = "Published Page"
	}
	escapedTitle := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(title)
	return []byte("<!doctype html>\n<html lang=\"en\">\n<head>\n<meta charset=\"utf-8\">\n<meta name=\"viewport\" content=\"width=device-width, initial-scale=1\">\n<title>" + escapedTitle + "</title>\n</head>\n<body>\n" + raw + "\n</body>\n</html>\n")
}

func prepareBundle(raw []bundleFile, limits bundleLimits) ([]bundleFile, []assistantwire.ArtifactFileEntry, error) {
	if len(raw) == 0 {
		return nil, nil, errors.New("site must contain at least index.html")
	}
	if len(raw) > limits.maxFiles {
		return nil, nil, fmt.Errorf("too many files (%d > limit %d)", len(raw), limits.maxFiles)
	}
	seen := make(map[string]bool, len(raw))
	files := make([]bundleFile, 0, len(raw))
	entries := make([]assistantwire.ArtifactFileEntry, 0, len(raw))
	var totalBytes int64
	hasIndex := false

	for _, f := range raw {
		rel, err := cleanRelPath(f.path)
		if err != nil {
			return nil, nil, err
		}
		low := strings.ToLower(rel)
		if seen[low] {
			return nil, nil, fmt.Errorf("duplicate file path %q", rel)
		}
		seen[low] = true
		ct, ok := allowedExtMIME[strings.ToLower(path.Ext(rel))]
		if !ok {
			return nil, nil, fmt.Errorf("file type not allowed for published site: %q", rel)
		}
		sz := int64(len(f.bytes))
		if sz > limits.maxFileBytes {
			return nil, nil, fmt.Errorf("file %q exceeds max_file_bytes (%d > %d)", rel, sz, limits.maxFileBytes)
		}
		totalBytes += sz
		if totalBytes > limits.maxSiteBytes {
			return nil, nil, fmt.Errorf("site exceeds max_site_bytes (%d > %d)", totalBytes, limits.maxSiteBytes)
		}
		if rel == "index.html" {
			hasIndex = true
		}
		sum := sha256.Sum256(f.bytes)
		digest := hex.EncodeToString(sum[:])
		files = append(files, bundleFile{
			path:        rel,
			contentType: ct,
			sha256:      digest,
			bytes:       f.bytes,
		})
		entries = append(entries, assistantwire.ArtifactFileEntry{
			Path:        rel,
			SHA256:      digest,
			SizeBytes:   sz,
			ContentType: assistantwire.ArtifactMIME(ct),
		})
	}
	if !hasIndex {
		return nil, nil, errors.New("site must contain index.html at root")
	}
	slices.SortFunc(entries, func(a, b assistantwire.ArtifactFileEntry) int {
		return cmp.Compare(a.Path, b.Path)
	})
	return files, entries, nil
}

func extractZipArchive(raw []byte, limits bundleLimits) ([]bundleFile, error) {
	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return nil, fmt.Errorf("invalid zip archive: %w", err)
	}
	type rawEntry struct {
		name string
		data []byte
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
		if len(extracted) >= limits.maxFiles {
			return nil, fmt.Errorf("zip archive exceeds max_files_per_site (%d)", limits.maxFiles)
		}
		rc, err := f.Open()
		if err != nil {
			return nil, fmt.Errorf("open zip entry %q: %w", f.Name, err)
		}
		remaining := limits.maxSiteBytes - totalBytes
		capRead := min(limits.maxFileBytes, remaining)
		data, readErr := io.ReadAll(io.LimitReader(rc, capRead+1))
		_ = rc.Close()
		if readErr != nil {
			return nil, fmt.Errorf("read zip entry %q: %w", f.Name, readErr)
		}
		if int64(len(data)) > limits.maxFileBytes {
			return nil, fmt.Errorf("zip entry %q exceeds max_file_bytes (%d)", f.Name, limits.maxFileBytes)
		}
		totalBytes += int64(len(data))
		if totalBytes > limits.maxSiteBytes {
			return nil, fmt.Errorf("zip archive uncompressed size exceeds max_site_bytes (%d)", limits.maxSiteBytes)
		}
		extracted = append(extracted, rawEntry{name: strings.TrimPrefix(name, "./"), data: data})
	}
	if len(extracted) == 0 {
		return nil, errors.New("zip archive is empty")
	}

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

	out := make([]bundleFile, 0, len(extracted))
	for _, e := range extracted {
		p := e.name
		if !hasRootIndex && allSharePrefix && firstPrefix != "" {
			p = strings.TrimPrefix(p, firstPrefix)
		}
		out = append(out, bundleFile{path: p, bytes: e.data})
	}
	return out, nil
}

func (p *Port) readSourcePath(ctx context.Context, machine, sourcePath, cwd string, limits bundleLimits) ([]bundleFile, string, error) {
	var pack proto.FilePack
	if err := p.host.Call(ctx, machine, proto.MethodFilePack, proto.FilePackRequest{Path: sourcePath, Cwd: cwd}, &pack); err != nil {
		return nil, "", fmt.Errorf("read %s on %s: %w", sourcePath, machine, err)
	}
	if pack.Temp && pack.Path != "" {
		defer func() {
			_ = p.host.Call(context.WithoutCancel(ctx), machine, proto.MethodFilePackDone, map[string]string{"path": pack.Path}, nil)
		}()
	}

	maxTransfer := limits.maxSiteBytes + (2 << 20) // allow zip central directory overhead
	if pack.Kind == proto.FilePackFile && !strings.HasSuffix(strings.ToLower(pack.Name), ".zip") {
		maxTransfer = limits.maxFileBytes
	}
	if pack.Size < 0 || pack.Size > maxTransfer {
		return nil, "", fmt.Errorf("%s is too large (%d bytes > limit %d bytes)", sourcePath, pack.Size, maxTransfer)
	}

	raw := make([]byte, 0, pack.Size)
	h := sha256.New()
	var offset int64
	for offset < pack.Size {
		want := int(min(int64(proto.FileDownloadChunkBytes), pack.Size-offset))
		var chunk proto.FileChunk
		err := p.host.Call(ctx, machine, "file.chunk", proto.FileChunkRequest{
			Path:     pack.Path,
			Offset:   offset,
			Length:   want,
			Revision: pack.Revision,
		}, &chunk)
		if err != nil {
			return nil, "", fmt.Errorf("read chunk of %s: %w", sourcePath, err)
		}
		if len(chunk.Data) == 0 {
			return nil, "", fmt.Errorf("unexpected EOF while reading %s", sourcePath)
		}
		if int64(len(raw))+int64(len(chunk.Data)) > maxTransfer {
			return nil, "", fmt.Errorf("%s grew past size limit while reading", sourcePath)
		}
		raw = append(raw, chunk.Data...)
		_, _ = h.Write(chunk.Data)
		offset += int64(len(chunk.Data))
	}
	if pack.SHA256 != "" && !strings.EqualFold(hex.EncodeToString(h.Sum(nil)), pack.SHA256) {
		return nil, "", fmt.Errorf("checksum mismatch while reading %s", sourcePath)
	}

	nameLower := strings.ToLower(pack.Name)
	switch {
	case pack.Kind == proto.FilePackDir || strings.HasSuffix(nameLower, ".zip"):
		files, err := extractZipArchive(raw, limits)
		return files, pack.Name, err
	case strings.HasSuffix(nameLower, ".html") || strings.HasSuffix(nameLower, ".htm"):
		return []bundleFile{{path: "index.html", bytes: raw}}, pack.Name, nil
	default:
		return nil, "", fmt.Errorf("source_path %q must be a directory, a .zip archive, or an .html file", sourcePath)
	}
}

func uploadMissingBlobs(ctx context.Context, hub HubClient, files []bundleFile) error {
	unique := make(map[string][]byte, len(files))
	hashes := make([]string, 0, len(files))
	for _, f := range files {
		if _, seen := unique[f.sha256]; !seen {
			unique[f.sha256] = f.bytes
			hashes = append(hashes, f.sha256)
		}
	}
	slices.Sort(hashes)

	hasRes, err := hub.ArtifactsBlobsHas(ctx, assistantwire.ArtifactBlobsHasParams{Hashes: hashes})
	if err != nil {
		return fmt.Errorf("check existing blobs: %w", err)
	}
	present := make(map[string]bool, len(hasRes.Present))
	for _, h := range hasRes.Present {
		present[h] = true
	}

	for _, digest := range hashes {
		if present[digest] {
			continue
		}
		data := unique[digest]
		total := int64(len(data))
		if total == 0 {
			if _, err := hub.ArtifactsBlobPut(ctx, assistantwire.ArtifactBlobPutParams{
				SHA256:     digest,
				TotalBytes: 0,
				Offset:     0,
				Data:       nil,
				Done:       true,
			}); err != nil {
				return fmt.Errorf("upload blob %s: %w", digest[:12], err)
			}
			continue
		}
		for off := int64(0); off < total; off += blobUploadChunkBytes {
			end := min(off+blobUploadChunkBytes, total)
			done := end == total
			if _, err := hub.ArtifactsBlobPut(ctx, assistantwire.ArtifactBlobPutParams{
				SHA256:     digest,
				TotalBytes: total,
				Offset:     off,
				Data:       data[off:end],
				Done:       done,
			}); err != nil {
				return fmt.Errorf("upload blob %s: %w", digest[:12], err)
			}
		}
	}
	return nil
}

func bundlePreviewText(title, summary string, files []bundleFile) string {
	var b strings.Builder
	b.WriteString(title)
	if summary != "" {
		b.WriteByte('\n')
		b.WriteString(summary)
	}
	const maxSample = 16 << 10
	for _, f := range files {
		ext := strings.ToLower(path.Ext(f.path))
		if ext != ".html" && ext != ".htm" && ext != ".js" && ext != ".mjs" && ext != ".css" && ext != ".json" && ext != ".txt" && ext != ".md" && ext != ".svg" {
			continue
		}
		if b.Len() >= maxSample {
			break
		}
		b.WriteByte('\n')
		rem := maxSample - b.Len()
		chunk := f.bytes
		if len(chunk) > rem {
			chunk = chunk[:rem]
		}
		b.Write(chunk)
	}
	return b.String()
}

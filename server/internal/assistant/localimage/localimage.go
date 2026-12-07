// Package localimage reads a picture file strictly inside a directory on the manager's own computer. The directory is
// taken under its real path too (a ~/.persona that is a symbolic link still names it), the file is opened through
// os.Root, so neither ".." nor a symbolic link leads out of it, and only a regular file of at most MaxBytes whose first
// bytes are a PNG, JPEG, WebP or GIF is read. The assistant's visual evidence (visual_evidence.go) and the pictures of
// a channel's answers (assistant/channelimages) read their files through it.
//
//persona:layer library
package localimage

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/botcard"
)

// MaxBytes is the most a picture read here may hold: botcard.MaxUploadImageBytes, 5 MiB.
const MaxBytes = botcard.MaxUploadImageBytes

// Read reads an image strictly contained inside root using os.OpenRoot (which prevents symlink TOCTOU escapes at the
// OS openat boundary), normalizes both relative paths and macOS symlink-aliased absolute roots (e.g. /var vs
// /private/var), rejects non-regular files such as FIFOs/directories before and after open (O_NONBLOCK on Unix), and
// enforces the MaxBytes cap and PNG/JPEG/WebP/GIF magic bytes. It returns the file's path relative to root and its
// bytes, or a code (invalid_path, invalid_format, too_large, read_failed) and the error.
func Read(root, relOrAbs string) (string, []byte, string, error) {
	cleanRoot := filepath.Clean(root)
	realRoot, err := filepath.EvalSymlinks(cleanRoot)
	if err != nil {
		return "", nil, "invalid_path", fmt.Errorf("artifact root unavailable: %w", err)
	}
	rel, ok := resolveRelUnderRoot(cleanRoot, realRoot, relOrAbs)
	if !ok {
		return "", nil, "invalid_path", errors.New("image path escapes artifact root")
	}

	dirRoot, err := os.OpenRoot(realRoot)
	if err != nil {
		return "", nil, "invalid_path", fmt.Errorf("artifact root unavailable: %w", err)
	}
	defer dirRoot.Close()

	// Pre-open Stat inside os.Root resolves symlinks strictly within realRoot without opening
	// FIFOs or device nodes; any symlink escaping realRoot is rejected by the kernel/stdlib.
	fi, err := dirRoot.Stat(rel)
	if err != nil {
		if isRootEscapeError(err) {
			return "", nil, "invalid_path", errors.New("symlink target escapes artifact root")
		}
		return "", nil, "read_failed", err
	}
	if !fi.Mode().IsRegular() {
		return "", nil, "invalid_path", errors.New("image path is not a regular file")
	}
	if fi.Size() <= 0 {
		return "", nil, "invalid_format", errors.New("image file is empty")
	}
	if fi.Size() > MaxBytes {
		return "", nil, "too_large", fmt.Errorf("image exceeds %d MiB limit", MaxBytes>>20)
	}

	f, err := openRootFile(dirRoot, rel)
	if err != nil {
		if isRootEscapeError(err) {
			return "", nil, "invalid_path", errors.New("symlink target escapes artifact root")
		}
		return "", nil, "read_failed", err
	}
	defer f.Close()

	// Post-open fstat eliminates TOCTOU swaps to FIFOs/devices or oversize files.
	ofi, err := f.Stat()
	if err != nil {
		return "", nil, "read_failed", err
	}
	if !ofi.Mode().IsRegular() {
		return "", nil, "invalid_path", errors.New("image path is not a regular file")
	}
	if ofi.Size() <= 0 {
		return "", nil, "invalid_format", errors.New("image file is empty")
	}
	if ofi.Size() > MaxBytes {
		return "", nil, "too_large", fmt.Errorf("image exceeds %d MiB limit", MaxBytes>>20)
	}

	data, err := io.ReadAll(io.LimitReader(f, MaxBytes+1))
	if err != nil {
		return "", nil, "read_failed", err
	}
	if len(data) == 0 {
		return "", nil, "invalid_format", errors.New("image file is empty")
	}
	if len(data) > MaxBytes {
		return "", nil, "too_large", fmt.Errorf("image exceeds %d MiB limit", MaxBytes>>20)
	}
	if _, _, ok := botcard.DetectImageMIME(data); !ok {
		return "", nil, "invalid_format", errors.New("file bytes are not PNG, JPEG, WebP, or GIF")
	}
	return rel, data, "", nil
}

func resolveRelUnderRoot(cleanRoot, realRoot, relOrAbs string) (string, bool) {
	isStrictRel := func(rel string) bool {
		return rel != "" && rel != "." && rel != ".." &&
			!strings.HasPrefix(rel, ".."+string(filepath.Separator)) &&
			!filepath.IsAbs(rel)
	}
	if !filepath.IsAbs(relOrAbs) {
		rel := filepath.Clean(filepath.FromSlash(relOrAbs))
		return rel, isStrictRel(rel)
	}
	cleaned := filepath.Clean(relOrAbs)
	if rel, err := filepath.Rel(realRoot, cleaned); err == nil && isStrictRel(rel) {
		return rel, true
	}
	if cleanRoot != realRoot {
		if rel, err := filepath.Rel(cleanRoot, cleaned); err == nil && isStrictRel(rel) {
			return rel, true
		}
	}
	return "", false
}

func isRootEscapeError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, os.ErrInvalid) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "escapes from parent") || strings.Contains(msg, "path escapes")
}

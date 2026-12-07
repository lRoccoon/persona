package kb

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"time"
)

const crosswalkMaxBytes = 4 << 20

// CrosswalkPeers returns the deduplicated, sorted knowledge-base chat IDs paired
// with chatID in chats/.crosswalk.json (both larksync -> gateway and gateway ->
// larksync directions). A missing file returns (nil, nil); symlink, oversized,
// I/O, or JSON parse errors are returned so security-sensitive callers can fail closed.
func (s *Store) CrosswalkPeers(chatID string) ([]string, error) {
	if s == nil || chatID == "" {
		return nil, nil
	}
	path := filepath.Join(s.Dir, KindChat, crosswalkFile)
	info, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("crosswalk %s is not a regular file", crosswalkFile)
	}
	if info.Size() > crosswalkMaxBytes {
		return nil, fmt.Errorf("crosswalk %s exceeds %d bytes", crosswalkFile, crosswalkMaxBytes)
	}
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()
	fInfo, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fInfo.Mode().IsRegular() || !os.SameFile(info, fInfo) {
		return nil, fmt.Errorf("crosswalk %s changed during open", crosswalkFile)
	}
	raw, err := io.ReadAll(io.LimitReader(f, crosswalkMaxBytes+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > crosswalkMaxBytes {
		return nil, fmt.Errorf("crosswalk %s exceeds %d bytes", crosswalkFile, crosswalkMaxBytes)
	}
	var walk map[string]string
	if err := json.Unmarshal(raw, &walk); err != nil {
		return nil, err
	}
	if len(walk) == 0 {
		return nil, nil
	}
	seen := map[string]bool{chatID: true}
	var peers []string
	if gw := walk[chatID]; gw != "" && !seen[gw] {
		seen[gw] = true
		peers = append(peers, gw)
	}
	for syncID, gw := range walk {
		if gw == chatID && syncID != "" && !seen[syncID] {
			seen[syncID] = true
			peers = append(peers, syncID)
		}
	}
	sort.Strings(peers)
	return peers, nil
}

// DayFileSizes returns the byte sizes of a chat's day archive file and its
// receipt baseline and log without reading those files into memory.
// Missing files report 0; non-regular files (such as symlinks) or stat errors fail closed.
func (s *Store) DayFileSizes(chatID, day string) (dayBytes, receiptsBytes int64, err error) {
	if s == nil || chatID == "" || day == "" {
		return 0, 0, nil
	}
	if SafeID(chatID) == "" {
		return 0, 0, fmt.Errorf("invalid chat id %q", chatID)
	}
	if len(day) != len("2006-01-02") {
		return 0, 0, fmt.Errorf("invalid day %q", day)
	}
	if parsed, perr := time.Parse("2006-01-02", day); perr != nil || parsed.Format("2006-01-02") != day {
		return 0, 0, fmt.Errorf("invalid day %q", day)
	}
	statRegular := func(path string) (int64, error) {
		info, err := os.Lstat(path)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return 0, nil
			}
			return 0, err
		}
		if !info.Mode().IsRegular() {
			return 0, fmt.Errorf("%s is not a regular file", filepath.Base(path))
		}
		return info.Size(), nil
	}
	dayBytes, err = statRegular(s.path(KindChat, chatID, "messages", day+".md"))
	if err != nil {
		return 0, 0, err
	}
	receiptsBytes, err = statRegular(s.path(KindChat, chatID, ingestReceipts))
	if err != nil {
		return 0, 0, err
	}
	logBytes, err := statRegular(s.path(KindChat, chatID, ingestReceiptLog))
	if err != nil {
		return 0, 0, err
	}
	return dayBytes, receiptsBytes + logBytes, nil
}

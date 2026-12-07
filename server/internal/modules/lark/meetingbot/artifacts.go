package meetingbot

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"net/url"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/larkmeetingwire"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

const (
	materialFetchTimeout   = 10 * time.Second
	materialPersistTimeout = 5 * time.Second
	epochSecThreshold      = int64(1_000_000_000)
)

type pendingMaterial struct {
	isChat bool
	share  larkmeetingwire.ShareItem
	chat   larkmeetingwire.ChatItem
	seenAt time.Time
}

func chatHasMaterial(chat larkmeetingwire.ChatItem) bool {
	return chat.ImageKey != "" || chat.FileKey != "" || len(chat.Links) > 0
}

func (sess *session) seedArtifactsLocked(arts []recordingwire.Artifact) {
	for _, a := range arts {
		if a.Content != "" || a.HasImage || a.UnreadableReason != "" {
			sess.markArtifactFetchedLocked(string(a.ID), string(a.ShareID), a.URL)
		}
	}
}

func (sess *session) markArtifactFetchedLocked(id, shareID, rawURL string) {
	if sess.fetchedArtifacts == nil {
		sess.fetchedArtifacts = map[string]struct{}{}
	}
	if id != "" {
		sess.fetchedArtifacts["id:"+id] = struct{}{}
	}
	if shareID != "" {
		sess.fetchedArtifacts["share:"+shareID] = struct{}{}
	}
	if cu := canonicalURL(rawURL); cu != "" {
		sess.fetchedArtifacts["url:"+cu] = struct{}{}
	}
}

func (sess *session) isArtifactFetched(id, shareID, rawURL string) bool {
	sess.mu.Lock()
	defer sess.mu.Unlock()
	if id != "" {
		if _, ok := sess.fetchedArtifacts["id:"+id]; ok {
			return true
		}
	}
	if shareID != "" {
		if _, ok := sess.fetchedArtifacts["share:"+shareID]; ok {
			return true
		}
	}
	if cu := canonicalURL(rawURL); cu != "" {
		if _, ok := sess.fetchedArtifacts["url:"+cu]; ok {
			return true
		}
	}
	return false
}

func (sess *session) markArtifactFetched(id, shareID, rawURL string) {
	sess.mu.Lock()
	sess.markArtifactFetchedLocked(id, shareID, rawURL)
	sess.mu.Unlock()
}

// persistMaterials fetches readable content / chat images outside sess.mu and persists every
// shared artifact immediately to the recording so nothing is lost on crash or hub restart.
// Permission denials and missing scopes degrade cleanly and never interrupt the meeting.
func (sess *session) persistMaterials(ctx context.Context, items []pendingMaterial) {
	sess.mu.Lock()
	recID := sess.recordingID
	startedAt := sess.startedAt
	clock := sess.clock
	sess.mu.Unlock()

	for _, item := range items {
		if item.isChat {
			sess.persistChatMaterial(ctx, recID, startedAt, clock, item.chat, item.seenAt)
		} else {
			sess.persistShareMaterial(ctx, recID, startedAt, clock, item.share, item.seenAt)
		}
	}
}

func (sess *session) persistShareMaterial(
	ctx context.Context,
	recID string,
	startedAt time.Time,
	clock *captionClock,
	sh larkmeetingwire.ShareItem,
	seenAt time.Time,
) {
	shareID := strings.TrimSpace(string(sh.ShareID))
	rawURL := strings.TrimSpace(sh.URL)
	if shareID == "" && rawURL == "" {
		return
	}
	artID := shareArtifactID(shareID, rawURL)
	atSec, wallTime := eventTimestamp(sh.TimeMs, seenAt, clock, startedAt)

	title := strings.TrimSpace(sh.Title)
	var content, reason string

	shouldFetch := rawURL != "" || (sh.ObjType != "" && sh.FileToken != "")
	if shouldFetch && !sess.isArtifactFetched(string(artID), shareID, rawURL) {
		fetchCtx, cancel := context.WithTimeout(ctx, materialFetchTimeout)
		doc, err := sess.client.ReadSharedDoc(fetchCtx, rawURL, sh.ObjType, sh.FileToken)
		cancel()
		if err != nil {
			reason = classifyChatError("doc", err)
		} else {
			if doc.Title != "" && title == "" {
				title = doc.Title
			}
			content = doc.Content
			reason = doc.UnreadableReason
		}
		if content != "" || reason != "" {
			sess.markArtifactFetched(string(artID), shareID, rawURL)
		}
	}

	if title == "" && rawURL != "" {
		title = linkFallbackTitle(rawURL)
	}
	upsert := recordingwire.ArtifactUpsert{
		ID:               artID,
		Kind:             recordingwire.ArtifactDoc,
		Source:           recordingwire.ArtifactSourceMagicShare,
		At:               atSec,
		Sharer:           strings.TrimSpace(sh.SharedBy),
		ShareID:          recordingwire.ArtifactShareID(shareID),
		Title:            title,
		URL:              rawURL,
		Content:          content,
		UnreadableReason: reason,
	}
	if sh.Action == larkmeetingwire.ShareEnded {
		upsert.EndedAt = wallTime
	} else {
		upsert.SharedAt = wallTime
	}
	sess.upsertArtifactBestEffort(ctx, recID, upsert)
}

func (sess *session) persistChatMaterial(
	ctx context.Context,
	recID string,
	startedAt time.Time,
	clock *captionClock,
	chat larkmeetingwire.ChatItem,
	seenAt time.Time,
) {
	atSec, wallTime := eventTimestamp(chat.TimeMs, seenAt, clock, startedAt)
	sharer := strings.TrimSpace(chat.Sender)
	msgID := strings.TrimSpace(string(chat.MessageID))

	if key := strings.TrimSpace(string(chat.ImageKey)); key != "" {
		artID := chatResourceArtifactID("chat_img", msgID, key)
		var imgData []byte
		var imgMime string
		var imgW, imgH int
		var reason string
		if !sess.isArtifactFetched(string(artID), "", "") {
			if msgID == "" {
				reason = "meeting chat image download requires a message ID"
			} else {
				fetchCtx, cancel := context.WithTimeout(ctx, materialFetchTimeout)
				data, _, err := sess.client.Resource(fetchCtx, msgID, key, "image", recordingwire.MaxArtifactImageBytes)
				cancel()
				if err != nil {
					reason = classifyChatError("im", err)
				} else if mime, w, h, verr := validateImageBytes(data); verr != nil {
					reason = verr.Error()
				} else {
					imgData, imgMime, imgW, imgH = data, mime, w, h
				}
			}
			sess.markArtifactFetched(string(artID), "", "")
		}
		title := strings.TrimSpace(chat.FileName)
		if title == "" {
			title = "Chat image"
		}
		sess.upsertArtifactBestEffort(ctx, recID, recordingwire.ArtifactUpsert{
			ID:               artID,
			Kind:             recordingwire.ArtifactImage,
			Source:           recordingwire.ArtifactSourceChat,
			At:               atSec,
			SharedAt:         wallTime,
			Sharer:           sharer,
			MessageID:        recordingwire.ArtifactMessageID(msgID),
			ResourceKey:      recordingwire.ArtifactResourceKey(key),
			Title:            title,
			Caption:          strings.TrimSpace(chat.Text),
			UnreadableReason: reason,
			ImageData:        imgData,
			Mime:             imgMime,
			Width:            imgW,
			Height:           imgH,
		})
	}

	if key := strings.TrimSpace(string(chat.FileKey)); key != "" {
		artID := chatResourceArtifactID("chat_file", msgID, key)
		title := strings.TrimSpace(chat.FileName)
		if title == "" {
			title = "Shared file"
		}
		sess.upsertArtifactBestEffort(ctx, recID, recordingwire.ArtifactUpsert{
			ID:               artID,
			Kind:             recordingwire.ArtifactFile,
			Source:           recordingwire.ArtifactSourceChat,
			At:               atSec,
			SharedAt:         wallTime,
			Sharer:           sharer,
			MessageID:        recordingwire.ArtifactMessageID(msgID),
			ResourceKey:      recordingwire.ArtifactResourceKey(key),
			Title:            title,
			Caption:          strings.TrimSpace(chat.Text),
			UnreadableReason: "meeting chat file binary is not extracted; see original file in chat",
		})
	}

	for _, rawLink := range chat.Links {
		link := strings.TrimSpace(rawLink)
		if link == "" {
			continue
		}
		artID := urlArtifactID(link)
		kind := recordingwire.ArtifactLink
		var title, content, reason string

		if !sess.isArtifactFetched(string(artID), "", link) {
			fetchCtx, cancel := context.WithTimeout(ctx, materialFetchTimeout)
			doc, err := sess.client.ReadSharedDoc(fetchCtx, link, "", "")
			cancel()
			if err != nil {
				reason = classifyChatError("doc", err)
			} else {
				if doc.ObjType != "" {
					kind = recordingwire.ArtifactDoc
				}
				title = doc.Title
				content = doc.Content
				reason = doc.UnreadableReason
			}
			if content != "" || reason != "" || kind == recordingwire.ArtifactLink {
				sess.markArtifactFetched(string(artID), "", link)
			}
		}
		if title == "" {
			title = linkFallbackTitle(link)
		}
		caption := chatCaptionExcludingBareLink(chat.Text, link)
		sess.upsertArtifactBestEffort(ctx, recID, recordingwire.ArtifactUpsert{
			ID:               artID,
			Kind:             kind,
			Source:           recordingwire.ArtifactSourceChat,
			At:               atSec,
			SharedAt:         wallTime,
			Sharer:           sharer,
			MessageID:        recordingwire.ArtifactMessageID(msgID),
			Title:            title,
			URL:              link,
			Content:          content,
			Caption:          caption,
			UnreadableReason: reason,
		})
	}
}

func (sess *session) upsertArtifactBestEffort(ctx context.Context, recID string, upsert recordingwire.ArtifactUpsert) {
	persistBase := ctx
	if persistBase.Err() != nil {
		// On shutdown, still flush the already-observed artifact metadata with a brief bounded context.
		persistBase = context.Background()
	}
	persistCtx, cancel := context.WithTimeout(persistBase, materialPersistTimeout)
	defer cancel()
	if _, _, err := sess.capture.UpsertArtifact(persistCtx, recID, upsert); err != nil {
		sess.svc.logf("meetingbot: persist artifact recording=%s kind=%s failed: %v", recID, upsert.Kind, err)
	}
}

func eventTimestamp(raw int64, seenAt time.Time, clock *captionClock, startedAt time.Time) (float64, time.Time) {
	seenUTC := seenAt.UTC()
	if raw > epochMsThreshold {
		wall := time.UnixMilli(raw).UTC()
		if clock != nil {
			at, _ := clock.CaptionSpan(raw, raw, seenUTC)
			return at, wall
		}
		return max(0, roundMillis(wall.Sub(startedAt).Seconds())), wall
	}
	if raw >= epochSecThreshold {
		ms := raw * 1000
		wall := time.UnixMilli(ms).UTC()
		if clock != nil {
			at, _ := clock.CaptionSpan(ms, ms, seenUTC)
			return at, wall
		}
		return max(0, roundMillis(wall.Sub(startedAt).Seconds())), wall
	}
	if raw > 0 {
		var at float64
		if clock != nil {
			at, _ = clock.CaptionSpan(raw, raw, seenUTC)
		} else {
			at = roundMillis(float64(raw) / 1000.0)
		}
		if !startedAt.IsZero() {
			return at, startedAt.Add(time.Duration(at * float64(time.Second))).UTC()
		}
		return at, seenUTC
	}
	if !startedAt.IsZero() {
		return max(0, roundMillis(seenUTC.Sub(startedAt).Seconds())), seenUTC
	}
	return 0, seenUTC
}

func validateImageBytes(data []byte) (mime string, width, height int, err error) {
	if len(data) == 0 {
		return "", 0, 0, errors.New("downloaded chat image is empty")
	}
	if len(data) > recordingwire.MaxArtifactImageBytes {
		return "", 0, 0, errors.New("chat image exceeds 1 MiB limit")
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 {
		return "", 0, 0, errors.New("chat image could not be decoded")
	}
	mime = "image/" + format
	if mime != recordingwire.PhotoJPEG && mime != recordingwire.PhotoPNG {
		return "", 0, 0, fmt.Errorf("chat image format %s is not supported", format)
	}
	if max(cfg.Width, cfg.Height) > recordingwire.MaxArtifactImageSide {
		return "", 0, 0, fmt.Errorf("chat image exceeds %d pixels", recordingwire.MaxArtifactImageSide)
	}
	if _, _, err := image.Decode(bytes.NewReader(data)); err != nil {
		return "", 0, 0, errors.New("chat image is truncated or corrupt")
	}
	return mime, cfg.Width, cfg.Height, nil
}

func classifyChatError(kind string, err error) string {
	if err == nil {
		return ""
	}
	if errors.Is(err, botcard.ErrTooLarge) {
		return "file exceeds size limit"
	}
	code := botcard.ErrorCode(err)
	switch code {
	case 99991672:
		if kind == "im" {
			return "missing Feishu app permission (im:resource)"
		}
		return "missing Feishu app permission"
	case 99991663, 99991664, 99991668, 99991671, 1770032, 131006, 1254302, 230002, 403:
		if kind == "im" {
			return "bot does not have permission to download this chat image"
		}
		return "bot does not have access to this document"
	case 1770002, 131005, 1254040, 230011, 404:
		if kind == "im" {
			return "meeting chat image is not downloadable via IM resource API"
		}
		return "document not found or inaccessible"
	default:
		if code > 0 {
			return fmt.Sprintf("could not read content (Feishu API code %d)", code)
		}
		return "could not read content (request failed)"
	}
}

func canonicalURL(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return ""
	}
	u.Scheme = strings.ToLower(u.Scheme)
	u.Host = strings.ToLower(u.Host)
	u.Fragment = ""
	u.Path = strings.TrimRight(u.Path, "/")
	return u.String()
}

func shortHash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:8])
}

func shareArtifactID(shareID, rawURL string) recordingwire.ArtifactID {
	if shareID != "" {
		return recordingwire.ArtifactID("share:" + shareID)
	}
	return urlArtifactID(rawURL)
}

func urlArtifactID(rawURL string) recordingwire.ArtifactID {
	cu := canonicalURL(rawURL)
	if cu == "" {
		cu = strings.TrimSpace(rawURL)
	}
	return recordingwire.ArtifactID("url:" + shortHash(cu))
}

func chatResourceArtifactID(prefix, msgID, key string) recordingwire.ArtifactID {
	if msgID != "" {
		return recordingwire.ArtifactID(prefix + ":" + msgID + ":" + key)
	}
	return recordingwire.ArtifactID(prefix + ":" + key)
}

func linkFallbackTitle(rawURL string) string {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Host == "" {
		return strings.TrimSpace(rawURL)
	}
	p := strings.Trim(u.Path, "/")
	if p == "" {
		return u.Host
	}
	if len(p) > 48 {
		p = p[:48] + "…"
	}
	return u.Host + "/" + p
}

func chatCaptionExcludingBareLink(text, link string) string {
	t := strings.TrimSpace(text)
	if t == "" || t == strings.TrimSpace(link) {
		return ""
	}
	return t
}

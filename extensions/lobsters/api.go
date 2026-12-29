package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	siteBase               = "https://lobste.rs"
	maxResponseBytes       = 4 << 20
	maxArgsBytes           = 64 << 10
	maxConnectorParamBytes = maxArgsBytes + 16<<10
	maxToolOutputRunes     = 90000
)

var (
	errUnavailable = errors.New("Lobsters could not be reached; try again later")
	errNotFound    = errors.New("Lobsters could not find that story")
	errInvalid     = errors.New("invalid argument")
)

type client struct {
	base  string
	http  *http.Client
	mu    sync.Mutex
	cache map[string]cached
}

type cached struct {
	data []byte
	at   time.Time
}

func newClient(base string) *client {
	return &client{base: strings.TrimRight(base, "/"), http: &http.Client{
		Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}, cache: map[string]cached{}}
}

func isContextCanceled(ctx context.Context, err error) bool {
	if errors.Is(err, context.Canceled) {
		return true
	}
	return ctx != nil && errors.Is(ctx.Err(), context.Canceled)
}

func isContextDeadlineExceeded(ctx context.Context, err error) bool {
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	return ctx != nil && errors.Is(ctx.Err(), context.DeadlineExceeded)
}

func (c *client) get(ctx context.Context, path string, fresh time.Duration) ([]byte, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if isContextCanceled(ctx, nil) {
		return nil, context.Canceled
	}
	if isContextDeadlineExceeded(ctx, nil) {
		return nil, fmt.Errorf("%w: %w", errUnavailable, context.DeadlineExceeded)
	}
	c.mu.Lock()
	old, ok := c.cache[path]
	c.mu.Unlock()
	if ok && fresh > 0 && time.Since(old.at) < fresh {
		return old.data, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+path, nil)
	if err != nil {
		return nil, fmt.Errorf("%w: %s", errUnavailable, redactNetworkError(err.Error()))
	}
	req.Header.Set("Accept", "application/json")
	res, err := c.http.Do(req)
	if err != nil {
		if isContextCanceled(ctx, err) {
			return nil, context.Canceled
		}
		if isContextDeadlineExceeded(ctx, err) {
			if ok {
				return old.data, fmt.Errorf("cached Lobsters data is stale: %w: %w", errUnavailable, context.DeadlineExceeded)
			}
			return nil, fmt.Errorf("%w: %w", errUnavailable, context.DeadlineExceeded)
		}
		if ok {
			return old.data, fmt.Errorf("cached Lobsters data is stale: %w", errUnavailable)
		}
		return nil, fmt.Errorf("%w: %s", errUnavailable, redactNetworkError(err.Error()))
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, maxResponseBytes+1))
	if err != nil {
		if isContextCanceled(ctx, err) {
			return nil, context.Canceled
		}
		if isContextDeadlineExceeded(ctx, err) {
			if ok {
				return old.data, fmt.Errorf("cached Lobsters data is stale: %w: %w", errUnavailable, context.DeadlineExceeded)
			}
			return nil, fmt.Errorf("%w: %w", errUnavailable, context.DeadlineExceeded)
		}
		if ok {
			return old.data, fmt.Errorf("cached Lobsters data is stale: %w", errUnavailable)
		}
		return nil, errUnavailable
	}
	if len(data) > maxResponseBytes {
		return nil, errors.New("Lobsters returned an oversized response")
	}
	if res.StatusCode == http.StatusNotFound {
		return nil, errNotFound
	}
	if res.StatusCode != http.StatusOK {
		if ok {
			return old.data, fmt.Errorf("cached Lobsters data is stale: HTTP %d", res.StatusCode)
		}
		return nil, fmt.Errorf("Lobsters returned HTTP %d", res.StatusCode)
	}
	if !json.Valid(data) {
		return nil, errors.New("Lobsters returned invalid JSON")
	}
	c.mu.Lock()
	c.cache[path] = cached{data: data, at: time.Now()}
	if len(c.cache) > 64 {
		var oldest string
		var at time.Time
		for path, entry := range c.cache {
			if oldest == "" || entry.at.Before(at) {
				oldest, at = path, entry.at
			}
		}
		delete(c.cache, oldest)
	}
	c.mu.Unlock()
	return data, nil
}

func (c *client) stories(ctx context.Context, newest bool) ([]story, error) {
	path := "/hottest.json"
	if newest {
		path = "/newest.json"
	}
	data, err := c.get(ctx, path, 2*time.Minute)
	if err != nil {
		return nil, err
	}
	var out []story
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, errors.New("Lobsters returned an unexpected story list")
	}
	return out, nil
}

func (c *client) story(ctx context.Context, id string) (story, error) {
	if err := validID(id); err != nil {
		return story{}, err
	}
	data, err := c.get(ctx, "/s/"+id+".json", 5*time.Minute)
	if err != nil {
		return story{}, err
	}
	var out story
	if err := json.Unmarshal(data, &out); err != nil {
		return story{}, errors.New("Lobsters returned an unexpected story")
	}
	return out, nil
}

func validID(id string) error {
	if len(id) == 0 || len(id) > 32 {
		return fmt.Errorf("%w: invalid Lobsters story ID", errInvalid)
	}
	for i := range len(id) {
		c := id[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-') {
			return fmt.Errorf("%w: invalid Lobsters story ID", errInvalid)
		}
	}
	return nil
}

func clipText(text string, limit int) string {
	if limit <= 0 {
		return ""
	}
	r := []rune(text)
	if len(r) > limit {
		return string(r[:limit-1]) + "…"
	}
	return text
}

func decodeSingleObject(raw json.RawMessage, maxBytes int, out any, disallowUnknown bool) error {
	if len(raw) > maxBytes {
		return fmt.Errorf("%w: payload too large", errInvalid)
	}
	trimmed := bytes.TrimSpace(raw)
	if !utf8.Valid(trimmed) {
		return fmt.Errorf("%w: invalid UTF-8", errInvalid)
	}
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		trimmed = []byte(`{}`)
	}
	if trimmed[0] != '{' {
		return fmt.Errorf("%w: JSON object required", errInvalid)
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	if disallowUnknown {
		dec.DisallowUnknownFields()
	}
	if err := dec.Decode(out); err != nil {
		return fmt.Errorf("%w: %w", errInvalid, err)
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return fmt.Errorf("%w: trailing JSON value", errInvalid)
	}
	return nil
}

func asciiLowerByte(b byte) byte {
	if b >= 'A' && b <= 'Z' {
		return b + ('a' - 'A')
	}
	return b
}

func isASCIIWordByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_' || b == '-'
}

func hasASCIIFoldPrefixAt(s string, pos int, lowerPrefix string) bool {
	if pos < 0 || pos+len(lowerPrefix) > len(s) {
		return false
	}
	for i := range len(lowerPrefix) {
		if asciiLowerByte(s[pos+i]) != lowerPrefix[i] {
			return false
		}
	}
	return true
}

func isURLAuthorityTerminator(b byte) bool {
	switch b {
	case '/', '?', '#', ' ', '\t', '\r', '\n', '"', '\'', ')', '>', ']', ',', ';':
		return true
	default:
		return false
	}
}

func redactURLUserinfo(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	i := 0
	for i < len(s) {
		rel := strings.Index(s[i:], "://")
		if rel < 0 {
			b.WriteString(s[i:])
			break
		}
		authStart := i + rel + 3
		authEnd := authStart
		for authEnd < len(s) && !isURLAuthorityTerminator(s[authEnd]) {
			authEnd++
		}
		authority := s[authStart:authEnd]
		if at := strings.LastIndexByte(authority, '@'); at >= 0 {
			b.WriteString(s[i:authStart])
			b.WriteString("[REDACTED]")
			b.WriteString(authority[at:])
			i = authEnd
			continue
		}
		b.WriteString(s[i:authEnd])
		i = authEnd
	}
	return b.String()
}

func skipHeaderValueEnd(s string, start int) int {
	for j := start; j < len(s); j++ {
		switch s[j] {
		case '\r', '\n', '"', '\'', ',', ';', ')':
			return j
		}
	}
	return len(s)
}

// redactNetworkError strips URL userinfo and Authorization/Proxy-Authorization
// header values from transport errors using byte-wise ASCII folding.
func redactNetworkError(message string) string {
	message = redactURLUserinfo(message)
	headers := []string{"proxy-authorization:", "authorization:"}
	var b strings.Builder
	b.Grow(len(message))
	for i := 0; i < len(message); {
		wordBoundary := i == 0 || !isASCIIWordByte(message[i-1])
		matched := false
		if wordBoundary {
			for _, prefix := range headers {
				if hasASCIIFoldPrefixAt(message, i, prefix) {
					b.WriteString(message[i : i+len(prefix)])
					b.WriteString(" [REDACTED]")
					i = skipHeaderValueEnd(message, i+len(prefix))
					matched = true
					break
				}
			}
		}
		if !matched {
			b.WriteByte(message[i])
			i++
		}
	}
	return b.String()
}

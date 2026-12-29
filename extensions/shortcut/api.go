package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
)

var (
	errToken       = errors.New("Shortcut rejected the API token; replace it in extension settings")
	errUnavailable = errors.New("Shortcut could not be reached; try again later")
	errNotFound    = errors.New("Shortcut could not find that story or workflow")
	errRateLimited = errors.New("Shortcut rate limit reached; try again later")
)

type client struct {
	base, token string
	http        *http.Client
}

func newClient(base, token string) *client {
	return &client{base: strings.TrimRight(base, "/"), token: strings.TrimSpace(token), http: &http.Client{
		Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

func validToken(token string) bool {
	if token == "" || !utf8.ValidString(token) {
		return false
	}
	for _, r := range token {
		if unicode.IsControl(r) || isBiDiControl(r) {
			return false
		}
	}
	return true
}

func validOwnerID(ownerID string) bool {
	if len(ownerID) == 0 || len(ownerID) > 80 || strings.TrimSpace(ownerID) != ownerID || !utf8.ValidString(ownerID) {
		return false
	}
	for _, r := range ownerID {
		if unicode.IsControl(r) || isBiDiControl(r) {
			return false
		}
	}
	return true
}

func (c *client) configError() error {
	if c == nil || c.token == "" {
		return errors.New("Shortcut API token is not configured")
	}
	if !validToken(c.token) {
		return errToken
	}
	return nil
}

func (c *client) do(ctx context.Context, method, path string, query url.Values, in, out any) error {
	if err := c.configError(); err != nil {
		return err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return sanitizeTransportError(ctx, err, c.token)
	}
	var body io.Reader
	if in != nil {
		data, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return errUnavailable
	}
	req.Header.Set("Shortcut-Token", c.token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if query != nil {
		req.URL.RawQuery = query.Encode()
	}
	res, err := c.http.Do(req)
	if err != nil {
		return sanitizeTransportError(ctx, err, c.token)
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, 4<<20+1))
	if err != nil {
		return sanitizeTransportError(ctx, err, c.token)
	}
	if len(data) > 4<<20 {
		return errors.New("Shortcut returned an oversized response")
	}
	switch res.StatusCode {
	case http.StatusOK, http.StatusCreated:
		if out == nil || len(data) == 0 {
			return nil
		}
		if err := json.Unmarshal(data, out); err != nil {
			return errors.New("Shortcut returned invalid JSON")
		}
		return nil
	case http.StatusNoContent:
		return nil
	case http.StatusUnauthorized, http.StatusForbidden:
		return errToken
	case http.StatusNotFound:
		return errNotFound
	case http.StatusTooManyRequests:
		return errRateLimited
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		return errors.New("Shortcut rejected the operation; check the fields and permissions")
	default:
		return fmt.Errorf("Shortcut returned HTTP %d", res.StatusCode)
	}
}

func validMention(value string) error {
	if len(value) == 0 || len(value) > 80 || !utf8.ValidString(value) {
		return errors.New("current member mention name is invalid")
	}
	for _, r := range value {
		if !(unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-' || r == '.') {
			return errors.New("current member mention name is invalid")
		}
	}
	return nil
}

func validNext(value string) error {
	if value == "" {
		return nil
	}
	_, err := nextToken(value)
	return err
}

// nextToken reads the page token out of the `next` value of a search response. The API describes that value as the URL
// path and query string of the next page, so the token is its `next` parameter. Only the token is sent back, with the
// extension's own query.
func validNextToken(token string) error {
	if token == "" || strings.TrimSpace(token) != token || !utf8.ValidString(token) {
		return errors.New("invalid Shortcut next-page link")
	}
	for _, r := range token {
		if unicode.IsControl(r) || isBiDiControl(r) {
			return errors.New("invalid Shortcut next-page link")
		}
	}
	return nil
}

func nextToken(value string) (string, error) {
	if len(value) > 2048 || !utf8.ValidString(value) {
		return "", errors.New("invalid Shortcut next-page link")
	}
	for _, r := range value {
		if unicode.IsControl(r) || isBiDiControl(r) {
			return "", errors.New("invalid Shortcut next-page link")
		}
	}
	u, err := url.Parse(value)
	if err != nil || u.Scheme != "" || u.Host != "" || u.User != nil || u.Opaque != "" || u.Fragment != "" || !strings.HasPrefix(u.Path, "/") || strings.Contains(u.Path, "..") || !strings.HasSuffix(u.Path, "/search/stories") {
		return "", errors.New("invalid Shortcut next-page link")
	}
	query, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return "", errors.New("invalid Shortcut next-page link")
	}
	vals := query["next"]
	if len(vals) != 1 {
		return "", errors.New("invalid Shortcut next-page link")
	}
	token := vals[0]
	if err := validNextToken(token); err != nil {
		return "", err
	}
	return token, nil
}

func (c *client) member(ctx context.Context) (member, error) {
	var out member
	err := c.do(ctx, http.MethodGet, "/member", nil, nil, &out)
	return out, err
}

func (c *client) stories(ctx context.Context, mention, next string) (storyPage, error) {
	if err := validMention(mention); err != nil {
		return storyPage{}, err
	}
	if err := validNext(next); err != nil {
		return storyPage{}, err
	}
	q := url.Values{"query": {"owner:" + mention + " is:story !is:done"}, "page_size": {"50"}, "detail": {"slim"}, "entity_types": {"story"}}
	if next != "" {
		token, err := nextToken(next)
		if err != nil {
			return storyPage{}, err
		}
		q.Set("next", token)
	}
	var out storyPage
	err := c.do(ctx, http.MethodGet, "/search/stories", q, nil, &out)
	return out, err
}

func storyPath(id int64) string { return "/stories/" + strconv.FormatInt(id, 10) }

func (c *client) story(ctx context.Context, id int64) (story, error) {
	var out story
	if id <= 0 {
		return out, errors.New("story ID must be positive")
	}
	err := c.do(ctx, http.MethodGet, storyPath(id), nil, nil, &out)
	return out, err
}

func (c *client) workflows(ctx context.Context) ([]workflow, error) {
	var out []workflow
	err := c.do(ctx, http.MethodGet, "/workflows", nil, nil, &out)
	return out, err
}

func (c *client) createStory(ctx context.Context, name, description, storyType, deadline string, stateID int64, ownerID string) (story, error) {
	if stateID <= 0 || !validOwnerID(ownerID) {
		return story{}, errors.New("invalid workflow state or owner ID")
	}
	body := map[string]any{"name": name, "workflow_state_id": stateID, "owner_ids": []string{ownerID}}
	if description != "" {
		body["description"] = description
	}
	if storyType != "" {
		body["story_type"] = storyType
	}
	if deadline != "" {
		body["deadline"] = deadline
	}
	var out story
	err := c.do(ctx, http.MethodPost, "/stories", nil, body, &out)
	return out, err
}

func (c *client) updateStoryState(ctx context.Context, id, stateID int64) (story, error) {
	var out story
	if id <= 0 || stateID <= 0 {
		return out, errors.New("story and workflow state IDs must be positive")
	}
	err := c.do(ctx, http.MethodPut, storyPath(id), nil, map[string]any{"workflow_state_id": stateID}, &out)
	return out, err
}

func safeStoryLink(raw string) string {
	if raw == "" || !utf8.ValidString(raw) || utf8.RuneCountInString(raw) > wire.StringMost {
		return ""
	}
	for _, r := range raw {
		if unicode.IsControl(r) || unicode.IsSpace(r) || isBiDiControl(r) {
			return ""
		}
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Opaque != "" || u.Host != "app.shortcut.com" || u.User != nil {
		return ""
	}
	out := u.String()
	if !strings.HasPrefix(out, "https://app.shortcut.com") || utf8.RuneCountInString(out) > wire.StringMost {
		return ""
	}
	return out
}

func clipText(text string, limit int) string {
	if limit <= 0 {
		return ""
	}
	r := []rune(text)
	if len(r) > limit {
		return string(r[:max(0, limit-1)]) + "…"
	}
	return text
}

// safeRedactedStoryLink drops a story link that would render credentials or
// any other secret after redaction.
func safeRedactedStoryLink(raw, token string) string {
	link := safeStoryLink(raw)
	if link == "" {
		return ""
	}
	if redactSecrets(link, token) != link {
		return ""
	}
	return link
}

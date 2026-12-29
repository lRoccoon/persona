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

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const maxResponseBytes = 4 << 20

var (
	errToken       = errors.New("Gitea rejected the personal access token; replace it in extension settings")
	errUnavailable = errors.New("Gitea could not be reached; try again later")
	errNotFound    = errors.New("Gitea could not find that pull request or repository")
	errRateLimited = errors.New("Gitea rate limit reached; try again later")
)

type client struct {
	base, token string
	http        *http.Client
}

type commentRequest struct {
	Body string `json:"body"`
}

type approveReviewRequest struct {
	Event string `json:"event"`
}

func newClient(base, token string) *client {
	return &client{
		base:  strings.TrimRight(strings.TrimSpace(base), "/"),
		token: strings.TrimSpace(token),
		http:  ext.NewSafeHTTPClient(20 * time.Second),
	}
}

func validToken(token string) bool {
	if token == "" || !utf8.ValidString(token) {
		return false
	}
	for _, r := range token {
		if unicode.IsControl(r) || unicode.IsSpace(r) || isBiDiControl(r) || isLineBreakControl(r) {
			return false
		}
	}
	return true
}

func (c *client) validateConfig() error {
	if c == nil || c.base == "" || c.token == "" {
		return errors.New("Gitea personal access token is not configured")
	}
	if _, err := instanceURL(c.base); err != nil {
		return err
	}
	if !validToken(c.token) {
		return errToken
	}
	return nil
}

func (c *client) do(ctx context.Context, method, path string, query url.Values, in, out any) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := c.validateConfig(); err != nil {
		return err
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
		return sanitizeTransportError(ctx, err, c.token)
	}
	req.Header.Set("Authorization", "token "+c.token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if query != nil {
		req.URL.RawQuery = query.Encode()
	}
	httpClient := c.http
	if httpClient == nil {
		httpClient = ext.NewSafeHTTPClient(20 * time.Second)
	}
	res, err := httpClient.Do(req)
	if err != nil {
		if res != nil && res.Body != nil {
			_ = res.Body.Close()
		}
		return sanitizeTransportError(ctx, err, c.token)
	}
	defer res.Body.Close()
	data, err := ext.ReadBounded(res.Body, maxResponseBytes)
	if errors.Is(err, ext.ErrResponseTooLarge) {
		return errors.New("Gitea returned an oversized response")
	}
	if err != nil {
		return sanitizeTransportError(ctx, err, c.token)
	}
	switch res.StatusCode {
	case http.StatusOK, http.StatusCreated:
		if out == nil {
			return nil
		}
		if len(bytes.TrimSpace(data)) == 0 {
			return errors.New("Gitea returned an empty JSON response")
		}
		if err := json.Unmarshal(data, out); err != nil {
			return errors.New("Gitea returned invalid JSON")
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
		return errors.New("Gitea rejected the operation; check the fields and permissions")
	default:
		return fmt.Errorf("Gitea returned HTTP %d", res.StatusCode)
	}
}

func validRepo(owner, repo string) error {
	for _, value := range []string{owner, repo} {
		if len(value) == 0 || len(value) > 128 || !utf8.ValidString(value) || value == "." || value == ".." {
			return errors.New("owner and repository must be single path segments")
		}
		if strings.ContainsAny(value, "/\\?#%") {
			return errors.New("owner and repository must be single path segments")
		}
		for _, r := range value {
			if unicode.IsSpace(r) || unicode.IsControl(r) || isBiDiControl(r) || isLineBreakControl(r) {
				return errors.New("owner and repository must be single path segments")
			}
		}
	}
	return nil
}

func repoPath(owner, repo string) string {
	return "/api/v1/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(repo)
}

func (c *client) repository(ctx context.Context, owner, repo string) (repositoryInfo, error) {
	var out repositoryInfo
	err := c.do(ctx, http.MethodGet, repoPath(owner, repo), nil, nil, &out)
	return out, err
}

func (c *client) issue(ctx context.Context, owner, repo string, number int64) (issue, error) {
	var out issue
	err := c.do(ctx, http.MethodGet, repoPath(owner, repo)+"/issues/"+strconv.FormatInt(number, 10), nil, nil, &out)
	return out, err
}

func (c *client) pullRequests(ctx context.Context, owner, repo string, page int) ([]pullRequest, error) {
	if err := validRepo(owner, repo); err != nil {
		return nil, err
	}
	if page < 1 {
		return nil, errors.New("page must be positive")
	}
	q := url.Values{"state": {"open"}, "page": {strconv.Itoa(page)}, "limit": {"50"}}
	var out []pullRequest
	err := c.do(ctx, http.MethodGet, repoPath(owner, repo)+"/pulls", q, nil, &out)
	return out, err
}

func (c *client) pullRequest(ctx context.Context, owner, repo string, id int64) (pullRequest, error) {
	var out pullRequest
	if id <= 0 {
		return out, errors.New("pull request number must be positive")
	}
	if err := validRepo(owner, repo); err != nil {
		return out, err
	}
	err := c.do(ctx, http.MethodGet, repoPath(owner, repo)+"/pulls/"+strconv.FormatInt(id, 10), nil, nil, &out)
	return out, err
}

func (c *client) comments(ctx context.Context, owner, repo string, id int64) ([]comment, error) {
	if id <= 0 {
		return nil, errors.New("pull request number must be positive")
	}
	if err := validRepo(owner, repo); err != nil {
		return nil, err
	}
	var out []comment
	err := c.do(ctx, http.MethodGet, repoPath(owner, repo)+"/issues/"+strconv.FormatInt(id, 10)+"/comments", nil, nil, &out)
	return out, err
}

func (c *client) comment(ctx context.Context, owner, repo string, id int64, body string) (comment, error) {
	if id <= 0 {
		return comment{}, errors.New("pull request number must be positive")
	}
	if err := validRepo(owner, repo); err != nil {
		return comment{}, err
	}
	if err := validComment(body); err != nil {
		return comment{}, err
	}
	var out comment
	err := c.do(ctx, http.MethodPost, repoPath(owner, repo)+"/issues/"+strconv.FormatInt(id, 10)+"/comments", nil, commentRequest{Body: body}, &out)
	return out, err
}

func (c *client) approve(ctx context.Context, owner, repo string, id int64) error {
	if id <= 0 {
		return errors.New("pull request number must be positive")
	}
	if err := validRepo(owner, repo); err != nil {
		return err
	}
	return c.do(ctx, http.MethodPost, repoPath(owner, repo)+"/pulls/"+strconv.FormatInt(id, 10)+"/reviews", nil, approveReviewRequest{Event: "APPROVED"}, nil)
}

func validPort(u *url.URL) bool {
	if strings.HasSuffix(u.Host, ":") {
		return false
	}
	port := u.Port()
	if port == "" {
		return true
	}
	for i := 0; i < len(port); i++ {
		if port[i] < '0' || port[i] > '9' {
			return false
		}
	}
	n, err := strconv.Atoi(port)
	return err == nil && n >= 1 && n <= 65535
}

func safePRLink(raw string) string {
	if raw == "" || len(raw) > wire.StringMost || !utf8.ValidString(raw) || strings.TrimSpace(raw) != raw {
		return ""
	}
	for _, r := range raw {
		if unicode.IsControl(r) || unicode.IsSpace(r) || isBiDiControl(r) || isLineBreakControl(r) {
			return ""
		}
	}
	u, err := url.Parse(raw)
	if err != nil || u.Opaque != "" || !strings.EqualFold(u.Scheme, "https") || u.Hostname() == "" || u.User != nil || !validPort(u) {
		return ""
	}
	u.Scheme = "https"
	normalized := u.String()
	if len(normalized) > wire.StringMost || wire.CheckHTTPS(normalized, "link") != nil {
		return ""
	}
	return normalized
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

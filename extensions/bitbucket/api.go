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
)

const maxResponseBytes = 4 << 20

var (
	errNotConfigured = errors.New("Bitbucket personal access token is not configured")
	errToken         = errors.New("Bitbucket rejected the personal access token; replace it in extension settings")
	errUnavailable   = errors.New("Bitbucket could not be reached; try again later")
	errNotFound      = errors.New("Bitbucket could not find that pull request")
	errRateLimited   = errors.New("Bitbucket rate limit reached; try again later")
	errRejected      = errors.New("Bitbucket rejected the review operation")
)

type client struct {
	base, token string
	http        *http.Client
}

func newClient(base, token string) *client {
	return &client{
		base:  strings.TrimRight(base, "/"),
		token: strings.TrimSpace(token),
		http:  ext.NewSafeHTTPClient(20 * time.Second),
	}
}

func (c *client) configured() bool {
	return c != nil && c.base != "" && c.token != ""
}

func validToken(token string) bool {
	if token == "" || !utf8.ValidString(token) {
		return false
	}
	for _, r := range token {
		if unicode.IsControl(r) || unicode.IsSpace(r) || isBiDiControl(r) {
			return false
		}
	}
	return true
}

// isDefiniteRejection reports errors for which Bitbucket certainly did not apply the write.
func isDefiniteRejection(err error) bool {
	return errors.Is(err, errNotConfigured) ||
		errors.Is(err, errToken) ||
		errors.Is(err, errNotFound) ||
		errors.Is(err, errRateLimited) ||
		errors.Is(err, errRejected)
}

func (c *client) do(ctx context.Context, method, path string, query url.Values, in, out any) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if !c.configured() {
		return errNotConfigured
	}
	if !validToken(c.token) {
		return errToken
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
		return sanitizeTransportError(ctx, err, c.token)
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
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
		return sanitizeTransportError(ctx, err, c.token)
	}
	defer res.Body.Close()
	data, err := ext.ReadBounded(res.Body, maxResponseBytes)
	if errors.Is(err, ext.ErrResponseTooLarge) {
		return errors.New("Bitbucket returned an oversized response")
	}
	if err != nil {
		return sanitizeTransportError(ctx, err, c.token)
	}
	switch res.StatusCode {
	case http.StatusOK, http.StatusCreated:
		if out == nil {
			return nil
		}
		trimmed := bytes.TrimSpace(data)
		if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
			return errors.New("Bitbucket returned invalid JSON")
		}
		if err := json.Unmarshal(trimmed, out); err != nil {
			return errors.New("Bitbucket returned invalid JSON")
		}
		return nil
	case http.StatusNoContent:
		if out != nil {
			return errors.New("Bitbucket returned an empty response")
		}
		return nil
	case http.StatusUnauthorized, http.StatusForbidden:
		return errToken
	case http.StatusNotFound:
		return errNotFound
	case http.StatusTooManyRequests:
		return errRateLimited
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		return errRejected
	default:
		return fmt.Errorf("Bitbucket returned HTTP %d", res.StatusCode)
	}
}

func (c *client) pullRequests(ctx context.Context, project, repo string, start int) (prPage, error) {
	if err := validProjectRepo(project, repo); err != nil {
		return prPage{}, err
	}
	if start < 0 {
		return prPage{}, errors.New("invalid pagination start")
	}
	q := url.Values{"state": {"OPEN"}, "start": {strconv.Itoa(start)}, "limit": {"50"}, "withAttributes": {"true"}}
	var out prPage
	err := c.do(ctx, http.MethodGet, "/projects/"+url.PathEscape(project)+"/repos/"+url.PathEscape(repo)+"/pull-requests", q, nil, &out)
	return out, err
}

func (c *client) pullRequest(ctx context.Context, project, repo string, id int64) (pullRequest, error) {
	if err := validProjectRepo(project, repo); err != nil {
		return pullRequest{}, err
	}
	if id <= 0 {
		return pullRequest{}, errors.New("PR ID must be positive")
	}
	var out pullRequest
	err := c.do(ctx, http.MethodGet, "/projects/"+url.PathEscape(project)+"/repos/"+url.PathEscape(repo)+"/pull-requests/"+strconv.FormatInt(id, 10), nil, nil, &out)
	return out, err
}

func (c *client) activities(ctx context.Context, project, repo string, id int64) ([]activity, error) {
	if err := validProjectRepo(project, repo); err != nil {
		return nil, err
	}
	if id <= 0 {
		return nil, errors.New("PR ID must be positive")
	}
	var out struct {
		Values []activity `json:"values"`
	}
	err := c.do(ctx, http.MethodGet, "/projects/"+url.PathEscape(project)+"/repos/"+url.PathEscape(repo)+"/pull-requests/"+strconv.FormatInt(id, 10)+"/activities", url.Values{"limit": {"100"}}, nil, &out)
	return out.Values, err
}

func (c *client) approve(ctx context.Context, project, repo string, id int64) error {
	if err := validProjectRepo(project, repo); err != nil {
		return err
	}
	if id <= 0 {
		return errors.New("PR ID must be positive")
	}
	return c.do(ctx, http.MethodPost, "/projects/"+url.PathEscape(project)+"/repos/"+url.PathEscape(repo)+"/pull-requests/"+strconv.FormatInt(id, 10)+"/approve", nil, nil, nil)
}

func (c *client) unapprove(ctx context.Context, project, repo string, id int64) error {
	if err := validProjectRepo(project, repo); err != nil {
		return err
	}
	if id <= 0 {
		return errors.New("PR ID must be positive")
	}
	return c.do(ctx, http.MethodDelete, "/projects/"+url.PathEscape(project)+"/repos/"+url.PathEscape(repo)+"/pull-requests/"+strconv.FormatInt(id, 10)+"/approve", nil, nil, nil)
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

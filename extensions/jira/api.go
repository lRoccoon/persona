package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
)

const (
	httpTimeout      = 20 * time.Second
	maxResponseBytes = 4 << 20
)

var (
	errToken       = errors.New("Jira rejected the personal access token; replace it in extension settings")
	errUnavailable = errors.New("Jira could not be reached; try again later")
	errNotFound    = errors.New("Jira could not find that issue")
	errRateLimited = errors.New("Jira rate limit reached; try again later")
	errRedirect    = errors.New("Jira answered with a redirect, which is refused to protect the personal access token")
)

type client struct {
	base    string
	baseURL *url.URL
	token   string
	http    *http.Client
}

type projectItem struct {
	ID   string `json:"id"`
	Key  string `json:"key"`
	Name string `json:"name"`
}

type idRef struct {
	ID string `json:"id"`
}

type accountRef struct {
	AccountID string `json:"accountId"`
}

type createPayloadFields struct {
	Project     idRef       `json:"project"`
	IssueType   idRef       `json:"issuetype"`
	Summary     string      `json:"summary"`
	Description *adfDoc     `json:"description,omitempty"`
	Assignee    *accountRef `json:"assignee,omitempty"`
}

type createRequest struct {
	Fields createPayloadFields `json:"fields"`
}

type commentRequest struct {
	Body adfDoc `json:"body"`
}

func newClient(base, token string) *client {
	cleanBase := strings.TrimRight(strings.TrimSpace(base), "/")
	cleanToken := strings.TrimSpace(token)
	var parsedBase *url.URL
	if cleanBase != "" {
		if u, err := url.Parse(cleanBase); err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Hostname() != "" && u.User == nil {
			parsedBase = u
		}
	}
	c := &client{
		base:    cleanBase,
		baseURL: parsedBase,
		token:   cleanToken,
		http:    ext.NewSafeHTTPClient(httpTimeout),
	}
	return c
}

func validToken(token string) bool {
	if token == "" || !utf8.ValidString(token) {
		return false
	}
	for _, r := range token {
		// HTTP Bearer tokens must be printable non-space ASCII (no CR/LF,
		// whitespace, control characters, or BiDi overrides).
		if r < 0x21 || r > 0x7e {
			return false
		}
	}
	return true
}

func basicToken(token string) string {
	return base64.StdEncoding.EncodeToString([]byte(token + ":"))
}

func oneLine(text string) string {
	return strings.Join(strings.Fields(text), " ")
}

func (c *client) do(ctx context.Context, method, path string, query url.Values, in, out any) error {
	if c == nil || c.base == "" || c.baseURL == nil {
		return errors.New("Jira instance URL is not configured")
	}
	if c.token == "" {
		return errors.New("Jira personal access token is not configured")
	}
	if !validToken(c.token) {
		return errToken
	}
	target, err := url.Parse(c.base + path)
	if err != nil || !ext.SameOrigin(target, c.baseURL) || target.User != nil {
		return errors.New("refusing to send Jira credentials outside the configured instance")
	}
	if query != nil {
		target.RawQuery = query.Encode()
	}
	var body io.Reader
	if in != nil {
		data, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, target.String(), body)
	if err != nil {
		return errors.New("invalid Jira request")
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	httpClient := c.http
	if httpClient == nil {
		httpClient = ext.NewSafeHTTPClient(httpTimeout)
	}
	res, err := httpClient.Do(req)
	if err != nil {
		if res != nil && res.Body != nil {
			_ = res.Body.Close()
		}
		return sanitizeTransportError(ctx, err, c.token)
	}
	defer res.Body.Close()
	if res.StatusCode >= 300 && res.StatusCode < 400 {
		return errRedirect
	}
	data, err := ext.ReadBounded(res.Body, maxResponseBytes)
	if errors.Is(err, ext.ErrResponseTooLarge) {
		return errors.New("Jira returned an oversized response")
	}
	if err != nil {
		return sanitizeTransportError(ctx, err, c.token)
	}
	switch res.StatusCode {
	case http.StatusOK, http.StatusCreated:
		if out == nil || len(bytes.TrimSpace(data)) == 0 {
			return nil
		}
		if err := json.Unmarshal(data, out); err != nil {
			return errors.New("Jira returned invalid JSON")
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
		return errors.New("Jira rejected the issue fields")
	default:
		return fmt.Errorf("Jira returned HTTP %d", res.StatusCode)
	}
}

// search reads a page of the user's unresolved assigned issues: the first when token is "", else the page a previous
// answer's nextPageToken names. /search/jql ignores startAt, so the token is the only way past the first page.
func (c *client) search(ctx context.Context, token string) (searchPage, error) {
	if err := validPageToken(token); err != nil {
		return searchPage{}, err
	}
	q := url.Values{
		"jql":        {"assignee = currentUser() AND resolution = Unresolved ORDER BY updated DESC"},
		"maxResults": {"50"},
		"fields":     {"summary,status,assignee,project,priority,issuetype,updated"},
	}
	if token != "" {
		q.Set("nextPageToken", token)
	}
	var out searchPage
	err := c.do(ctx, http.MethodGet, "/search/jql", q, nil, &out)
	for i := range out.Issues {
		out.Issues[i].URL = c.browseURL(out.Issues[i].Key)
	}
	return out, err
}

// browseURL is the page of an issue on the site: the instance URL without the REST path, then /browse/<key>.
func (c *client) browseURL(key string) string {
	if c == nil || c.base == "" || validKey(key) != nil {
		return ""
	}
	return strings.TrimSuffix(c.base, "/rest/api/3") + "/browse/" + url.PathEscape(key)
}

func (c *client) issue(ctx context.Context, key string) (issue, error) {
	if err := validKey(key); err != nil {
		return issue{}, err
	}
	var out issue
	err := c.do(ctx, http.MethodGet, "/issue/"+url.PathEscape(key), url.Values{"fields": {"summary,description,status,assignee,project,priority,issuetype,updated,comment"}}, nil, &out)
	out.URL = c.browseURL(out.Key)
	return out, err
}

func (c *client) projects(ctx context.Context) ([]projectItem, error) {
	var out []projectItem
	err := c.do(ctx, http.MethodGet, "/project", nil, nil, &out)
	return out, err
}

func (c *client) issueTypes(ctx context.Context, projectID string) ([]issueType, error) {
	if err := validID(projectID, 64); err != nil {
		return nil, errors.New("invalid project ID")
	}
	var out []issueType
	err := c.do(ctx, http.MethodGet, "/issuetype", url.Values{"projectId": {projectID}}, nil, &out)
	return out, err
}

func (c *client) create(ctx context.Context, in createRequest) (issue, error) {
	var out issue
	err := c.do(ctx, http.MethodPost, "/issue", nil, in, &out)
	return out, err
}

func (c *client) comment(ctx context.Context, key, body string) error {
	if err := validKey(key); err != nil {
		return err
	}
	return c.do(ctx, http.MethodPost, "/issue/"+url.PathEscape(key)+"/comment", nil, commentRequest{Body: adfDocument(body)}, nil)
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

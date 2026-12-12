// Package gh talks to the GitHub GraphQL and REST APIs and converts responses
// into package model types.
package gh

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"time"
)

const apiBase = "https://api.github.com"

type Client struct {
	token string
	http  *http.Client
	// Login of the authenticated user, filled by Viewer().
	Login string
}

// Token finds a GitHub token: CANUTE_GITHUB_TOKEN, GITHUB_TOKEN, or `gh auth token`.
func Token() (string, error) {
	for _, v := range []string{"CANUTE_GITHUB_TOKEN", "GITHUB_TOKEN"} {
		if t := os.Getenv(v); t != "" {
			return t, nil
		}
	}
	out, err := exec.Command("gh", "auth", "token", "--hostname", "github.com").Output()
	if err != nil {
		return "", fmt.Errorf("no GITHUB_TOKEN and `gh auth token` failed: %w", err)
	}
	return strings.TrimSpace(string(out)), nil
}

func New(token string) *Client {
	return &Client{token: token, http: &http.Client{Timeout: 90 * time.Second}}
}

type gqlError struct {
	Type    string `json:"type"`
	Message string `json:"message"`
	Path    []any  `json:"path"`
}

// GraphQLErrors is returned (possibly alongside partial data) when the
// response contains errors.
type GraphQLErrors []gqlError

func (e GraphQLErrors) Error() string {
	var msgs []string
	for _, x := range e {
		msgs = append(msgs, x.Message)
	}
	return "graphql: " + strings.Join(msgs, "; ")
}

// OnlyNotFound reports whether every error is a NOT_FOUND (e.g. a deleted or
// inaccessible item in a batch).
func (e GraphQLErrors) OnlyNotFound() bool {
	for _, x := range e {
		if x.Type != "NOT_FOUND" && x.Type != "FORBIDDEN" {
			return false
		}
	}
	return true
}

// GraphQL runs a query and unmarshals .data into out. If the response has both
// data and errors, out is filled and a GraphQLErrors is returned.
func (c *Client) GraphQL(ctx context.Context, query string, vars map[string]any, out any) error {
	body, err := json.Marshal(map[string]any{"query": query, "variables": vars})
	if err != nil {
		return err
	}
	var lastErr error
	for attempt := range 3 {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Duration(attempt*attempt) * 2 * time.Second):
			}
		}
		req, err := http.NewRequestWithContext(ctx, "POST", apiBase+"/graphql", bytes.NewReader(body))
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "bearer "+c.token)
		req.Header.Set("Content-Type", "application/json")
		resp, err := c.http.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		data, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			lastErr = err
			continue
		}
		if resp.StatusCode >= 500 {
			lastErr = fmt.Errorf("graphql: http %d: %s", resp.StatusCode, truncate(string(data), 200))
			continue
		}
		if resp.StatusCode != 200 {
			return fmt.Errorf("graphql: http %d: %s", resp.StatusCode, truncate(string(data), 500))
		}
		var env struct {
			Data   json.RawMessage `json:"data"`
			Errors GraphQLErrors   `json:"errors"`
		}
		if err := json.Unmarshal(data, &env); err != nil {
			return fmt.Errorf("graphql: decoding response: %w", err)
		}
		if len(env.Data) > 0 && string(env.Data) != "null" {
			if err := json.Unmarshal(env.Data, out); err != nil {
				return fmt.Errorf("graphql: decoding data: %w", err)
			}
		}
		if len(env.Errors) > 0 {
			return env.Errors
		}
		return nil
	}
	return lastErr
}

// ErrNotModified is returned by REST calls that got a 304.
var ErrNotModified = errors.New("not modified")

// RESTResult carries response metadata for REST calls.
type RESTResult struct {
	Status       int
	LastModified string
	PollInterval string
	Link         string
	Scopes       string
}

// REST does a REST request. If out is non-nil and the response is 2xx with a
// body, it is decoded into out.
func (c *Client) REST(ctx context.Context, method, path string, hdr map[string]string, in, out any) (*RESTResult, error) {
	var rd io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return nil, err
		}
		rd = bytes.NewReader(b)
	}
	url := path
	if !strings.HasPrefix(url, "https://") {
		url = apiBase + path
	}
	req, err := http.NewRequestWithContext(ctx, method, url, rd)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "bearer "+c.token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	res := &RESTResult{
		Status:       resp.StatusCode,
		LastModified: resp.Header.Get("Last-Modified"),
		PollInterval: resp.Header.Get("X-Poll-Interval"),
		Link:         resp.Header.Get("Link"),
		Scopes:       resp.Header.Get("X-OAuth-Scopes"),
	}
	if resp.StatusCode == http.StatusNotModified {
		return res, ErrNotModified
	}
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return res, err
	}
	if resp.StatusCode/100 != 2 {
		return res, fmt.Errorf("%s %s: http %d: %s", method, path, resp.StatusCode, truncate(string(data), 300))
	}
	if out != nil && len(data) > 0 {
		if err := json.Unmarshal(data, out); err != nil {
			return res, fmt.Errorf("%s %s: decoding: %w", method, path, err)
		}
	}
	return res, nil
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

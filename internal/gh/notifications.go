package gh

import (
	"context"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"time"

	"github.com/dnr/canute/internal/model"
)

// Notification is a GitHub notification thread, reduced to what we use.
type Notification struct {
	ThreadID  string
	Reason    string
	Unread    bool
	UpdatedAt time.Time
	Repo      string
	Type      string // Issue, PullRequest, Release, Discussion, CheckSuite, ...
	Title     string
	Key       model.Key // empty if not an issue/PR
}

type rawNotification struct {
	ID         string    `json:"id"`
	Reason     string    `json:"reason"`
	Unread     bool      `json:"unread"`
	UpdatedAt  time.Time `json:"updated_at"`
	Repository struct {
		FullName string `json:"full_name"`
	} `json:"repository"`
	Subject struct {
		Title string `json:"title"`
		URL   string `json:"url"`
		Type  string `json:"type"`
	} `json:"subject"`
}

var subjectNumRE = regexp.MustCompile(`/(?:issues|pulls)/(\d+)$`)

// Notifications fetches notification threads updated since `since` (all, not
// just unread). lastModified is passed as If-Modified-Since; if nothing
// changed, ErrNotModified is returned. Returns the new Last-Modified value.
func (c *Client) Notifications(ctx context.Context, since time.Time, lastModified string) ([]Notification, string, error) {
	q := url.Values{}
	q.Set("all", "true")
	q.Set("per_page", "50")
	if !since.IsZero() {
		q.Set("since", since.UTC().Format(time.RFC3339))
	}
	path := "/notifications?" + q.Encode()
	var out []Notification
	newLM := ""
	for page := 0; page < 40 && path != ""; page++ {
		hdr := map[string]string{}
		if page == 0 && lastModified != "" {
			hdr["If-Modified-Since"] = lastModified
		}
		var raw []rawNotification
		res, err := c.REST(ctx, "GET", path, hdr, nil, &raw)
		if err != nil {
			if res != nil && (res.Status == 403 || res.Status == 401) {
				return nil, "", fmt.Errorf("%w (token scopes: %q; needs 'notifications')", err, res.Scopes)
			}
			return nil, lastModified, err
		}
		if page == 0 {
			newLM = res.LastModified
		}
		for _, r := range raw {
			n := Notification{
				ThreadID: r.ID, Reason: r.Reason, Unread: r.Unread, UpdatedAt: r.UpdatedAt,
				Repo: r.Repository.FullName, Type: r.Subject.Type, Title: r.Subject.Title,
			}
			if m := subjectNumRE.FindStringSubmatch(r.Subject.URL); m != nil {
				num, _ := strconv.Atoi(m[1])
				n.Key = model.MakeKey(n.Repo, num)
			}
			out = append(out, n)
		}
		path = nextLink(res.Link)
	}
	return out, newLM, nil
}

var nextLinkRE = regexp.MustCompile(`<([^>]+)>;\s*rel="next"`)

func nextLink(link string) string {
	if m := nextLinkRE.FindStringSubmatch(link); m != nil {
		return m[1]
	}
	return ""
}

// MarkThreadDone marks a notification thread as done (removes it from the inbox).
func (c *Client) MarkThreadDone(ctx context.Context, threadID string) error {
	_, err := c.REST(ctx, "DELETE", "/notifications/threads/"+url.PathEscape(threadID), nil, nil, nil)
	return err
}

// IgnoreThread sets the thread subscription to ignored, which mutes future
// notifications for it on GitHub.
func (c *Client) IgnoreThread(ctx context.Context, threadID string) error {
	_, err := c.REST(ctx, "PUT", "/notifications/threads/"+url.PathEscape(threadID)+"/subscription", nil,
		map[string]any{"ignored": true}, nil)
	return err
}

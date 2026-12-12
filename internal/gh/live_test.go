package gh

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/dnr/canute/internal/model"
)

// TestLiveFetch exercises the real API. Run with CANUTE_LIVE=1.
func TestLiveFetch(t *testing.T) {
	if os.Getenv("CANUTE_LIVE") == "" {
		t.Skip("set CANUTE_LIVE=1")
	}
	tok, err := Token()
	if err != nil {
		t.Fatal(err)
	}
	c := New(tok)
	ctx := context.Background()
	items, rate, err := c.FetchItems(ctx, []model.Key{"temporalio/temporal#13649", "temporalio/temporal#1", "temporalio/temporal#999999"})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("rate %+v, %d items", rate, len(items))
	for _, it := range items {
		b, _ := json.MarshalIndent(it, "", " ")
		if len(b) > 3000 {
			b = b[:3000]
		}
		t.Logf("%s", b)
	}
	ups, err := c.ListUpdated(ctx, "temporalio/temporal", model.KindPR, time.Now().Add(-24*time.Hour))
	t.Logf("updated prs: %d err %v", len(ups), err)
	s, err := c.Search(ctx, "org:temporalio involves:dnr updated:>=2026-12-01")
	t.Logf("search: %d err %v", len(s), err)
	_, _, err = c.Notifications(ctx, time.Now().Add(-time.Hour), "")
	t.Logf("notif err: %v", err)
}

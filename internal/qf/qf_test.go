package qf

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dnr/canute/internal/model"
)

func TestLines(t *testing.T) {
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "a"), 0o755)
	os.WriteFile(filepath.Join(root, "a/b.go"), []byte("package a\n\nfunc f() {\n\t// ╓────── @alice ─ at 2026-12-01 10:00 ─ prrc xyz1\n\t// ║ hi\n}\n"), 0o644)
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	it := &model.Item{Threads: []model.Thread{
		{ID: "t1", Path: "a/b.go", Line: 3, Comments: []model.Comment{{ID: "PRRC_xyz1", At: t0, Actor: model.Actor{Login: "alice"}, Body: "hi\nthere"}}},
		{ID: "t2", Path: "a/c.go", Line: 7, Comments: []model.Comment{{ID: "PRRC_zzz", At: t0.Add(time.Hour), Actor: model.Actor{Login: "bob"}, Body: "later"}}},
		{ID: "t3", Path: "a/d.go", Line: 1, Resolved: true, Comments: []model.Comment{{ID: "PRRC_r", At: t0, Actor: model.Actor{Login: "bob"}}}},
	}}
	got := strings.Join(Lines(it, root, nil, Options{}), "\n")
	want := "a/c.go:7: bob: later\na/b.go:4: alice: hi there"
	if got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

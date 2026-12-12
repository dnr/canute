# canute

Personal GitHub notification/triage TUI for work (temporalio org). Go.
The user is hands-off on this project ("vibey"): make changes, test them, and
summarize; don't ask about routine choices.

## Layout

- `main.go`, `cmd_*.go`: cobra commands (`canute` = TUI, `sync`, `ls`, `show`,
  `mark`, `familiarity`, hidden `snapshot`).
- `internal/model`: normalized Item/Event/Thread types (stored as JSON).
- `internal/gh`: GitHub GraphQL (batched `issueOrPullRequest` hydration with
  aliases, `ListUpdated`, `Search`, org members) and REST notifications.
- `internal/store`: SQLite (modernc, pure Go). Items are JSON blobs; plus
  sources, notifs, user_state (seen/done/mute/snooze), people, kv, fam
  (familiarity), actions (log of user actions, for future learning).
- `internal/syncer`: one sync pass = poll configured repos (updatedAt cursor),
  searches (`involves:@me` etc.), notifications, then hydrate changed items in
  batches of 8. Your open PRs are always refreshed (CI/mergeability don't bump
  updatedAt).
- `internal/triage`: buckets + action reasons (`triage.go`) and expr-based
  scoring rules (`score.go`). **Reference doc: `docs/scoring.md`; keep it in
  sync when changing `Env` or bucket logic.**
- `internal/people`: login → name, insider/outsider/bot classification.
- `internal/render`: plain-text rendering shared by CLI and TUI.
- `internal/tui`: bubbletea v1 TUI. `launch.go` has tlane/craft integration.
- `internal/app`: wiring used by frontends.

## Config and state

- Config: `~/.config/canute/config.toml` (repos, teams, rules). Name aliases:
  `~/.config/canute/people.toml` (written by the TUI `A` key; overrides [people]).
- DB: `~/.local/state/canute/canute.db`. Quickfix files: `~/.local/state/canute/qf/`.
- Token: `gh auth token` (classic `repo` scope covers notifications).

## Testing

- `go test ./...` (triage has table-ish unit tests with synthetic items).
- `CANUTE_LIVE=1 go test ./internal/gh -run Live -v` hits the real API.
- `canute snapshot --width 160 --height 50 --keys "j j enter"` renders the
  TUI headlessly against the real DB (read-only: no state changes, no exec).
  Add `--color` for ANSI. Strip ANSI with `sed 's/\x1b\[[0-9;]*m//g'`.
- `python3 -I tools/ptydrive.py OUT 'CANUTE_NOSYNC=1 canute' '1:j' '0.5:\r' '1:q'`
  runs the real TUI in a pty (150x40) with timed keystrokes and saves the raw
  output; it answers xterm's background-color/cursor queries (without that,
  bubbletea stalls 5s at startup).
- `canute ls [-a] [-w] [-b bucket,...]` and `canute show N` for checking
  triage on real data.
- GraphQL budget: 5000 points/hr. A 21-day backfill of temporalio/temporal
  is ~1400 items and ~1000 points; an incremental sync is typically < 20.

## User environment

notion WM, xterm, vim 9.2, no tmux. Lanes are tlane workspaces under `~`
(`~/<lane>/temporal`), jj colocated. Review lanes: `rev` (plus `rev2`,
`rev3` if created). craft (`~/t/craft`) does `craft get N` + `vim +Ctool`.
Don't inject commands into other terminals; for own-PR work canute shows
commands to copy.

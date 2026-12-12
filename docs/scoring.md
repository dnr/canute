# canute scoring reference

This is the reference for canute's triage model and its scoring rule language.
It's written for whoever (human or agent) is editing
`~/.config/canute/config.toml`. Keep it in sync with
`internal/triage/score.go` (the `Env` type) and `internal/triage/triage.go`.

## Two layers: buckets, then score

Every tracked issue/PR is assessed into exactly one **bucket**, in this
priority order:

| bucket     | meaning |
|------------|---------|
| `action`   | The ball is in your court (see "Action reasons"). Not affected by score. |
| `mine`     | You authored it, it's open, and nothing needs you right now. |
| `involved` | You participated (commented/reviewed/pushed), are assigned, were directly asked for review, or GitHub says you're involved (`involves:@me` search, or a notification with reason author/comment/mention/assign/manual/state_change). Shown while open or when there's new activity. |
| `area`     | score ≥ `buckets.area` (default 50) |
| `maybe`    | score ≥ `buckets.maybe` (default 20) |
| `low`      | everything else (collapsed in the TUI) |
| `muted`    | you muted it |
| `hidden`   | marked done (until someone else is active again) or snoozed |

Buckets above `area` are *facts about you*; the score only orders/filters the
rest. Team review requests are **not** involvement (big teams like
`temporalio/server` get requested on everything); use the `TeamReview` field
in rules instead. The top-level `teams` config limits which teams count for
`TeamReview` and for team @-mentions.

### Action reasons

Computed in `triage.go`. "Your last activity" is the latest time you
commented, reviewed, replied in a thread, pushed, or opened the item.

- **mention**: someone (not a bot) @-mentioned you or one of `teams` after
  your last activity. Quoted lines and fenced code are ignored. Breaks through
  mute and snooze.
- **review request**: you're directly in the PR's requested reviewers. Breaks
  through mute.
- **thread reply**: a non-resolved review thread you commented in has a newer
  comment from someone else.
- On **your PRs**:
  - a review (approve/changes/comment) by someone else after your last activity;
  - unresolved threads you haven't commented in, newer than your last push;
  - CI failing on head; merge conflict;
  - "ready to merge": approved, CI green, mergeable, not draft.
- On **others' PRs you reviewed**: new commits/force-pushes since your last
  review, unless your last review was an approval (then it's just info).
- On **your issues / items assigned to you**: new top-level comments after
  your last activity; being assigned.
- On **closed/merged items**, only mentions count; other reasons become info.

Then: reasons older than your "done" time are dropped; if muted, only
mention/review-request reasons newer than the mute survive.

## Rules

Rules live in the config as `[[rule]]` tables. The score is the **sum** of
the scores of all rules whose `when` is true.

```toml
[[rule]]
name = "matching"                     # required, shown in explanations
note = "service/matching and client"  # optional, shown in explanations
when = 'AnyFile("service/matching/")' # optional boolean expression; omitted = always
score = '40 + 40 * FileFrac("service/matching/")'  # number, or numeric expression
```

Expressions use [expr](https://expr-lang.org/docs/language-definition)
(operators: `&&`, `||`, `!`, `==`, `in`, `matches`, `contains`, `startsWith`,
ternary `?:`, arithmetic, `len()`, `any()`, `all()`, `filter()`, `count()`
etc.). Use TOML single-quoted strings for expressions so backslashes and
double quotes pass through unchanged. A runtime error in a rule is shown in
the explanation (`w` in the detail view, `canute ls -w`) and contributes 0.

Rules apply to all repos unless they check `Repo`.

### Fields

| field | type | notes |
|---|---|---|
| `Me` | string | your login |
| `Repo` | string | `owner/name` |
| `Kind` | string | `"pr"` or `"issue"` |
| `Number` | int | |
| `Title`, `Body` | string | raw markdown body |
| `Labels` | []string | |
| `Files` | []string | changed file paths (PRs only; all pages fetched) |
| `ChangedFiles`, `Additions`, `Deletions` | int | PR size |
| `Author` | string | login |
| `AuthorName` | string | display name (config override → GitHub name → login) |
| `AuthorClass` | string | `"insider"` (org member or config `member=true`), `"outsider"`, `"bot"`, `"me"` |
| `AuthorTeams` | []string | from `[people.<login>] teams = [...]` in config |
| `Draft`, `Open` | bool | |
| `State` | string | `OPEN`, `CLOSED`, `MERGED` |
| `Mine` | bool | you're the author |
| `Involved` | bool | see `involved` bucket |
| `TeamReview` | bool | review requested from one of your `teams` |
| `DirectReview` | bool | review requested from you |
| `AgeDays` | float | since creation |
| `Commenters` | []string | logins of everyone who commented or reviewed |

### Functions

Globs use [doublestar](https://github.com/bmatcuk/doublestar) syntax (`*`
within a path segment, `**` across segments). A glob ending in `/` means
"anything under this directory" (`service/matching/` = `service/matching/**`).
Globs match the whole path: `go.mod` only matches the root `go.mod`; use
`**/go.mod` for any.

| function | returns |
|---|---|
| `AnyFile(globs...)` | true if any changed file matches any glob |
| `AllFiles(globs...)` | true if there are changed files and every one matches some glob |
| `FileCount(globs...)` | number of changed files matching |
| `FileFrac(globs...)` | fraction 0..1 of changed files matching |
| `Familiarity()` | 0..1: mean over changed files of your *ownership share* of the file: your recency-weighted commits ÷ (everyone's + 0.5). Weights halve every year. Hot shared files (constants, go.mod) score low even if you touched them. Needs `canute familiarity` to have been run (re-run occasionally), and `local` set on the repo. |
| `Touched()` | 0..1: fraction of changed files you've committed to (within the indexed window, default 4 years) |
| `HasLabel(name)` | case-insensitive |
| `TitleHas(regexp)` | case-insensitive RE2 match on title |
| `TextHas(regexp)` | case-insensitive match on title or body |
| `AuthorIn(logins...)` | case-insensitive |
| `CommentedBy(logins...)` | any of them commented/reviewed |

### Idioms

```toml
# Weighted by how much of the PR is in the area, so a 40-file refactor that
# touches one matching file scores lower than a focused matching change.
score = '40 + 40 * FileFrac("service/matching/")'

# Negative rule for PRs entirely outside your interests.
when = 'Kind == "pr" && AllFiles("service/history/**", "docs/**")'
score = -20

# Specific people whose work you follow.
when = 'AuthorIn("alice", "bob")'
score = 25

# External contributors touching your area deserve a look.
when = 'AuthorClass == "outsider" && AnyFile("service/matching/")'
score = 15
```

## Debugging scores

- `canute ls -a -w` lists everything with per-rule contributions.
- `canute ls -b area,maybe -a -w | less` to tune thresholds.
- `canute show 13649` (or `repo#N`, `owner/repo#N`, a URL) shows one item
  with its assessment.
- In the TUI detail view, `w` toggles the explanation.

# Contributor review harness

Run this manually when the project owner asks for contributor review. It uses
the authenticated GitHub CLI to read PR metadata and changed paths. A separate
option requests one GitHub review. The tool cannot approve, queue, or merge a PR.

## Run

The tool needs Python 3 and a GitHub CLI session (`gh auth status`). It uses
the Python standard library and works with a trusted copy of
`scripts/contributor_review.py` from any directory. It does not need to check
out the pull request.

```powershell
python -m scripts.contributor_review
python scripts/contributor_review.py --repo carbon-mine/carbonpanel --pr 1017 --json
```

The default repository is Carbon Panel. Set `--repo OWNER/REPO` to inspect
another GitHub repository. The report shows the head, the verified file count
and a link to the exact base and head comparison. It omits contributor profiles.

If you already have a head from CI or an earlier review, pass its full SHA with
`--pr NUMBER --expected-head SHA`. A mismatch returns the observed head,
exits with status 1 and skips file classification. If the head or base moves
during a scan, the tool withholds the comparison and exits with status 1.
Use a fresh report before acting on a changed PR.

GitHub owners and organization members go through standard review by default.
Outside collaborators, bots and other or unknown associations go to the project
owner. An owner-confirmed external account ID provided with
`--known-external-id` affects that invocation only. Keep contributor exceptions
out of tracked files and agent rules. Resolve the account through GitHub and
confirm it with the owner before supplying an exception.

## Route by sensitivity

Bring changes to shared patterns, architecture, public contracts, or project
direction to the owner regardless of author, existing approval, or change size.
The report assigns one of the following levels.

| Level | Examples | Review |
| --- | --- | --- |
| Routine | A bounded change from a known contributor | Standard review |
| Elevated | An unverified external contributor or a broad change | Ask the owner to review before advancing |
| Restricted | Architecture, project philosophy, opinionated design, public contracts, CI or publication policy, homepage, branding, and promotional material | Ask the owner to take over the review. Hold the PR outside the merge queue until the owner explicitly approves |
| Unverified | Stale head, moving base, or incomplete GitHub file inventory | Stop and refresh evidence |

File rules cover the homepage, social previews, brand and showcase assets, the
project and organization READMEs, and Docker Hub overview sources. A path rule can
flag a small edit intentionally. Opinionated changes and shifts in project
direction can also occur in ordinary files. Read the exact diff and pass
`--owner-reason opinionated` or `--owner-reason project-direction` to escalate
those changes. The other manual reasons are `architecture` and `public-facing`.
Recognized labels include `architecture`, `breaking-change`,
`needs-owner-review`, `opinionated`, `project-direction`, and `public-facing`.

For each escalation, include the PR and head, what would change, which
contributors or users it affects, and the trade-offs or decisions that need an
owner response. Wait for the owner before advancing an escalated PR. Standard
review and repository protections still apply to every PR.

## Request the owner's GitHub review

The default scan is read-only. To notify the owner in GitHub, rerun a single
escalated PR with `--pr NUMBER --expected-head SHA --request-owner-review LOGIN`.
Supply the owner's account for this invocation. The tool uses GitHub's
[review request endpoint](https://docs.github.com/en/rest/pulls/review-requests#request-reviewers-for-a-pull-request)
with the current CLI credentials. It checks the head and base immediately before
the request, reuses an existing request, and reports the confirmation from
GitHub. GitHub requests apply to the PR as a whole. Review the new head if the
author pushes after the request.

Incomplete or changing GitHub evidence is surfaced for owner review. The
command exits with a nonzero status for an incomplete scan. It does not execute
PR code. To test the harness without contacting GitHub, run
`python -m unittest scripts.test_contributor_review`.

## Temporary CodeRabbit watch

The owner can opt in to a time-limited watch for one previously approved
contributor. The watch scans existing open PRs and discovers new PRs from the
same GitHub account. It reads the account from a merged PR named in a private
session file. Keep that file and the generated state outside the checkout.

Create the session JSON with your repository, a merged PR by the approved
contributor, your authenticated GitHub login, and a deliberate expiry:

```json
{
  "repo": "example/panel",
  "anchor_pr": 123,
  "owner": "project-owner",
  "enabled": false,
  "expires_at": "2030-01-02T12:00:00Z"
}
```

Set `enabled` to `true` when the owner activates the session. Preview a single
pass before enabling writes:

```sh
python -m scripts.contributor_review_watch --session /path/to/session.json
python -m scripts.contributor_review_watch --session /path/to/session.json --apply
```

Each command performs one pass. Run it periodically from a scheduler you
control if you need a watch. The `--apply` pass writes status and request state
next to the session file and skips overlapping passes. Turning off `enabled`
or reaching the expiry stops requests. An optional `owner_reasons` object
maps individual PR numbers to the manual reasons listed above. If the session
starts during a known quota window, set `seed_consumed_at` to the last accepted
request time or `seed_hold_until` to the provider's reset time.

If a GitHub CLI operation times out, the status records the HTTP method,
resource category, and timeout. It omits the command and its arguments.
A timed-out POST can still have reached GitHub. Check the PR for the request
before retrying it manually.

A pass checks the current ready head and sends at most one incremental
[CodeRabbit review request](https://docs.coderabbit.ai/guides/commands#manually-request-code-reviews).
A completed review is recorded against that head. Findings wait for a new
commit before another review. The watch skips active reviews and defers
rate-limited requests until CodeRabbit's reported reset, using a one-hour
fallback when the reset cannot be determined. If a previous request has no
confirmed outcome, check GitHub before retrying it manually. Use the watch
with an approved free allowance. It never changes billing or repository
settings.

Escalation still requests an owner review on the verified head, leaving
approval and merge decisions to the owner. To test both entry points offline:

```sh
python -m unittest scripts.test_contributor_review scripts.test_contributor_review_watch
```

## Related GitHub tools

Use [GitHub CLI](https://cli.github.com/manual/gh_pr_view) to inspect PR details and
[check runs](https://cli.github.com/manual/gh_pr_checks) for CI status.
[CODEOWNERS](https://docs.github.com/en/repositories/managing-your-repositorys-settings-and-features/customizing-your-repository/about-code-owners)
and [rulesets](https://docs.github.com/en/repositories/configuring-branches-and-merges-in-your-repository/managing-rulesets/available-rules-for-rulesets)
can enforce reviews at merge time. Use them for path-based protections. Use the
manual report and explicit owner review for changes whose intent requires
reading the diff.

Path signals draw on [GitHub's code ownership model](https://docs.github.com/en/repositories/managing-your-repositorys-settings-and-features/customizing-your-repository/about-code-owners).
The distinction between substantial changes and routine review follows the
[Rust RFC process](https://rust-lang.github.io/rfcs/0002-rfc-process.html).

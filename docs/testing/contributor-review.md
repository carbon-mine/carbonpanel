# Contributor review harness

Run this manually when the project owner asks for contributor review. It uses
the authenticated GitHub CLI to read PR metadata and changed paths. It has no
schedule, workflow trigger, approval action, or publishing credentials.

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

## Escalate substantial changes

Bring changes to shared patterns, architecture, public contracts, or project
direction to the owner regardless of author, existing approval, or change size.
The harness highlights ADRs, design and policy files, protocol and migration
changes, workflows, review labels, and broad diffs. These are review signals.
Read the exact diff to catch changes those signals miss and to distinguish a
small maintenance fix from a broader proposal.

For each escalation, include the PR and head, what would change, which
contributors or users it affects, and the trade-offs or decisions that need an
owner response. Wait for the owner before advancing an escalated PR. Standard
review and repository protections still apply to every PR.

Incomplete or changing GitHub evidence is surfaced for owner review. The
command exits with a nonzero status for an incomplete scan. It does not execute
PR code. To test the harness without contacting GitHub, run
`python -m unittest scripts.test_contributor_review`.

## Related GitHub tools

Use [GitHub CLI](https://cli.github.com/manual/gh_pr_view) to inspect PR details and
[check runs](https://cli.github.com/manual/gh_pr_checks) for CI status.
[CODEOWNERS](https://docs.github.com/en/repositories/managing-your-repositorys-settings-and-features/customizing-your-repository/about-code-owners)
and [rulesets](https://docs.github.com/en/repositories/configuring-branches-and-merges-in-your-repository/managing-rulesets/available-rules-for-rulesets)
can enforce reviews at merge time. Use the manual report to identify where the
owner needs to decide before a PR enters the normal review process.

Path signals draw on [GitHub's code ownership model](https://docs.github.com/en/repositories/managing-your-repositorys-settings-and-features/customizing-your-repository/about-code-owners).
The distinction between substantial changes and routine review follows the
[Rust RFC process](https://rust-lang.github.io/rfcs/0002-rfc-process.html).

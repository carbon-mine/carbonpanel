# Reading CI reports

Open the **Summary** tab of the CI run for the attempt you want to inspect.
**Merge Queue Gate** is authoritative. A missing summary does not change its
result. The gate still evaluates 17 direct dependencies with no token permissions.

## Race lanes

On pull requests each running race shard lists its packages, top-level test
counts, elapsed time and slowest tests. A partial list after a failure is
evidence of what was observed, not proof of coverage. Nested tests are not
counted again. Package and test times can overlap; do not add them to estimate
lane duration. Cancellation may prevent a summary from being written.

## CI / Run Report

On PRs and merge groups this optional job follows the gate, including after
failure. It reads Actions metadata for the current attempt, not raw logs.
Use the failing job links to inspect diagnostics. Skips require matching scope
and a successful gate to be reported as approved. See the
[selection policy](ci-frontend-selection.md) for which jobs may skip.

- Gate elapsed runs from attempt start to gate completion. Suite wall times
  and runner usage answer different questions: overlapping jobs use multiple
  runners. Pool totals exclude the reporter itself and are not billing data.
- A partial rerun can omit jobs from earlier attempts. Missing or ambiguous
  evidence is not credited as a pass. Treat incomplete totals as partial;
  use **Re-run all jobs** for a fresh complete measurement.
- Estimated avoided compute uses historical job medians from the
  [simulator snapshot](../scripts/ci/testdata/ci_timings.csv). It is not a
  measurement of time saved at the gate. Without a matching baseline the
  estimate is unknown.

Checkout has read-only contents access. The Python reporter uses the public
Actions API without a token. Rate limiting or private repositories can leave
results unknown without changing the gate. The report never supplies
release evidence. To roll back, remove the downstream job and the
`CI_RACE_SUMMARY` opt-in, then update their contract tests. Do not change
the gate, race matrix or publication rules.

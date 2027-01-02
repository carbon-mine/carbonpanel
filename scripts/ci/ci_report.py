#!/usr/bin/env python3
# SPDX-License-Identifier: MPL-2.0
"""Write a read-only, attempt-scoped GitHub Actions run report."""

from __future__ import annotations

from dataclasses import dataclass, field
from datetime import datetime
import csv
import html
import json
import os
from pathlib import Path
import re
import statistics
import sys
from typing import Any

from .race_matrix import race_matrix
from urllib.error import HTTPError, URLError
from urllib.parse import quote, urlencode, urlparse
from urllib.request import Request, urlopen


REPORT_JOB_NAME = "CI / Run Report"
GATE_JOB_NAME = "Merge Queue Gate"
FULL_RACE_JOB_NAME = "Go Race Detector"
RACE_JOB_RE = re.compile(r"^Race / (?P<suite>.+) · (?P<index>[1-9][0-9]*) of (?P<total>[1-9][0-9]*)$")

TIMINGS_CSV = Path(__file__).with_name("testdata") / "ci_timings.csv"

SUITE_DEFINITIONS = [
    ("Scope", ["CI / Change Scope"]),
    ("Release", ["Release / Tooling Contracts"]),
    ("Installation", ["Installation / Proxmox"]),
    ("Backend", [
        "Backend / Unit & Integration Tests",
        "MCP / Coverage & Conformance",
        "Backend / Lint & Vet",
        "Backend / Vulnerability Check",
    ]),
    ("Platform", ["Windows / Compilation", "Windows / Runtime"]),
    ("Race", []),
    ("Protocol", ["Protocol / Lint", "Protocol / Breaking Changes"]),
    ("Frontend", ["Frontend / Quality & Build"]),
    ("Browser", ["Browser / Accessibility, World View, OIDC & Recovery", "Browser / Firefox & WebKit"]),
    ("Documentation", ["Documentation / Landing Page", "Documentation / Knowledge Base"]),
    ("Gate", [GATE_JOB_NAME]),
]
BROWSER_JOBS = {"Browser / Accessibility, World View, OIDC & Recovery", "Browser / Firefox & WebKit"}
PLATFORM_JOBS = {"Windows / Compilation", "Windows / Runtime", FULL_RACE_JOB_NAME}
KNOWN_JOB_NAMES = {name for _, names in SUITE_DEFINITIONS for name in names} | {FULL_RACE_JOB_NAME}


class ReportError(RuntimeError):
    """A collection problem that should be shown without failing the gate."""


@dataclass(frozen=True)
class RunContext:
    api_url: str
    server_url: str
    repository: str
    run_id: str
    run_attempt: str
    event_name: str
    presentation_only: str = ""
    frontend_scope: str = ""
    scope_result: str = ""
    gate_result: str = ""

    @classmethod
    def from_env(cls, env: dict[str, str]) -> tuple["RunContext", str]:
        required = [
            "GITHUB_TOKEN",
            "GITHUB_API_URL",
            "GITHUB_SERVER_URL",
            "GITHUB_REPOSITORY",
            "GITHUB_RUN_ID",
            "GITHUB_RUN_ATTEMPT",
            "GITHUB_EVENT_NAME",
        ]
        missing = [name for name in required if not env.get(name)]
        if missing:
            raise ReportError("missing required environment: " + ", ".join(missing))
        context = cls(
            api_url=env["GITHUB_API_URL"].rstrip("/"),
            server_url=env["GITHUB_SERVER_URL"].rstrip("/"),
            repository=env["GITHUB_REPOSITORY"],
            run_id=env["GITHUB_RUN_ID"],
            run_attempt=env["GITHUB_RUN_ATTEMPT"],
            event_name=env["GITHUB_EVENT_NAME"],
            presentation_only=env.get("PRESENTATION_ONLY", ""),
            frontend_scope=env.get("FRONTEND_SCOPE", ""),
            scope_result=env.get("SCOPE_RESULT", ""),
            gate_result=env.get("GATE_RESULT", ""),
        )
        return context, env["GITHUB_TOKEN"]


@dataclass(frozen=True)
class JobRecord:
    name: str
    status: str
    conclusion: str | None
    started_at: datetime | None
    completed_at: datetime | None
    run_attempt: str
    job_id: str | None
    labels: tuple[str, ...]
    runner_group_name: str | None = None
    runner_name: str | None = None

    @property
    def duration_seconds(self) -> int | None:
        if self.started_at is None or self.completed_at is None:
            return None
        seconds = int((self.completed_at - self.started_at).total_seconds())
        return seconds if seconds >= 0 else None


@dataclass
class SuiteSummary:
    name: str
    expected: int = 0
    passed: int = 0
    failures: int = 0
    cancellations: int = 0
    approved_skips: int = 0
    unknown: int = 0
    links: list[str] = field(default_factory=list)
    flags: list[str] = field(default_factory=list)
    started: list[datetime] = field(default_factory=list)
    completed: list[datetime] = field(default_factory=list)

    @property
    def wall_seconds(self) -> int | None:
        if self.unknown or not self.started or len(self.started) + self.approved_skips != self.expected:
            return None
        return max(0, int((max(self.completed) - min(self.started)).total_seconds()))


@dataclass
class Report:
    context: RunContext
    expected_count: int
    observed_expected_count: int
    passed: int
    failures: int
    cancellations: int
    approved_skips: int
    unknown: int
    gate_elapsed_seconds: int | None
    total_job_seconds: int
    timed_jobs: int
    approved_skip_names: list[str]
    suites: list[SuiteSummary]
    pools: dict[str, tuple[int, int]]
    flags: list[str]
    unexpected_jobs: list[str]


@dataclass(frozen=True)
class ExpectedJob:
    suite: str
    name: str


def parse_time(value: Any) -> datetime | None:
    if not isinstance(value, str) or not value:
        return None
    try:
        parsed = datetime.fromisoformat(value.replace("Z", "+00:00"))
        return parsed if parsed.tzinfo else None
    except ValueError:
        return None


def is_race_job(name: str) -> bool:
    return name == FULL_RACE_JOB_NAME or RACE_JOB_RE.fullmatch(name) is not None


def race_sort_key(name: str) -> tuple[str, int, int, str]:
    match = RACE_JOB_RE.fullmatch(name)
    if not match:
        return ("", 0, 0, name)
    return (match.group("suite"), int(match.group("index")), int(match.group("total")), name)


def default_pr_race_names() -> list[str]:
    return [f"Race / {row['suite']} · {row['index']} of {row['total']}" for row in race_matrix()]


def expected_race_names(context: RunContext, observed_names: list[str]) -> list[str]:
    observed_race = sorted({name for name in observed_names if is_race_job(name)}, key=race_sort_key)
    race_skip_allowed = any(is_approved_skip(name, context) for name in observed_race) or is_approved_skip(FULL_RACE_JOB_NAME, context)
    if race_skip_allowed and observed_race:
        # GitHub can display skipped matrices as collapsed placeholder checks;
        # do not invent children when the gate already confirmed skip authority.
        return observed_race
    if context.event_name == "pull_request" and not race_skip_allowed:
        return default_pr_race_names()
    if context.event_name == "pull_request" and race_skip_allowed:
        return [FULL_RACE_JOB_NAME]
    return [FULL_RACE_JOB_NAME]


def expected_jobs(context: RunContext, observed_names: list[str]) -> list[ExpectedJob]:
    race_names = expected_race_names(context, observed_names)
    jobs: list[ExpectedJob] = []
    for suite, names in SUITE_DEFINITIONS:
        for name in race_names if suite == "Race" else names:
            jobs.append(ExpectedJob(suite=suite, name=name))
    return jobs


def is_approved_skip(name: str, context: RunContext) -> bool:
    if context.scope_result != "success" or context.gate_result != "success":
        return False
    platform = name in PLATFORM_JOBS or RACE_JOB_RE.fullmatch(name) is not None
    browser = name in BROWSER_JOBS
    if context.event_name == "merge_group":
        return context.presentation_only == "false" and context.frontend_scope == "full" and (platform or browser)
    if context.event_name != "pull_request":
        return False
    if context.frontend_scope == "browsers" and context.presentation_only == "false":
        return browser and context.run_attempt == "1"
    if context.presentation_only == "true" and context.frontend_scope == "full":
        return platform
    return False


def normalize_jobs(raw_jobs: list[dict[str, Any]], context: RunContext) -> list[JobRecord]:
    records: list[JobRecord] = []
    for raw in raw_jobs:
        if not isinstance(raw, dict):
            continue
        name = raw.get("name")
        if not isinstance(name, str) or name == REPORT_JOB_NAME:
            continue
        run_attempt = str(raw.get("run_attempt", context.run_attempt))
        if run_attempt != context.run_attempt:
            continue
        labels = raw.get("labels")
        records.append(JobRecord(
            name=name,
            status=str(raw.get("status") or ""),
            conclusion=raw.get("conclusion") if isinstance(raw.get("conclusion"), str) else None,
            started_at=parse_time(raw.get("started_at")),
            completed_at=parse_time(raw.get("completed_at")),
            run_attempt=run_attempt,
            job_id=str(raw.get("id")) if raw.get("id") is not None else None,
            labels=tuple(str(label) for label in labels) if isinstance(labels, list) else (),
            runner_group_name=raw.get("runner_group_name") if isinstance(raw.get("runner_group_name"), str) else None,
            runner_name=raw.get("runner_name") if isinstance(raw.get("runner_name"), str) else None,
        ))
    return records


def markdown_text(value: Any) -> str:
    text = str(value).replace("\r", " ").replace("\n", " ")
    escaped = html.escape(text, quote=False).replace("`", "'")
    return re.sub(r"[\\@!\[\]*~]", lambda m: f"&#{ord(m[0])};", escaped).replace("|", r"\|")


def safe_job_url(context: RunContext, job: JobRecord) -> str | None:
    if not job.job_id or not job.job_id.isdigit() or not context.run_id.isdigit():
        return None
    if not re.fullmatch(r"[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+", context.repository):
        return None
    parsed = urlparse(context.server_url)
    if parsed.scheme not in {"http", "https"} or not parsed.netloc:
        return None
    owner, repo = context.repository.split("/", 1)
    return (
        f"{context.server_url}/{quote(owner)}/{quote(repo)}"
        f"/actions/runs/{quote(context.run_id)}/job/{quote(job.job_id)}"
    )


def markdown_link(label: str, url: str | None) -> str:
    if not url:
        return markdown_text(label)
    return f"[{markdown_text(label)}]({url})"


def format_seconds(seconds: int | None) -> str:
    if seconds is None:
        return "unknown"
    if seconds < 0:
        seconds = 0
    hours, remainder = divmod(seconds, 3600)
    minutes, secs = divmod(remainder, 60)
    if hours:
        return f"{hours}h {minutes}m {secs}s"
    if minutes:
        return f"{minutes}m {secs}s"
    return f"{secs}s"


def pool_name(job: JobRecord) -> str:
    if job.labels:
        return job.labels[0]
    return job.runner_group_name or job.runner_name or "unknown"


def build_report(raw_jobs: list[dict[str, Any]], context: RunContext, attempt_started_at: datetime | None = None) -> Report:
    records = normalize_jobs(raw_jobs, context)
    by_name: dict[str, JobRecord] = {}
    duplicate_names: set[str] = set()
    for job in records:
        if job.name in by_name:
            duplicate_names.add(job.name)
        by_name[job.name] = job

    expected = expected_jobs(context, [job.name for job in records])
    expected_names = {job.name for job in expected}
    suites = {suite: SuiteSummary(name=suite) for suite, _ in SUITE_DEFINITIONS}
    flags: list[str] = []
    pools: dict[str, tuple[int, int]] = {}
    timed_jobs = 0

    for duplicate in sorted(duplicate_names):
        by_name.pop(duplicate)
        flags.append(f"duplicate job name; result and timing unknown: {markdown_text(duplicate)}")

    observed_expected_count = 0
    approved_skip_names: list[str] = []
    for expected_job in expected:
        summary = suites[expected_job.suite]
        summary.expected += 1
        job = by_name.get(expected_job.name)
        if job is None:
            summary.unknown += 1
            if expected_job.name in duplicate_names:
                continue
            reason = f"missing from attempt {context.run_attempt}"
            if context.run_attempt != "1":
                reason += "; prior attempts are not reused"
            summary.flags.append(f"{markdown_text(expected_job.name)}: {reason}")
            continue

        observed_expected_count += 1
        duration = job.duration_seconds
        if duration is not None and job.conclusion != "skipped":
            summary.started.append(job.started_at)
            summary.completed.append(job.completed_at)
            current_jobs, current_seconds = pools.get(pool_name(job), (0, 0))
            pools[pool_name(job)] = (current_jobs + 1, current_seconds + duration)
            timed_jobs += 1

        link = markdown_link(job.name, safe_job_url(context, job))
        if job.status != "completed" or job.conclusion is None:
            summary.unknown += 1
            summary.flags.append(f"{link}: incomplete status `{markdown_text(job.status or 'unknown')}`")
        elif job.conclusion == "success":
            summary.passed += 1
            if duration is None:
                summary.flags.append(f"{link}: timing unavailable")
        elif job.conclusion == "skipped":
            if is_approved_skip(job.name, context):
                summary.approved_skips += 1
                approved_skip_names.append(job.name)
            else:
                summary.unknown += 1
                summary.flags.append(f"{link}: unapproved skip")
                summary.links.append(link)
        elif job.conclusion in {"cancelled", "canceled"}:
            summary.cancellations += 1
            summary.flags.append(f"{link}: cancelled")
            summary.links.append(link)
        elif job.conclusion in {"failure", "timed_out", "startup_failure", "action_required"}:
            summary.failures += 1
            summary.flags.append(f"{link}: {job.conclusion}")
            summary.links.append(link)
        else:
            summary.unknown += 1
            summary.flags.append(f"{link}: unexpected conclusion `{markdown_text(job.conclusion)}`")
            summary.links.append(link)

    unexpected_jobs = sorted(
        name for name in by_name if name not in expected_names and name not in KNOWN_JOB_NAMES
    )
    for name in unexpected_jobs:
        flags.append(f"unexpected job observed outside report schema: {markdown_text(name)}")

    ordered_suites = [suites[suite] for suite, _ in SUITE_DEFINITIONS]
    for summary in ordered_suites:
        flags.extend(summary.flags)
    gate_elapsed = None
    gate_job = by_name.get(GATE_JOB_NAME)
    if attempt_started_at is not None and gate_job is not None and gate_job.completed_at is not None:
        if gate_job.completed_at >= attempt_started_at and gate_job.status == "completed":
            gate_elapsed = int((gate_job.completed_at - attempt_started_at).total_seconds())
    return Report(
        context=context,
        expected_count=len(expected),
        observed_expected_count=observed_expected_count,
        passed=sum(summary.passed for summary in ordered_suites),
        failures=sum(summary.failures for summary in ordered_suites),
        cancellations=sum(summary.cancellations for summary in ordered_suites),
        approved_skips=sum(summary.approved_skips for summary in ordered_suites),
        unknown=sum(summary.unknown for summary in ordered_suites),
        gate_elapsed_seconds=gate_elapsed,
        total_job_seconds=sum(seconds for _, seconds in pools.values()),
        timed_jobs=timed_jobs,
        approved_skip_names=approved_skip_names,
        suites=ordered_suites,
        pools=pools,
        flags=flags,
        unexpected_jobs=unexpected_jobs,
    )


JOB_KEY_TO_NAME = {
    "scope": "CI / Change Scope",
    "release-tools": "Release / Tooling Contracts",
    "proxmox-installer": "Installation / Proxmox",
    "test-backend": "Backend / Unit & Integration Tests",
    "mcp-coverage": "MCP / Coverage & Conformance",
    "test-windows-compile": "Windows / Compilation",
    "test-windows-files": "Windows / Runtime",
    "lint-backend": "Backend / Lint & Vet",
    "govulncheck": "Backend / Vulnerability Check",
    "packages": "Race / Packages · 1 of 1",
    "services-1": "Race / Services · 1 of 2",
    "services-2": "Race / Services · 2 of 2",
    "lint-proto": "Protocol / Lint",
    "proto-breaking": "Protocol / Breaking Changes",
    "test-frontend": "Frontend / Quality & Build",
    "test-frontend-a11y": "Browser / Accessibility, World View, OIDC & Recovery",
    "test-frontend-a11y-cross-engine": "Browser / Firefox & WebKit",
    "test-landing": "Documentation / Landing Page",
    "knowledge": "Documentation / Knowledge Base",
    "merge-queue-gate": GATE_JOB_NAME,
}


def median_job_seconds(timings_path: Path = TIMINGS_CSV) -> dict[str, int]:
    samples: dict[str, list[int]] = {}
    try:
        with timings_path.open(newline="", encoding="utf-8") as handle:
            for row in csv.DictReader(handle):
                name = JOB_KEY_TO_NAME.get(row.get("job", ""))
                if not name:
                    continue
                try:
                    seconds = int(row["end"]) - int(row["start"])
                except (KeyError, TypeError, ValueError):
                    continue
                if seconds >= 0:
                    samples.setdefault(name, []).append(seconds)
    except OSError:
        return {}
    return {name: round(statistics.median(values)) for name, values in samples.items() if values}


def estimated_saved_seconds(skip_names: list[str], medians: dict[str, int] | None = None) -> int | None:
    if not skip_names:
        return 0
    medians = median_job_seconds() if medians is None else medians
    total = 0
    for name in skip_names:
        value = medians.get(name)
        if value is None:
            return None
        total += value
    return total


def render_report(report: Report) -> str:
    context = report.context
    estimate = estimated_saved_seconds(report.approved_skip_names)
    estimate_text = format_seconds(estimate) if estimate is not None else "unknown"
    lines = [
        "## CI run report",
        "",
        "Read-only report from the attempt-specific GitHub Actions jobs API; raw logs are not read.",
        "",
        f"- Event: `{markdown_text(context.event_name)}`; attempt: `{markdown_text(context.run_attempt)}`",
        f"- Scope result: `{markdown_text(context.scope_result or 'unknown')}`; gate result: `{markdown_text(context.gate_result or 'unknown')}`",
        f"- Scope outputs: presentation_only=`{markdown_text(context.presentation_only or 'unknown')}`, frontend_scope=`{markdown_text(context.frontend_scope or 'unknown')}`",
        f"- Jobs observed: `{report.observed_expected_count}/{report.expected_count}` (reporter excluded)",
        f"- Gate elapsed: `{format_seconds(report.gate_elapsed_seconds)}` (attempt start to `{GATE_JOB_NAME}` completion)",
        f"- Timed runner time: `{format_seconds(report.total_job_seconds)}` across `{report.timed_jobs}` jobs (`{report.total_job_seconds:,}` job-seconds; observed timed jobs only)",
        f"- Approved skips: `{report.approved_skips}`",
        (
            f"- Estimated avoided compute: `{estimate_text}` (sum of per-job historical medians from "
            "`scripts/ci/testdata/ci_timings.csv`; not measured wall-time savings)"
        ),
        "",
        "### Suites",
        "",
        "| Suite | Passed / expected | Failures | Cancelled | Approved skips | Unknown | Wall time | Links |",
        "| --- | ---: | ---: | ---: | ---: | ---: | ---: | --- |",
    ]
    for summary in report.suites:
        links = ", ".join(summary.links) if summary.links else "—"
        lines.append(
            "| "
            f"{markdown_text(summary.name)} | {summary.passed} / {summary.expected} | {summary.failures} | "
            f"{summary.cancellations} | {summary.approved_skips} | {summary.unknown} | "
            f"{format_seconds(summary.wall_seconds)} | {links} |"
        )

    lines.extend([
        "",
        "### Runner time by pool",
        "",
        "| Pool | Timed jobs | Runner-minutes | Job-seconds |",
        "| --- | ---: | ---: | ---: |",
    ])
    if report.pools:
        for name in sorted(report.pools):
            jobs, seconds = report.pools[name]
            lines.append(f"| {markdown_text(name)} | {jobs} | {seconds / 60:.2f} | {seconds:,} |")
    else:
        lines.append("| unknown | 0 | unknown | 0 |")

    lines.extend(["", "### Negative flags", ""])
    if report.flags:
        for flag in report.flags:
            lines.append(f"- {flag}")
    else:
        lines.append("- none")
    lines.append("")
    return "\n".join(lines)


def parse_next_link(link_header: str | None) -> bool:
    if not link_header:
        return False
    for part in link_header.split(","):
        pieces = part.split(";")
        if len(pieces) >= 2 and any(piece.strip() == 'rel="next"' for piece in pieces[1:]):
            return True
    return False


def validate_repo_and_attempt(repository: str, run_id: str, run_attempt: str) -> None:
    if not re.fullmatch(r"[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+", repository):
        raise ReportError("invalid GITHUB_REPOSITORY")
    if not run_id.isdigit() or not run_attempt.isdigit():
        raise ReportError("invalid run id or attempt")


def github_request(url: str, token: str) -> Any:
    request = Request(url, headers={
        "Accept": "application/vnd.github+json",
        "Authorization": f"Bearer {token}",
        "X-GitHub-Api-Version": "2022-11-28",
        "User-Agent": "carbonpanel-ci-report",
    })
    try:
        with urlopen(request, timeout=30) as response:
            payload = json.loads(response.read().decode("utf-8"))
            return payload, response.headers
    except HTTPError as error:
        raise ReportError(f"GitHub request failed: HTTP {error.code}") from error
    except (OSError, URLError, UnicodeError, json.JSONDecodeError) as error:
        raise ReportError(f"GitHub request failed: {error.__class__.__name__}") from error


def fetch_attempt_start(api_url: str, token: str, repository: str, run_id: str, run_attempt: str) -> datetime | None:
    validate_repo_and_attempt(repository, run_id, run_attempt)
    url = f"{api_url}/repos/{repository}/actions/runs/{run_id}/attempts/{run_attempt}"
    payload, _ = github_request(url, token)
    if not isinstance(payload, dict):
        raise ReportError("GitHub attempt response was not an object")
    return parse_time(payload.get("run_started_at"))


def fetch_attempt_jobs(api_url: str, token: str, repository: str, run_id: str, run_attempt: str) -> list[dict[str, Any]]:
    validate_repo_and_attempt(repository, run_id, run_attempt)
    page = 1
    jobs: list[dict[str, Any]] = []
    while True:
        query = urlencode({"per_page": "100", "page": str(page)})
        url = f"{api_url}/repos/{repository}/actions/runs/{run_id}/attempts/{run_attempt}/jobs?{query}"
        payload, headers = github_request(url, token)
        page_jobs = payload.get("jobs") if isinstance(payload, dict) else None
        if not isinstance(page_jobs, list):
            raise ReportError("GitHub jobs response did not contain a jobs list")
        jobs.extend(job for job in page_jobs if isinstance(job, dict))
        has_next = parse_next_link(headers.get("Link"))
        if not has_next:
            return jobs
        page += 1


def render_error(error: Exception) -> str:
    return "\n".join([
        "## CI run report",
        "",
        "Reporter could not collect the attempt-scoped GitHub Actions jobs. The merge gate remains the authority.",
        "",
        f"- Error: `{markdown_text(error.__class__.__name__)}: {markdown_text(error)}`",
        "",
    ])


def write_summary(markdown: str, summary_path: str | None) -> None:
    if summary_path:
        with open(summary_path, "a", encoding="utf-8") as summary:
            summary.write(markdown)
            if not markdown.endswith("\n"):
                summary.write("\n")
    else:
        print(markdown)


def main() -> int:
    summary_path = os.environ.get("GITHUB_STEP_SUMMARY")
    try:
        context, token = RunContext.from_env(os.environ)
        try:
            attempt_started_at = fetch_attempt_start(context.api_url, token, context.repository, context.run_id, context.run_attempt)
        except ReportError:
            attempt_started_at = None
        jobs = fetch_attempt_jobs(context.api_url, token, context.repository, context.run_id, context.run_attempt)
        markdown = render_report(build_report(jobs, context, attempt_started_at))
    except Exception as error:  # keep the optional reporter from changing merge eligibility
        markdown = render_error(error)
    write_summary(markdown, summary_path)
    return 0


if __name__ == "__main__":
    sys.exit(main())

# SPDX-License-Identifier: MPL-2.0
"""Poll a private, time-limited contributor review session once."""
import argparse
from contextlib import contextmanager
from datetime import datetime, timedelta, timezone
import errno
import json
from pathlib import Path
import re
import subprocess
import sys

from scripts import contributor_review as triage

HOUR = timedelta(hours=1)
RESPONSE_GRACE = timedelta(minutes=10)
CHECKS_GRACE = timedelta(minutes=2)
GITHUB_TIMEOUT_SECONDS = 20
GITHUB_RESOURCES = {"user", "pulls", "files", "check-runs", "comments", "reviews", "requested_reviewers"}
RETRY_HINT = re.compile(
    r"next included review available in\s+(?:(\d+)\s*hours?)?"
    r"\s*(?:and\s+)?(?:(\d+)\s*minutes?)?"
    r"\s*(?:and\s+)?(?:(\d+)\s*seconds?)?", re.I)
COMMAND = re.compile(r"^@coderabbitai\s+(?:full\s+)?review(?:\s|$)", re.I)


def stamp(value):
    return datetime.fromisoformat(value) if value else datetime.min.replace(tzinfo=timezone.utc)


def utc():
    return datetime.now(timezone.utc)


def load(path, default):
    return json.loads(path.read_text(encoding="utf-8-sig")) if path.exists() else default


def save(path, data):
    tmp = path.with_suffix(".tmp")
    tmp.write_text(json.dumps(data, indent=2) + "\n", encoding="utf-8")
    tmp.replace(path)


def rabbit_checks(data, head):
    return [
        row for row in data["check_runs"]
        if row["head_sha"] == head and row["app"]["slug"] == "coderabbitai"
        and row["name"].casefold() == "coderabbit"
    ]


def check_time(row):
    return min(
        stamp(row["started_at"] or row["completed_at"]),
        stamp(row["completed_at"] or row["started_at"]),
    )


def is_limited(check):
    title = (check.get("output", {}).get("title") or "").casefold()
    return "rate limit" in title or "quota" in title


def retry_time(check, comments, consumed):
    event = check_time(check)
    hints = [
        (stamp(comment["updated_at"]), match)
        for comment in comments
        if comment["user"]["login"] == "coderabbitai[bot]"
        and stamp(comment["updated_at"]) >= event - CHECKS_GRACE
        and "review limit reached" in comment["body"].casefold()
        and (match := RETRY_HINT.search(comment["body"]))
        and any(match.groups())
    ]
    if hints:
        edited, match = max(hints, key=lambda item: item[0])
        hours, minutes, seconds = (int(value or 0) for value in match.groups())
        return edited + timedelta(hours=hours, minutes=minutes, seconds=seconds + 5)
    return consumed + HOUR if event - HOUR < consumed <= event else event + HOUR


def disposition(checks, comments, attempt, now, consumed):
    successes = [row for row in checks if row["status"] == "completed" and row["conclusion"] == "success"]
    if successes:
        return "reviewed", None, max(successes, key=check_time)["id"]
    if any(row["status"] != "completed" for row in checks):
        return "reviewRunning", None, None
    latest = max(checks, key=check_time, default=None)
    failed = latest and is_limited(latest)
    latest_command = max(
        (stamp(row["created_at"]) for row in comments
         if row["user"]["type"] == "User" and COMMAND.match(row["body"])),
        default=stamp(None),
    )
    requested = stamp(attempt["at"]) if attempt else latest_command
    fresh_failure = failed and (requested == stamp(None) or check_time(latest) >= requested - timedelta(seconds=5)) and (
        not attempt or latest["id"] != attempt.get("prior_check")
    )
    if requested != stamp(None):
        related_limits = [
            row for row in comments
            if row["user"]["login"] == "coderabbitai[bot]"
            and stamp(row["updated_at"]) >= requested
            and "rate limited by coderabbit.ai" in row["body"].casefold()
            and "review limit reached" in row["body"].casefold()
            and (not latest or requested >= check_time(latest) - CHECKS_GRACE)
        ]
        if related_limits:
            response = max(related_limits, key=lambda row: stamp(row["updated_at"]))
            event = stamp(response["updated_at"])
            if not fresh_failure or event > check_time(latest):
                response_check = {"started_at": response["updated_at"], "completed_at": response["updated_at"]}
                return "quota", retry_time(response_check, [response], consumed), response["id"]
    if fresh_failure:
        return "quota", retry_time(latest, comments, consumed), latest["id"]
    if attempt:
        if now < requested + RESPONSE_GRACE:
            return "requestPending", requested + RESPONSE_GRACE, attempt.get("id")
        return "requestUnconfirmed", None, attempt.get("id")
    head_check_time = min((check_time(row) for row in checks), default=now)
    if latest_command != stamp(None) and latest_command >= head_check_time - CHECKS_GRACE:
        if now < latest_command + RESPONSE_GRACE:
            return "externalRequestPending", latest_command + RESPONSE_GRACE, None
        return "externalRequestUnconfirmed", None, None
    if latest and latest["conclusion"] in {"neutral", "skipped"}:
        title = (latest.get("output", {}).get("title") or "").casefold()
        if "manual review required" not in title:
            return "providerSkipped", None, latest["id"]
    if latest and latest["conclusion"] not in {"neutral", "skipped"}:
        return "providerNeedsAttention", None, latest["id"]
    return "eligible", None, None


def review_outcome(head, comments, reviews):
    exact = [review for review in reviews
             if review["user"]["login"] == "coderabbitai[bot]" and review["commit_id"] == head]
    for review in reversed(exact):
        body = (review["body"] or "").casefold()
        if "cr-comment:v1:" in body or "actionable-inline:" in body:
            return {"state": "findingsReported", "review": review["id"]}
    for comment in comments:
        body = comment["body"].casefold()
        if (comment["user"]["login"] == "coderabbitai[bot]"
                and f'"coveredcommitid":"{head}"' in body
                and "no actionable comments were generated in the recent review" in body):
            return {"state": "noNewFindings", "report": comment["id"]}
    return {"state": "reviewed", "review": exact[-1]["id"] if exact else None}


def validate_scope(config, api):
    user = api("user")
    if user["login"].casefold() != config["owner"].casefold():
        raise ValueError("unexpected GitHub session")
    anchor = api(f"repos/{config['repo']}/pulls/{config['anchor_pr']}")
    if not anchor["merged"] or anchor["user"]["type"] != "User":
        raise ValueError("invalid review anchor")
    return anchor["user"]["id"]


def run(config, api, state, now, *, may_write, persist_attempt, preview=False):
    end = stamp(config["expires_at"])
    if not config["enabled"] or now >= end:
        return {"active": False, "as_of": now.isoformat(), "expires_at": end.isoformat(), "prs": []}
    account = validate_scope(config, api)
    repo = config["repo"]
    path = f"repos/{repo}"
    entries = api(path + "/pulls?state=open&per_page=100", pages=True)
    prs = [p for p in entries if p["user"]["id"] == account and p["user"]["type"] == "User"]
    last = stamp(state.get("consumed_at") or config.get("seed_consumed_at"))
    attempts = state.setdefault("attempts", {})
    scopes = state.setdefault("scopes", {})
    details = {}
    for pr in prs:
        if pr["draft"]:
            continue
        n, head = pr["number"], pr["head"]["sha"]
        checks = rabbit_checks(api(f"{path}/commits/{head}/check-runs?check_name=CodeRabbit&per_page=100"), head)
        active_or_success = [check_time(check) for check in checks
                             if check["status"] in {"in_progress", "queued"}
                             or check["conclusion"] == "success"]
        last = max([last, *active_or_success])
        comments = api(f"{path}/issues/{n}/comments?per_page=100", pages=True)
        details[n] = checks, comments
    state["consumed_at"] = last.isoformat()
    provider_hold = stamp(state.get("provider_hold_until"))
    cooldown = max(last + HOUR, stamp(config.get("seed_hold_until")), provider_hold,
                   stamp(state.get("last_request_at")) + RESPONSE_GRACE)
    def post_owner_request(endpoint, login):
        if not may_write():
            raise PermissionError("session closed before requesting owner review")
        return api(endpoint + "/requested_reviewers", fields={"reviewers[]": login})

    rows = []
    for pr in sorted(prs, key=lambda pr: pr["number"]):
        n, head = pr["number"], pr["head"]["sha"]
        key = f"{n}:{head}"
        row = {"pr": n, "head": head, "base": pr["base"]["sha"],
               "state": "draft" if pr["draft"] else "unverified"}
        rows.append(row)
        if pr["draft"]:
            continue
        checks, comments = details[n]
        result, retry, evidence = disposition(checks, comments, attempts.get(key), now, last)
        row.update(state=result, evidence=evidence)
        if result == "reviewed":
            outcome_key = f"{key}:{evidence}"
            outcomes = state.setdefault("outcomes", {})
            if outcome_key not in outcomes:
                reviews = api(f"{path}/pulls/{n}/reviews?per_page=100", pages=True)
                outcomes[outcome_key] = review_outcome(head, comments, reviews)
            row["outcome"] = outcomes[outcome_key]
        if result == "quota" and retry:
            provider_hold = max(provider_hold, retry)
        if result in {"quota", "requestPending", "externalRequestPending"} and retry:
            cooldown = max(cooldown, retry)
        if result == "reviewRunning":
            cooldown = max(cooldown, now + CHECKS_GRACE)
        base = pr["base"]["sha"]
        scope_key = f"{key}:{base}"
        scope = scopes.get(scope_key)
        if scope is None:
            scope = triage.inspect(repo, n, account, api, expected_head=head,
                                  owner_reason=config.get("owner_reasons", {}).get(str(n)))
            if scope["file_scope_complete"] and scope["base"] == base:
                scopes[scope_key] = scope
        row["sensitivity"] = scope["sensitivity"]
        row["reasons"] = scope["reasons"]
        row["verified"] = scope["file_scope_complete"] and not scope["draft"] and scope["base"] == base
        if row["verified"] and scope["sensitivity"] in {"elevated", "restricted"}:
            if scope.get("owner_review") not in {"requested", "already requested", "already reviewed"}:
                owner = config["owner"]
                reviews = api(f"{path}/pulls/{n}/reviews?per_page=100", pages=True)
                if any(r["user"]["login"] == owner and r["commit_id"] == head
                       and r["state"] in {"APPROVED", "CHANGES_REQUESTED"} for r in reviews):
                    scope["owner_review"] = "already reviewed"
                elif may_write():
                    scope["owner_review"] = triage.request_owner_review(
                        repo, scope, owner, api, post=post_owner_request)
            row["owner_review"] = scope.get("owner_review", "eligible")
    state["provider_hold_until"] = provider_hold.isoformat()
    if now >= cooldown:
        for row in rows:
            if not row.get("verified") or row["state"] not in {"eligible", "quota"}:
                continue
            if preview:
                row["state"] = "wouldRequest"
                break
            if not may_write():
                break
            n, head = row["pr"], row["head"]
            endpoint = f"{path}/pulls/{n}"
            current = api(endpoint)
            if (current["state"] != "open" or current["draft"] or current["user"]["id"] != account
                    or triage.revisions(current) != (head, row["base"])):
                row["state"] = "changed"
                continue
            checks = rabbit_checks(api(f"{path}/commits/{head}/check-runs?check_name=CodeRabbit&per_page=100"), head)
            comments = api(f"{path}/issues/{n}/comments?per_page=100", pages=True)
            key = f"{n}:{head}"
            result, retry, evidence = disposition(checks, comments, attempts.get(key), now, last)
            if result not in {"eligible", "quota"} or (retry and now < retry):
                row.update(state=result, evidence=evidence)
                break
            generic = api(endpoint)
            if (triage.revisions(generic) != triage.revisions(current)
                    or generic["state"] != "open" or generic["draft"]):
                row["state"] = "changed"
                continue
            if not may_write():
                break
            previous = max(checks, key=check_time, default=None)
            attempt = {"at": utc().isoformat(), "id": None, "prior_check": previous and previous["id"]}
            attempts[key] = attempt
            state["last_request_at"] = attempt["at"]
            persist_attempt()
            if not may_write():
                break
            comment = api(f"{path}/issues/{n}/comments", fields={"body": "@coderabbitai review"})
            attempt["id"] = comment["id"]
            row.update(state="requestPending", evidence=attempt["id"])
            cooldown = stamp(attempt["at"]) + RESPONSE_GRACE
            break
    return {"active": True, "as_of": now.isoformat(), "expires_at": end.isoformat(),
            "next_request_not_before": cooldown.isoformat(), "prs": rows}


@contextmanager
def exclusive(path):
    with path.open("a+b") as lock:
        if lock.tell() == 0:
            lock.write(b"0")
            lock.flush()
        lock.seek(0)
        try:
            if sys.platform == "win32":
                import msvcrt

                msvcrt.locking(lock.fileno(), msvcrt.LK_NBLCK, 1)
            else:
                import fcntl

                fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except OSError as error:
            if error.errno not in {errno.EACCES, errno.EAGAIN, errno.EDEADLK}:
                raise
            yield False
        else:
            yield True
        # Closing the descriptor releases the lock, including on an error.


def validate_config(config):
    if not (triage.REPO.fullmatch(config["repo"]) and triage.LOGIN.fullmatch(config["owner"])):
        raise ValueError("invalid repository or owner")
    if type(config["anchor_pr"]) is not int or config["anchor_pr"] <= 0:
        raise ValueError("invalid author anchor")
    if type(config["enabled"]) is not bool:
        raise ValueError("explicit enablement is required")
    for field in ("expires_at", "seed_consumed_at", "seed_hold_until"):
        if field in config or field == "expires_at":
            value = config[field]
            if not isinstance(value, str) or not value or stamp(value).utcoffset() is None:
                raise ValueError(f"{field} requires a timezone-aware timestamp")
    reasons = config.get("owner_reasons", {})
    if not isinstance(reasons, dict) or any(
        not re.fullmatch(r"[1-9][0-9]*", number) or reason not in triage.OWNER_REASONS
        for number, reason in reasons.items()
    ):
        raise ValueError("invalid owner-review reasons")


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--session", type=Path, required=True, help="Private session JSON")
    parser.add_argument("--apply", action="store_true", help="Send eligible review requests and record results")
    args = parser.parse_args(argv)
    session = args.session.resolve()
    state_path = session.with_name(f"{session.stem}.state.json")
    status_path = session.with_name(f"{session.stem}.status.json")
    timed_out_request = None

    def api(path, *, pages=False, fields=None):
        nonlocal timed_out_request
        try:
            return triage.request_api(path, pages=pages, fields=fields,
                                      timeout=GITHUB_TIMEOUT_SECONDS, quiet_window=True)
        except subprocess.TimeoutExpired:
            resource = path.split("?", 1)[0].rsplit("/", 1)[-1]
            if resource.isdecimal():
                resource = "pull"
            elif resource not in GITHUB_RESOURCES:
                resource = "other"
            timed_out_request = {
                "method": "GET" if fields is None else "POST",
                "resource": resource,
                "timeout_seconds": GITHUB_TIMEOUT_SECONDS,
            }
            raise

    def poll():
        config = load(session, {})
        validate_config(config)
        state = load(state_path, {})
        if state.get("scope") != [config["repo"], config["anchor_pr"], config["owner"]]:
            state = {"scope": [config["repo"], config["anchor_pr"], config["owner"]]}

        def may_write():
            return (args.apply and config["enabled"] and utc() < stamp(config["expires_at"])
                    and load(session, {}) == config)

        status = run(config, api, state, utc(), may_write=may_write,
                     persist_attempt=lambda: save(state_path, state), preview=not args.apply)
        if args.apply:
            save(state_path, state)
            save(status_path, status)
        print(json.dumps(status, indent=2))
        return 0

    def run_and_report():
        try:
            return poll()
        except (KeyError, TypeError, ValueError, OSError, subprocess.SubprocessError) as error:
            failure = {"as_of": utc().isoformat(), "error": type(error).__name__}
            if isinstance(error, subprocess.TimeoutExpired) and timed_out_request:
                failure["github_request"] = timed_out_request
            if args.apply:
                save(status_path, failure)
            print(json.dumps(failure))
            return 1

    if not args.apply:
        return run_and_report()
    with exclusive(session.with_name(f"{session.stem}.lock")) as locked:
        if not locked:
            print(json.dumps({"state": "anotherPassRunning"}))
            return 0
        return run_and_report()


if __name__ == "__main__":
    raise SystemExit(main())

# SPDX-License-Identifier: MPL-2.0
"""Offline checks at the Go discovery monitor's HTTPS boundary."""
from contextlib import redirect_stderr, redirect_stdout
from io import BytesIO, StringIO
import unittest
from unittest.mock import call, patch

from . import check_go_discovery

ROOT = "/panel?go-get=1"
PACKAGE = "/panel/gen/go/carbonpanel/v1?go-get=1"
META = '<meta name="go-import" content="carbonmine.dev/panel git https://github.com/carbon-mine/carbonpanel">'
PAGE = f"<!doctype html><html><head>{META}<title>Panel</title></head><body></body></html>"


def response(page=PAGE, status=200):
    result = BytesIO(page.encode())
    result.status = status
    return result


class GoDiscoveryTests(unittest.TestCase):
    def run_check(self, root, package):
        err = StringIO()
        with patch.object(check_go_discovery, "HTTPSConnection") as connect:
            client = connect.return_value
            client.getresponse.side_effect = [root, package]
            with redirect_stdout(StringIO()), redirect_stderr(err):
                status = check_go_discovery.main()
            self.assertEqual(connect.call_args_list, [call("carbonmine.dev", timeout=10)] * 2)
            self.assertEqual(client.request.call_args_list, [
                call("GET", path, headers={"User-Agent": "Go-http-client/1.1"})
                for path in (ROOT, PACKAGE)
            ])
        return status, err.getvalue()

    def test_package_drift_then_recovery(self):
        for original, wrong in (("/panel ", "/panel/sub "), (" git ", " mod "),
                                ("/carbonpanel", "/other"), ("/carbonpanel", "/carbonpanel subdir")):
            with self.subTest(wrong=wrong):
                status, err = self.run_check(response(), response(PAGE.replace(original, wrong)))
                self.assertEqual(status, 1)
                self.assertIn(PACKAGE, err)
        self.assertEqual(self.run_check(response(), response()), (0, ""))

    def test_root_must_have_one_early_head_tag(self):
        cases = {
            "missing": PAGE.replace(META, ""),
            "no head": PAGE.replace("<head>", ""),
            "truncated": PAGE.split("</head>")[0],
            "comment": PAGE.replace(META, f"<!--{META}-->"),
            "after script": PAGE.replace(META, f"<script></script>{META}"),
            "after head": PAGE.replace(META, f"</head><body>{META}"),
            "body": PAGE.replace(META, f"<body>{META}"),
            "late": PAGE.replace(META, " " * 16384 + META),
            "duplicate": PAGE.replace(META, META + META),
            "conflict": PAGE.replace(META, META + META.replace("git ", "mod ")),
            "duplicate attribute": PAGE.replace("<meta", '<meta name="other"'),
        }
        for case, page in cases.items():
            with self.subTest(case=case):
                status, err = self.run_check(response(page), response())
                self.assertEqual(status, 1)
                self.assertIn(ROOT, err)

    def test_html_only_entity_is_not_go_metadata(self):
        page = PAGE.replace("carbonmine.dev/panel", "carbonmine.dev&sol;panel")
        status, err = self.run_check(response(page), response())
        self.assertEqual(status, 1)
        self.assertIn(ROOT, err)

    def test_split_utf8_in_body_does_not_invalidate_complete_head(self):
        body = PAGE.split("</body>")[0].ljust(16 * 1024 - 1) + "☃</body></html>"
        self.assertEqual(self.run_check(response(), response(body)), (0, ""))

    def test_timeout_still_checks_package(self):
        status, err = self.run_check(TimeoutError(), response())
        self.assertEqual(status, 1)
        self.assertIn(ROOT, err)
        self.assertIn("TimeoutError", err)

    def test_non_200_fails_even_with_correct_tag(self):
        for code in (302, 404, 503):
            with self.subTest(code=code):
                status, err = self.run_check(response(), response(status=code))
                self.assertEqual(status, 1)
                self.assertIn(PACKAGE, err)
                self.assertIn(str(code), err)


if __name__ == "__main__":
    unittest.main()

#!/usr/bin/env python3
# SPDX-License-Identifier: MPL-2.0
"""Check the public Go discovery metadata, without fetching any modules."""
from codecs import getincrementaldecoder
from contextlib import closing
from html.parser import HTMLParser
from http.client import HTTPException, HTTPSConnection
import sys

HOST = "carbonmine.dev"
PATHS = ("/panel?go-get=1", "/panel/gen/go/carbonpanel/v1?go-get=1")
EXPECTED = "carbonmine.dev/panel git https://github.com/carbon-mine/carbonpanel"
HEAD_LIMIT = 16 * 1024


class DiscoveryHead(HTMLParser):
    def __init__(self):
        super().__init__()
        self.in_head = False
        self.finished = False
        self.found = False

    def handle_starttag(self, tag, attrs):
        if self.finished:
            return
        if tag == "head":
            self.in_head = True
        # Require the worker's metadata before scripts or other page content.
        if tag == "body" or (not self.found and tag not in ("html", "head", "meta", "link", "base")):
            raise ValueError("expected early go-import metadata in the HTML head")
        if tag != "meta" or ("name", "go-import") not in attrs:
            return
        fields = dict(attrs)
        if not self.in_head or self.found or len(fields) != len(attrs):
            raise ValueError("expected one unambiguous go-import tag in the HTML head")
        # HTMLParser expands entities such as &sol; that Go's XML reader leaves intact.
        if "&" in self.get_starttag_text() or fields.get("content") != EXPECTED:
            raise ValueError(f"expected go-import: {EXPECTED}")
        self.found = True

    def handle_endtag(self, tag):
        if tag == "head":
            self.finished = True


def check(path):
    # Use the Go HTTP client's user agent and inspect the response without following redirects.
    with closing(HTTPSConnection(HOST, timeout=10)) as client:
        client.request("GET", path, headers={"User-Agent": "Go-http-client/1.1"})
        with client.getresponse() as response:
            if response.status != 200:
                raise ValueError(f"HTTP {response.status}")
            parser = DiscoveryHead()
            # The bounded read can end partway through a UTF-8 character in the body.
            decoder = getincrementaldecoder("utf-8")()
            parser.feed(decoder.decode(response.read(HEAD_LIMIT)))
            if not parser.finished or not parser.found:
                raise ValueError(f"missing go-import or </head> in first {HEAD_LIMIT} bytes")


def main():
    status = 0
    for path in PATHS:
        url = f"https://{HOST}{path}"
        try:
            check(path)
        except (OSError, HTTPException, ValueError) as error:
            print(f"{url}: {type(error).__name__}: {error}", file=sys.stderr)
            status = 1
        else:
            print(f"{url}: go-import: {EXPECTED}")
    return status


if __name__ == "__main__":
    sys.exit(main())

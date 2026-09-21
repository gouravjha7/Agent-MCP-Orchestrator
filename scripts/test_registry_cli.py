"""Offline CLI request contract checks: python3 -m unittest discover -s scripts."""

import argparse
import contextlib
import io
import unittest

import registry


class RecordingAPI:
    def __init__(self):
        self.calls = []

    def request(self, method, path, body=None):
        self.calls.append((method, path, body))
        return {"ok": True}

    def show(self, result):
        pass


class RegistryCLI(unittest.TestCase):
    def test_discovery_transmits_filters_and_opaque_cursor(self):
        api = RecordingAPI()
        args = registry.parser().parse_args(
            [
                "discover",
                "--kind",
                "a2a",
                "--query",
                "a & b",
                "--tag",
                "research",
                "--cursor",
                "opaque+page/token=",
                "--limit",
                "17",
            ]
        )
        registry.execute(api, args)
        self.assertEqual(
            api.calls,
            [
                (
                    "GET",
                    "/v1/discovery?kind=a2a&q=a+%26+b&tag=research"
                    "&cursor=opaque%2Bpage%2Ftoken%3D&limit=17",
                    None,
                )
            ],
        )

    def test_discovery_omits_unspecified_pagination(self):
        api = RecordingAPI()
        registry.execute(api, registry.parser().parse_args(["discover"]))
        self.assertEqual(api.calls, [("GET", "/v1/discovery", None)])

    def test_pagination_arguments_are_bounded(self):
        for arguments in (
            ["--limit", "0"],
            ["--limit", "129"],
            ["--limit", "invalid"],
            ["--cursor", ""],
            ["--cursor", "x" * 1025],
            ["--cursor", "invalid\n"],
        ):
            with self.subTest(arguments=arguments), contextlib.redirect_stderr(io.StringIO()):
                with self.assertRaises(SystemExit):
                    registry.parser().parse_args(["discover", *arguments])

    def test_registration_passes_only_credential_reference(self):
        api = RecordingAPI()
        args = registry.parser().parse_args(
            [
                "register",
                "mcp",
                "tools",
                "http://fixtures:8000/mcp",
                "--credential-ref",
                "orchestrator/registry/tools",
                "--tag",
                "research",
                "--protocol-version",
                "2025-11-25",
            ]
        )
        registry.execute(api, args)
        self.assertEqual(
            api.calls,
            [
                (
                    "POST",
                    "/v1/registry/mcp-servers",
                    {
                        "name": "tools",
                        "endpoint": "http://fixtures:8000/mcp",
                        "credential_ref": "orchestrator/registry/tools",
                        "tags": ["research"],
                        "protocol_version": "2025-11-25",
                    },
                )
            ],
        )

    def test_endpoint_errors_do_not_echo_inline_credentials(self):
        for endpoint in (
            "https://user:secret@remote.test/card",
            "https://remote.test/card?token=secret",
            "https://remote.test/card#secret",
        ):
            with self.subTest(endpoint=endpoint):
                with self.assertRaises(argparse.ArgumentTypeError) as failure:
                    registry.endpoint(endpoint)
                self.assertNotIn("secret", str(failure.exception))


if __name__ == "__main__":
    unittest.main()

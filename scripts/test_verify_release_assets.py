"""Focused tests for the c0wrk release asset gate."""

import json
from pathlib import Path
import runpy
import tempfile
import unittest
from unittest.mock import patch

GATE = runpy.run_path(str(Path(__file__).with_name("verify-release-assets.py")))


class ReleasePinTest(unittest.TestCase):
    def test_preflight_uses_standalone_graph_and_rejects_drift(self):
        pins = GATE["NOTICE_PINS"]
        valid = "\n".join([GATE["MODULE"], *(f"{m} {v}" for m, v in pins.items())])
        dep, version = next(iter(pins.items()))
        cli = GATE["cli"]
        with patch("sys.argv", ["verify-release-assets.py", "--check-pins"]), \
             patch.dict(cli.__globals__, command=unittest.mock.Mock()) as env:
            command = env["command"]
            command.return_value = valid
            cli()
            self.assertEqual(command.call_args.kwargs, {"GOWORK": "off"})
            command.return_value = valid.replace(f"{dep} {version}", f"{dep} v99.0.0")
            with self.assertRaisesRegex(SystemExit, "expected notice version"):
                cli()
            command.return_value = valid.replace(f"{dep} {version}", f"{dep} {version} replaced")
            with self.assertRaisesRegex(SystemExit, "contains a replacement"):
                cli()


class ReleaseAssetQuotingTest(unittest.TestCase):
    def test_go_field_rules(self):
        split = GATE["split_go_flags"]
        self.assertEqual(split(" \t\r\n"), [])
        self.assertEqual(split(' \t"two words"tail\r\'\'\nO\'Brien a\\b\vc'),
                         ["two words", "tail", "", "O'Brien", "a\\b\vc"])
        self.assertEqual(split(r"'a\b'"), [r"a\b"])
        with self.assertRaisesRegex(ValueError, "unterminated"):
            split("-X 'open")

    def test_verifies_real_go_build_with_unquoted_apostrophe(self):
        module = GATE["MODULE"]
        revision = "0123456789abcdef0123456789abcdef01234567"
        short = revision[:7]
        target = ("linux", "amd64")
        flags = f"-X main.Version=O'Brien -X {module}/core/version.GitCommit={short}"
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            (root / "go.mod").write_text(f"module {module}\n\ngo 1.18\n", encoding="utf-8")
            version = root / "core" / "version"
            version.mkdir(parents=True)
            (version / "version.go").write_text('package version\nvar GitCommit = "dev"\n',
                                                encoding="utf-8")
            (root / "main.go").write_text(
                f'package main\nimport "{module}/core/version"\n'
                'var Version = "dev"\nfunc main() { println(Version, version.GitCommit) }\n',
                encoding="utf-8",
            )
            binary = root / "fixture"
            command = GATE["command"]
            command("go", "-C", tmp, "build", "-buildvcs=false", "-trimpath=false",
                    "-tags=desktop,production,webkit2_41", "-ldflags", flags,
                    "-o", str(binary), ".", GOOS=target[0], GOARCH=target[1],
                    CGO_ENABLED="0", GOWORK="off", GOFLAGS="", GOPROXY="off")
            info = json.loads(command("go", "version", "-m", "-json", str(binary)))
            settings = {row["Key"]: row.get("Value", "") for row in info["Settings"]}
            self.assertNotIn("vcs.revision", settings)
            self.assertEqual(settings["-ldflags"], flags)
            GATE["verify_binary"](binary, target, revision, {})
            with self.assertRaisesRegex(ValueError, "wrong build revision"):
                GATE["verify_binary"](binary, target, "f" * 40, {})


if __name__ == "__main__":
    unittest.main()

import hashlib
import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest
from unittest.mock import patch
from urllib.parse import parse_qs, urlsplit

import artifact_freshness as audit

SHA = "sha256:" + "a" * 64
KUBE, K3S = audit.FAMILIES
FIXTURE_TAGS = {
    KUBE.repo: ("v1.36.4", "v1.37.0"),
    K3S.repo: ("v1.36.4-k3s1", "v1.37.0-k3s1"),
}


class Upstream:
    def __init__(self, kube=(), k3s=(), cni="v1.7.1", arch="arm64"):
        self.tags = {"kindest/node": list(kube), "rancher/k3s": list(k3s)}
        self.cni = cni
        self.arch = arch
        self.endpoints = []
        self.fail_repo = None

    def __call__(self, url, headers=None):
        self.endpoints.append((url, headers))
        host = urlsplit(url).hostname
        if host == "hub.docker.com":
            repo = next(r for r in self.tags if f"/{r}/" in url)
            if repo == self.fail_repo:
                raise OSError("upstream unavailable")
            names = sorted({*self.tags[repo], *FIXTURE_TAGS[repo]})
            prefix = parse_qs(urlsplit(url).query).get("name", [""])[0]
            names = [name for name in names if name.startswith(prefix)]
            return json.dumps(dict(count=len(names), next=None,
                                   results=[{"name": tag} for tag in names])).encode(), {}
        if host == "auth.docker.io":
            return b'{"token":"public-fixture"}', {}
        if host == "registry-1.docker.io":
            body = json.dumps({
                "schemaVersion": 2,
                "manifests": [{"digest": SHA, "platform": {"os": "linux", "architecture": self.arch}}],
            }).encode()
            return body, {"Content-Type": audit.INDEX_TYPES[0],
                          "Docker-Content-Digest": "sha256:" + hashlib.sha256(body).hexdigest()}
        if host == "api.github.com":
            return json.dumps({
                "tag_name": self.cni, "draft": False, "prerelease": False,
                "assets": [{"name": f"cni-plugins-linux-arm64-{self.cni}.tgz",
                            "digest": SHA, "state": "uploaded"}],
            }).encode(), {}
        raise AssertionError(url)


class AuditTests(unittest.TestCase):
    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.root = Path(directory.name)
        files = self.root / "pkg/cluster"
        files.mkdir(parents=True)
        blocks = []
        for family in audit.FAMILIES:
            lines = [f"var {family.variable} = map[string]string{{"]
            for tag in FIXTURE_TAGS[family.repo]:
                minor = ".".join(str(n) for n in audit.version(tag, family.pattern)[:2])
                lines.append(f'    "{minor}": "docker.io/{family.repo}:{tag}@{SHA}",')
            blocks.append("\n".join([*lines, "}"]))
        (files / "versions.go").write_text("\n".join(blocks) + "\n")
        (files / "cniplugins.go").write_text(
            'const (\n  cniPluginsVersion = "v1.7.1"\n'
            f'  cniPluginsSHA256 = "{SHA.removeprefix("sha256:")}"\n)\n'
        )

    def scan(self, upstream):
        return audit.audit(root=self.root, fetch=upstream)

    def test_checked_in_sources_are_parseable(self):
        sources = (audit.ROOT / "pkg/cluster/versions.go").read_text()
        for family in audit.FAMILIES:
            self.assertTrue(audit.image_pins(sources, family))
        self.assertRegex(audit.cni_pin((audit.ROOT / "pkg/cluster/cniplugins.go").read_text()).digest, audit.DIGEST)

    def test_invalid_or_duplicate_pins_fail_closed(self):
        for entry in (f'"1.31":"docker.io/kindest/node:v1.37.1@{SHA}",',
                      f'"1.37":"docker.io/kindest/node:v1.37.1@{SHA}",\n'
                      f'"1.37":"docker.io/kindest/node:v1.37.2@{SHA}",'):
            with self.subTest(entry=entry), self.assertRaises(ValueError):
                audit.image_pins("var nodeImages = map[string]string{\n" + entry + "\n}\n", KUBE)

    def test_current_and_prereleases(self):
        upstream = Upstream(kube=["v1.37.0", "v1.38.0-rc.1"],
                            k3s=["v1.37.0-k3s1", "v1.38.0-rc2-k3s1", "latest"])
        self.assertEqual(self.scan(upstream), ([], []))
        self.assertTrue(all("manifests" not in url for url, _ in upstream.endpoints))

    def test_patch_plus_new_minor_distro_skew(self):
        upstream = Upstream(kube=["v1.37.0", "v1.37.10", "v1.37.2", "v1.38.0"],
                            k3s=["v1.37.0-k3s1", "v1.37.0-k3s2"], cni="v1.10.0")
        updates, failures = self.scan(upstream)
        self.assertFalse(failures)
        self.assertEqual([(family, kind, new.tag) for family, kind, _, new in updates], [
            ("kubeadm", "patch refresh", "v1.37.10"),
            ("kubeadm", "new minor", "v1.38.0"),
            ("K3s", "patch refresh", "v1.37.0-k3s2"),
            ("CNI plugins", "new release", "v1.10.0"),
        ])
        self.assertIn(audit.MARKER, audit.report(updates))
        self.assertTrue(all(headers.get("Authorization") == "Bearer public-fixture"
                            for url, headers in upstream.endpoints if "registry-1" in url))

        upstream.tags["rancher/k3s"].append("v1.38.0-k3s1")
        updates, failures = self.scan(upstream)
        self.assertFalse(failures)
        self.assertIn(("K3s", "new minor", "v1.38.0-k3s1"),
                      [(family, kind, new.tag) for family, kind, _, new in updates])

    def test_missing_arm64_is_incomplete(self):
        upstream = Upstream(kube=["v1.37.0", "v1.37.1"], k3s=["v1.37.0-k3s1"], arch="amd64")
        updates, failures = self.scan(upstream)
        self.assertFalse(updates)
        self.assertIn("linux/arm64", failures[0])

    def test_mismatched_digest_is_rejected(self):
        def fetch(url, headers):
            body, metadata = Upstream()(url, headers)
            return body, {**metadata, "Docker-Content-Digest": SHA}
        with self.assertRaisesRegex(ValueError, "digest does not match"):
            audit.image_digest(fetch, KUBE.repo, "v1.37.1", "public-fixture")

    def test_upstream_error_keeps_other_families_but_blocks_publication(self):
        upstream = Upstream(kube=["v1.37.0"], k3s=["v1.37.0-k3s1"], cni="v1.10.0")
        upstream.fail_repo = "rancher/k3s"
        updates, failures = self.scan(upstream)
        self.assertEqual([update[0] for update in updates], ["CNI plugins"])
        self.assertEqual(failures, ["K3s: upstream unavailable"])
        with patch.object(audit, "audit", return_value=(updates, failures)), patch("sys.stdout") as stdout, patch("sys.stderr"):
            self.assertEqual(audit.main(), 2)
            stdout.write.assert_not_called()

    def test_missing_cni_archive_is_rejected(self):
        def fetch(url, headers):
            body, metadata = Upstream(cni="v1.10.0")(url, headers)
            release = json.loads(body)
            release["assets"][0]["name"] = "cni-plugins-linux-amd64-v1.10.0.tgz"
            return json.dumps(release).encode(), metadata
        with self.assertRaisesRegex(ValueError, "linux/arm64"):
            audit.upstream_cni_changes(fetch, audit.Pin("v1.7.1", SHA))

    def test_docker_pagination_guards(self):
        first = f"{audit.HUB}/v2/repositories/kindest/node/tags/?page_size=100"
        second = first + "&page=2"

        def check(pages, cap=audit.PAGE_LIMIT):
            def fetch(url, _headers):
                result, next_url, count = pages[url]
                return json.dumps(dict(results=[{"name": result}], next=next_url, count=count)).encode(), {}
            return audit.registry_tags(fetch, KUBE.repo, max_pages=cap)

        pages = {first: ("v1.37.0", second, 2), second: ("v1.37.1", None, 2)}
        self.assertEqual(check(pages), {"v1.37.0", "v1.37.1"})
        for bad, regex in ((None, "incomplete"), ("https://other.example/", "unexpected"),
                           (first, "repeated")):
            with self.subTest(bad=bad), self.assertRaisesRegex(ValueError, regex):
                check({first: ("v1.37.0", bad, 2)})
        with self.assertRaisesRegex(ValueError, "exceeded"):
            check(pages, cap=1)


@unittest.skipUnless(shutil.which("jq") and shutil.which("bash"), "issue fixture needs bash and jq")
class IssueTests(unittest.TestCase):
    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.root = Path(directory.name)
        self.report = audit.MARKER + "\n\nTest artifact report\n"
        (self.root / "report").write_text(self.report)
        gh = self.root / "gh"
        gh.write_text("""#!/bin/sh
case " $* " in
*" --method GET "*) cat "$FAKE_GH_FIXTURE" ;;
*) printf '%s\\n' "$*" >> "$FAKE_GH_LOG"
   cat >> "$FAKE_GH_LOG"
   printf '%s\\n' 'https://example.invalid/fixture' ;;
esac
""")
        gh.chmod(0o700)
        self.env = {**os.environ, "PATH": f"{self.root}:{os.environ['PATH']}",
                    "GITHUB_REPOSITORY": "saiyam1814/kiac",
                    "FAKE_GH_FIXTURE": str(self.root / "pages"),
                    "FAKE_GH_LOG": str(self.root / "log")}

    def run_publisher(self, pages):
        (self.root / "pages").write_text(json.dumps(pages))
        return subprocess.run(
            ["bash", str(audit.ROOT / "scripts/artifact_freshness_issue.sh"), str(self.root / "report")],
            env=self.env, capture_output=True, text=True,
        )

    def issue(self, number=123, login="github-actions[bot]", kind="Bot", state="open", body=None):
        return dict(number=number, title="Review Kubernetes and CNI artifact updates",
                    user=dict(login=login, type=kind), state=state, body=body or self.report)

    def test_create_ignores_human_same_marker_and_pull_requests(self):
        human = self.issue(login="someone", kind="User")
        pr = {**self.issue(), "pull_request": {}}
        result = self.run_publisher([[human, pr]])
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("--method POST repos/saiyam1814/kiac/issues", (self.root / "log").read_text())

    def test_unchanged_no_write(self):
        result = self.run_publisher([[self.issue()]])
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertFalse((self.root / "log").exists())

    def test_update_existing_or_reopen_same_number(self):
        result = self.run_publisher([[], [self.issue(state="closed")]])
        self.assertEqual(result.returncode, 0, result.stderr)
        log = (self.root / "log").read_text()
        self.assertIn("--method PATCH repos/saiyam1814/kiac/issues/123", log)
        self.assertIn('"state": "open"', log)

    def test_ambiguous_tracking_issues_refuse_write(self):
        result = self.run_publisher([[self.issue(), self.issue(456)]])
        self.assertEqual(result.returncode, 2, result.stderr)
        self.assertFalse((self.root / "log").exists())

    def test_current_empty_report_no_write(self):
        (self.root / "report").write_text("")
        result = self.run_publisher([])
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertFalse((self.root / "log").exists())


if __name__ == "__main__":
    unittest.main()

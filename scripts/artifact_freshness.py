#!/usr/bin/env python3
"""Audit KIAC's version pins using read-only upstream metadata."""
from __future__ import annotations

import hashlib
import json
import os
import re
import sys
from dataclasses import dataclass
from pathlib import Path
from urllib.parse import parse_qs, quote, urlencode, urlsplit
from urllib.request import HTTPRedirectHandler, Request, build_opener

ROOT = Path(__file__).resolve().parents[1]
HUB = "https://hub.docker.com"
REGISTRY = "https://registry-1.docker.io"
DOCKER_AUTH = "https://auth.docker.io/token"
CNI_LATEST = "https://api.github.com/repos/containernetworking/plugins/releases/latest"
DIGEST = re.compile(r"sha256:[a-f0-9]{64}\Z")
VERSION = r"(0|[1-9][0-9]{0,4})"
SEMVER = re.compile(r"v" + r"\.".join([VERSION] * 3) + r"\Z")
K3S = re.compile(r"v" + r"\.".join([VERSION] * 3) + r"-k3s([1-9][0-9]{0,4})\Z")
INDEX_TYPES = (
    "application/vnd.oci.image.index.v1+json",
    "application/vnd.docker.distribution.manifest.list.v2+json",
)
PAGE_LIMIT = 10
MINOR_LOOKAHEAD = 3
MAX_BODY = 4 * 1024 * 1024
MARKER = "<!-- kiac-artifact-freshness:v1 -->"


class NoRedirect(HTTPRedirectHandler):
    def redirect_request(self, *args, **kwargs):
        # The fixed upstream API endpoints do not require redirects. Do not
        # follow an arbitrary Location or forward authorization to another host.
        return None


def request(url, headers=None):
    req = Request(url, headers={"User-Agent": "kiac-artifact-freshness", **(headers or {})})
    with build_opener(NoRedirect()).open(req, timeout=15) as response:
        body = response.read(MAX_BODY + 1)
        if len(body) > MAX_BODY:
            raise ValueError("upstream response exceeds size limit")
        return body, response.headers


def get_json(fetch, url, headers=None):
    body, _ = fetch(url, headers)
    result = json.loads(body)
    if not isinstance(result, dict):
        raise ValueError("expected an object from upstream")
    return result


def version(tag, pattern):
    match = pattern.fullmatch(tag)
    return tuple(int(part) for part in match.groups()) if match else None


@dataclass(frozen=True)
class Pin:
    tag: str
    digest: str


@dataclass(frozen=True)
class ImageFamily:
    name: str
    repo: str
    variable: str
    pattern: re.Pattern


FAMILIES = (
    ImageFamily("kubeadm", "kindest/node", "nodeImages", SEMVER),
    ImageFamily("K3s", "rancher/k3s", "k3sImages", K3S),
)


def image_pins(source, family):
    block = re.search(
        rf"^var {family.variable} = map\[string\]string\{{\n(.*?)^\}}",
        source, re.M | re.S,
    )
    if not block:
        raise ValueError(f"missing pin map {family.variable}")
    pins = {}
    entry = re.compile(
        rf'\s*"([0-9]+\.[0-9]+)":\s*"docker\.io/{re.escape(family.repo)}:'
        r'([A-Za-z0-9.-]+)@(sha256:[a-f0-9]{64})",\s*(?://.*)?'
    )
    for line in block.group(1).splitlines():
        if not line.strip() or line.lstrip().startswith("//"):
            continue
        match = entry.fullmatch(line)
        if not match:
            raise ValueError(f"unrecognized entry in {family.variable}")
        minor, tag, digest = match.groups()
        parts = version(tag, family.pattern)
        if parts is None or minor != ".".join(str(n) for n in parts[:2]) or parts[:2] in pins:
            raise ValueError(f"invalid or duplicate {family.variable} pin {minor}")
        pins[parts[:2]] = Pin(tag, digest)
    if not pins:
        raise ValueError(f"empty pin map {family.variable}")
    return pins


def cni_pin(source):
    def constant(name, pattern):
        matches = re.findall(rf'^\s*{name}\s*=\s*"({pattern})"\s*$', source, re.M)
        if len(matches) != 1:
            raise ValueError(f"expected one {name} constant")
        return matches[0]

    tag = constant("cniPluginsVersion", r"v[0-9.]+")
    if version(tag, SEMVER) is None:
        raise ValueError("invalid CNI version pin")
    return Pin(tag, "sha256:" + constant("cniPluginsSHA256", r"[a-f0-9]{64}"))


def registry_tags(fetch, repo, max_pages=PAGE_LIMIT, *, prefix=None, first_page_only=False):
    # This is the tag-feed path used by the existing checked-in pin notes.
    path = f"/v2/repositories/{repo}/tags/"
    query = {"page_size": 100}
    if prefix:
        query["name"] = prefix
    url = f"{HUB}{path}?{urlencode(query)}"
    seen_urls, names = set(), set()
    expected = None
    for _ in range(max_pages):
        parts = urlsplit(url)
        if (parts.scheme, parts.netloc, parts.path) != ("https", "hub.docker.com", path):
            raise ValueError("unexpected Docker Hub pagination URL")
        if parse_qs(parts.query).get("name") != ([prefix] if prefix else None):
            raise ValueError("Docker Hub pagination changed the expected tag filter")
        if url in seen_urls or parts.fragment:
            raise ValueError("repeated or invalid Docker Hub pagination URL")
        seen_urls.add(url)
        page = get_json(fetch, url)
        count, results = page.get("count"), page.get("results")
        if type(count) is not int or count < 0 or not isinstance(results, list):
            raise ValueError("invalid Docker Hub tag page")
        if expected is None:
            expected = count
        if count != expected:
            raise ValueError("Docker Hub tag count changed during pagination; retry")
        for item in results:
            name = item.get("name") if isinstance(item, dict) else None
            if not isinstance(name, str) or not name or name in names:
                raise ValueError("invalid or duplicate Docker Hub tag; retry")
            names.add(name)
        if first_page_only:
            return names
        next_url = page.get("next")
        if next_url is None:
            if len(names) != expected:
                raise ValueError("Docker Hub tag results are incomplete")
            return names
        if not isinstance(next_url, str):
            raise ValueError("invalid Docker Hub next page")
        url = next_url
    raise ValueError(f"Docker Hub pagination exceeded {max_pages} pages")


def image_digest(fetch, repo, tag, token):
    headers = {"Accept": ", ".join(INDEX_TYPES), "Authorization": f"Bearer {token}"}
    body, response_headers = fetch(f"{REGISTRY}/v2/{repo}/manifests/{quote(tag, safe='')}", headers)
    index = json.loads(body)
    media_type = response_headers.get("Content-Type", "").split(";", 1)[0].strip()
    if not isinstance(index, dict) or media_type not in INDEX_TYPES or index.get("schemaVersion") != 2:
        raise ValueError(f"{tag}: not an OCI index or Docker manifest list")
    manifests = index.get("manifests")
    if not isinstance(manifests, list) or not any(
        isinstance(item, dict)
        and isinstance(item.get("platform"), dict)
        and item["platform"].get("os") == "linux"
        and item["platform"].get("architecture") == "arm64"
        and isinstance(item.get("digest"), str)
        and DIGEST.fullmatch(item["digest"])
        for item in manifests
    ):
        raise ValueError(f"{tag}: no linux/arm64 manifest")
    expected = "sha256:" + hashlib.sha256(body).hexdigest()
    if response_headers.get("Docker-Content-Digest") != expected:
        raise ValueError(f"{tag}: registry index digest does not match the response")
    return expected


def upstream_image_changes(fetch, family, pins):
    # Discover fresh series from the first catalog page and explicitly probe
    # nearby minors. Compare each selected series with its own complete filtered
    # tag listing: a burst of releases for a different minor cannot hide a patch,
    # and we don't hit Docker Hub's deep unfiltered pagination limit.
    highest = max(pins)
    majors, minor = highest
    recent = registry_tags(fetch, family.repo, first_page_only=True)
    discovered = {
        parts[:2] for name in recent if (parts := version(name, family.pattern)) and parts[:2] > highest
    }
    expected = {(majors, minor + off) for off in range(1, MINOR_LOOKAHEAD + 1)}
    expected.add((majors + 1, 0))
    newest, saw_current = {}, False
    for series in sorted(set(pins) | discovered | expected):
        names = registry_tags(fetch, family.repo, prefix=f"v{series[0]}.{series[1]}.")
        if series in pins and pins[series].tag in names:
            saw_current = True
        options = [(parts, name) for name in names
                   if (parts := version(name, family.pattern)) and parts[:2] == series]
        if options:
            newest[series] = max(options)
        elif series in pins or series in discovered:
            raise ValueError(f"Docker Hub returned no stable tags for {series[0]}.{series[1]}")
    if not saw_current:
        raise ValueError("Docker Hub returned no tags matching checked-in pins")

    updates = [
        (pins.get(minor), name, "patch refresh" if minor in pins else "new minor")
        for minor, (parts, name) in sorted(newest.items())
        if minor not in pins or parts > version(pins[minor].tag, family.pattern)
    ]
    if not updates:
        return []
    token_url = DOCKER_AUTH + "?" + urlencode({
        "service": "registry.docker.io",
        "scope": f"repository:{family.repo}:pull",
    })
    token = get_json(fetch, token_url).get("token")
    if not isinstance(token, str) or not token or not re.fullmatch(r"[A-Za-z0-9._~+/=-]+", token):
        raise ValueError("Docker registry did not return a valid bearer token")
    return [(family.name, kind, old, Pin(name, image_digest(fetch, family.repo, name, token)))
            for old, name, kind in updates]


def upstream_cni_changes(fetch, old):
    headers = {"Accept": "application/vnd.github+json", "X-GitHub-Api-Version": "2022-11-28"}
    if token := os.environ.get("GITHUB_TOKEN"):
        headers["Authorization"] = f"Bearer {token}"
    release = get_json(fetch, CNI_LATEST, headers)
    tag = release.get("tag_name")
    parts = version(tag, SEMVER) if isinstance(tag, str) else None
    if release.get("draft") is not False or release.get("prerelease") is not False or parts is None:
        raise ValueError("latest CNI release is not a stable semantic version")
    if parts <= version(old.tag, SEMVER):
        return []
    name = f"cni-plugins-linux-arm64-{tag}.tgz"
    assets = release.get("assets")
    if not isinstance(assets, list):
        raise ValueError(f"{tag}: invalid CNI release asset list")
    matches = [asset for asset in assets if isinstance(asset, dict) and asset.get("name") == name]
    digest = matches[0].get("digest") if len(matches) == 1 and matches[0].get("state") == "uploaded" else None
    if not isinstance(digest, str) or not DIGEST.fullmatch(digest):
        raise ValueError(f"{tag}: missing uploaded linux/arm64 archive or SHA-256 digest")
    return [("CNI plugins", "new release", old, Pin(tag, digest))]


def audit(root=ROOT, fetch=request):
    versions = (root / "pkg/cluster/versions.go").read_text(encoding="utf-8")
    cni = (root / "pkg/cluster/cniplugins.go").read_text(encoding="utf-8")
    checks = [
        (family.name, lambda f=family: upstream_image_changes(fetch, f, image_pins(versions, f)))
        for family in FAMILIES
    ]
    checks.append(("CNI plugins", lambda: upstream_cni_changes(fetch, cni_pin(cni))))

    updates, failures = [], []
    for name, check in checks:
        try:
            updates.extend(check())
        except (OSError, ValueError, TypeError) as exc:
            failures.append(f"{name}: {exc}")
    return updates, failures


def report(updates):
    lines = [
        MARKER, "", "New stable KIAC artifact versions are available.", "",
        "| Artifact | Update | Checked-in pin | Proposed pin |",
        "| --- | --- | --- | --- |",
    ]
    for family, kind, previous, proposed in updates:
        old = f"`{previous.tag}@{previous.digest}`" if previous else "Not pinned"
        lines.append(f"| {family} | {kind} | {old} | `{proposed.tag}@{proposed.digest}` |")
    lines += [
        "", "The OCI index includes a Linux arm64 image; the CNI proposal",
        "uses the published Linux arm64 archive digest. Do not automatically update pins.",
        "Run unit CI and the real Apple-container runtime profile before accepting a bump.",
    ]
    return "\n".join(lines) + "\n"


def main():
    try:
        updates, failures = audit()
    except (OSError, ValueError) as exc:
        print(f"Artifact audit failed: {exc}", file=sys.stderr)
        return 2
    if failures:
        for error in failures:
            print(f"Incomplete audit: {error}", file=sys.stderr)
        if updates:
            print(report(updates), file=sys.stderr)
        return 2  # Never publish or replace the issue from incomplete results.
    if updates:
        sys.stdout.write(report(updates))
    else:
        print("Artifact pins are current.", file=sys.stderr)
    return 0


if __name__ == "__main__":
    raise SystemExit(main())

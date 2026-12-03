# Kubernetes and CNI artifact freshness

The **Artifact freshness** workflow runs weekly. Run it manually from the
default branch to inspect a summary without touching issues, or opt in to
updating the tracking issue. No extra repository secrets are needed.

The detector reads the existing kubeadm and K3s image maps and CNI archive
pin. It checks the Docker Hub tag feed for each image independently, pages
through the version-filtered results for each tracked series, and probes
new series from the recent feed and the next three minors (plus the next
major's first minor). It filters out pre-releases and aliases, and compares patch versions within
existing series as well as new minor series. K3s rebuild suffixes are
compared numerically. For each proposed image it checks the registry's
multi-platform index for a Linux arm64 entry and verifies the index digest
against the response bytes. For CNI it reads the latest stable GitHub
release's uploaded Linux arm64 archive digest. It reports new version pins,
not re-publishes of the same tag.

A stale result creates or updates one bot-owned tracking issue. Running
again with the same report does not post a new issue or comment. A complete
current result does not edit issues. An incomplete audit (including an API
error, incomplete tag pagination, or missing arm64 artifact) fails without
replacing the previous report.

To run the read-only audit and offline fixtures locally:

```sh
python3 -B scripts/artifact_freshness.py
python3 -B -m unittest discover -s scripts -p test_artifact_freshness.py
```

A proposed pin is not an approved update. Run unit CI and validate the
affected distro or archive in the real Apple-container runtime profile
before accepting a pin change.

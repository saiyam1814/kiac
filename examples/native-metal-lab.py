#!/usr/bin/env python3
"""Run an opt-in native Metal inference and broker-restart lab on Apple silicon."""
import argparse
import ipaddress
import json
import os
from pathlib import Path
import platform
import re
import secrets
import shlex
import shutil
import signal
import subprocess
import sys
import tempfile
import time
from urllib.parse import urlparse

EXAMPLE = Path(__file__).resolve().with_name("gpu-native-inference.yaml")
POD = "kiac-native-inference"
CLAIM = "kiac-native-metal"


def run(*args, env=None, data=None, capture=False, timeout=360):
    result = subprocess.run(args, env=env, input=data, text=True, check=True,
                            stdout=subprocess.PIPE if capture else None, timeout=timeout)
    return result.stdout


def preflight(model):
    if platform.system() != "Darwin" or platform.machine() != "arm64":
        raise ValueError("requires an Apple silicon Mac; no cluster was created")
    if int(run("sw_vers", "-productVersion", capture=True).split(".")[0]) < 26:
        raise ValueError("the two-node lab requires macOS 26+")
    if not model.is_file():
        raise ValueError("--model must point to an existing local GGUF file")
    with model.open("rb") as f:
        if f.read(4) != b"GGUF":
            raise ValueError("--model does not have a GGUF header")
    for tool in ("kiac", "kubectl", "container", "llama-server", "xcrun"):
        if not shutil.which(tool):
            raise ValueError(f"missing prerequisite: {tool}")
    if not EXAMPLE.is_file():
        raise ValueError(f"missing version-matched manifest: {EXAMPLE.name}")
    run("xcrun", "--find", "swiftc", capture=True)
    run("kiac", "gpu", "native", "serve", "--help", capture=True)
    run("kiac", "doctor")  # never --fix


def workload(raw):
    # kubectl create prints each dry-run result separately; accept an explicit
    # List too. Validate the exact local fixture before sending a new List.
    decoder, items = json.JSONDecoder(), []
    raw = raw.lstrip()
    while raw:
        obj, consumed = decoder.raw_decode(raw)
        items.extend(obj["items"] if obj["kind"] == "List" else [obj])
        raw = raw[consumed:].lstrip()
    if len(items) != 2 or any(x["metadata"].get("namespace") not in (None, "default")
                             for x in items):
        raise ValueError("unexpected resources in native example")
    manifest = {"apiVersion": "v1", "kind": "List", "items": items}
    return manifest, hold_pod(manifest)


def hold_pod(manifest):
    """Keep one instance of the versioned example alive for two exec probes."""
    by_kind = {item["kind"]: item for item in manifest["items"]}
    if (by_kind["ResourceClaim"]["metadata"]["name"] != CLAIM or
            by_kind["Pod"]["metadata"]["name"] != POD):
        raise ValueError("unexpected native example resources")
    container = by_kind["Pod"]["spec"]["containers"][0]
    if container["command"] != ["python3", "-u", "-c"] or len(container["args"]) != 1:
        raise ValueError("versioned example no longer contains the expected Python probe")
    source = container["args"][0]
    container["args"] = ["import time; time.sleep(1800)"]
    return source


def gateway(route):
    candidates = re.findall(r"^default via (\S+)", route, re.M)
    if len(candidates) != 1:
        raise ValueError("expected exactly one IPv4 default gateway in the worker VM")
    ip = ipaddress.IPv4Address(candidates[0])
    if not any(ip in ipaddress.ip_network(cidr)
               for cidr in ("10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16")):
        raise ValueError("will not bind outside an RFC1918 VM gateway")
    return str(ip)  # the broker also verifies this address is assigned to the Mac


class Lab:
    def __init__(self, directory, model):
        self.directory = directory
        self.model = model
        self.name = "metal-lab-" + secrets.token_hex(8)
        self.context = "kiac-" + self.name
        self.env = dict(os.environ, KUBECONFIG=str(directory / "kubeconfig"))
        self.broker = None
        self.addr = None
        self.created = self.attempted = self.installed = self.resources = False

    def kiac(self, *args, **kwargs):
        return run("kiac", *args, env=self.env, **kwargs)

    def kubectl(self, *args, **kwargs):
        return run("kubectl", "--context", self.context, "--namespace", "default",
                   *args, env=self.env, **kwargs)

    def serve_args(self):
        return ["kiac", "gpu", "native", "serve", "--state-dir", str(self.directory / "broker"),
                "--listen", self.addr, "--model", str(self.model), "--server-binary", "llama-server"]

    def start_broker(self):
        # A fresh state dir, private gateway, and ephemeral first port mean we
        # never connect to or terminate an existing broker. Reuse both on restart.
        log = self.directory / "broker.log"
        with log.open("a") as f:
            self.broker = subprocess.Popen(self.serve_args(), env=self.env, stdout=f, stderr=f,
                                           start_new_session=True)
        deadline = time.monotonic() + 180
        while time.monotonic() < deadline:
            if self.broker.poll() is not None:
                raise RuntimeError(f"native service exited; see {log}")
            ready = self.directory / "broker" / "service.json"
            if ready.is_file():
                endpoint = urlparse(json.loads(ready.read_text())["endpoint"])
                if endpoint.scheme != "https" or endpoint.hostname != self.addr.split(":")[0] or not endpoint.port:
                    raise ValueError("unexpected broker endpoint")
                self.kiac("gpu", "native", "status", "--state-dir", str(ready.parent), capture=True)
                self.addr = endpoint.netloc
                return
            time.sleep(1)
        raise TimeoutError("broker did not become ready within 3 minutes")

    def stop_broker(self):
        if self.broker is not None:
            if self.broker.poll() is None:
                self.broker.terminate()
                self.broker.wait(timeout=30)
            self.broker = None

    def uid(self, resource):
        uid = self.kubectl("get", resource, "-o", "jsonpath={.metadata.uid}", capture=True)
        if not uid:
            raise ValueError(f"missing UID for {resource}")
        return uid

    def probe(self, source, timeout):
        output = self.kubectl("exec", "-i", POD, "--", "python3", "-u", "-",
                              data=source, capture=True, timeout=timeout)
        records = {row["test"]: row for row in map(json.loads, output.splitlines())}
        vector, chat = records["native-metal"], records["native-inference"]
        if (vector["verifiedElements"] != 65536 or vector["maximumError"] != 0
                or not 1 <= chat["completionTokens"] <= 16 or not chat["text"].strip()):
            raise ValueError("inference or Metal verification failed")
        print(f'{vector["device"]}: 65,536 correct results; {chat["completionTokens"]} completion tokens.',
              flush=True)

    def execute(self):
        clusters = json.loads(self.kiac("get", "clusters", "-o", "json", capture=True))
        if any(c["name"] == self.name or c["name"].startswith(self.name + "-") for c in clusters):
            raise RuntimeError("generated cluster name is already in use; rerun")
        self.attempted = True
        self.kiac("create", "cluster", "--name", self.name, "--distro", "k3s", "--k8s-version",
                  "1.37", "--workers", "1", "--cpus", "2", "--memory", "2G", timeout=900)
        self.created = True
        route = run("container", "exec", self.context + "-worker-1", "ip", "-4", "route",
                    "show", "default", capture=True, env=self.env)
        self.addr = gateway(route) + ":0"
        self.start_broker()
        self.installed = True  # an interrupted install can leave owned objects
        self.kiac("gpu", "native", "install", "--state-dir", str(self.directory / "broker"),
                  "--name", self.name, "--node", "worker-1")
        raw = self.kubectl("create", "--dry-run=client", "-f", str(EXAMPLE), "-o", "json", capture=True)
        manifests, source = workload(raw)
        self.resources = True
        self.kubectl("create", "-f", "-", data=json.dumps(manifests))
        self.kubectl("wait", "--for=condition=Ready", "pod/" + POD, "--timeout=5m")
        wanted = (self.uid("pod/" + POD), self.uid("resourceclaim/" + CLAIM))
        print("Before broker restart:", flush=True)
        self.probe(source, 260)
        self.stop_broker()
        self.start_broker()
        print("After broker restart (the driver may take ~40s to renew the lease):", flush=True)
        deadline = time.monotonic() + 360
        while True:
            try:
                self.probe(source, max(1, min(260, deadline - time.monotonic())))
                break
            except subprocess.CalledProcessError:
                if time.monotonic() + 5 >= deadline:
                    raise
                time.sleep(5)
        if wanted != (self.uid("pod/" + POD), self.uid("resourceclaim/" + CLAIM)):
            raise RuntimeError("Pod or claim was replaced during broker recovery")
        print("Verified inference from the same Pod and claim after restart.", flush=True)

    def recovery_help(self, stopped):
        def show(args):
            print(shlex.join(args), file=sys.stderr)
        print(f"Inspect private lab state (do not share): {self.directory}", file=sys.stderr)
        print("export KUBECONFIG=" + shlex.quote(self.env["KUBECONFIG"]), file=sys.stderr)
        if not self.created:
            print(f"Creation was not confirmed. Inspect {self.name}; do not delete blindly.", file=sys.stderr)
            show(["kiac", "get", "clusters", "-o", "wide"])
            return
        if not stopped and self.broker:
            print("Owned broker PID:", self.broker.pid, file=sys.stderr)
        elif self.installed:
            print("Restore the owned broker (separate terminal) if needed:", file=sys.stderr)
            show(self.serve_args())
        if self.resources:
            for resource in ("pod/" + POD, "resourceclaim/" + CLAIM):
                show(["kubectl", "--context", self.context, "-n", "default", "delete",
                      resource, "--ignore-not-found", "--timeout=120s"])
        if self.installed:
            show(["kiac", "gpu", "native", "uninstall", "--name", self.name])
        print("Only after successful revocation, stop the restored broker and run:", file=sys.stderr)
        show(["kiac", "delete", "cluster", "--name", self.name])

    def cleanup(self):
        errors = []
        if self.resources:
            for resource in ("pod/" + POD, "resourceclaim/" + CLAIM):
                try:
                    self.kubectl("delete", resource, "--ignore-not-found", "--timeout=120s")
                except (OSError, subprocess.SubprocessError) as exc:
                    errors.append(f"delete {resource}: {exc}")
        if self.installed:
            try:
                # The built-in uninstall refuses outstanding allocations and
                # checks revocation; keep the broker alive for this operation.
                self.kiac("gpu", "native", "uninstall", "--name", self.name)
            except (OSError, subprocess.SubprocessError) as exc:
                errors.append(f"native uninstall: {exc}")
        if errors:
            raise RuntimeError("cleanup incomplete; retained cluster for retry: " + "; ".join(errors))
        if self.created:
            self.kiac("delete", "cluster", "--name", self.name)


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--model", type=Path, required=True, help="local GGUF path (never downloaded)")
    args = parser.parse_args(argv)
    preflight(args.model)
    directory = Path(tempfile.mkdtemp(prefix="kiac-metal-lab-")).resolve()
    if os.pathsep in str(directory):
        directory.rmdir()
        raise ValueError("choose a TMPDIR without a path-list separator for the lab kubeconfig")
    lab = Lab(directory, args.model.resolve())
    print(f"Disposable cluster: {lab.name}; private lab state: {directory}", flush=True)
    finished = cleaned = stopped = False
    try:
        lab.execute()
        finished = True
    finally:
        try:
            lab.cleanup()
            cleaned = True
        finally:
            try:
                lab.stop_broker()
                stopped = True
            finally:
                if cleaned and stopped and (lab.created or not lab.attempted):
                    # After a failed check preserve diagnostics, not credentials.
                    log = directory / "broker.log"
                    if not finished and log.exists():
                        for child in directory.iterdir():
                            if child != log:
                                if child.is_dir() and not child.is_symlink():
                                    shutil.rmtree(child)
                                else:
                                    child.unlink()
                        print(f"Cluster removed. Private broker log: {log}", file=sys.stderr)
                    else:
                        shutil.rmtree(directory)
                else:
                    lab.recovery_help(stopped)
    print("Cleanup complete.")


if __name__ == "__main__":
    def interrupted(_signum, _frame):
        raise KeyboardInterrupt
    signal.signal(signal.SIGTERM, interrupted)
    try:
        main()
    except (KeyboardInterrupt, ValueError, KeyError, OSError, RuntimeError, subprocess.SubprocessError) as exc:
        sys.exit(f"Lab stopped: {exc or 'interrupted'}")

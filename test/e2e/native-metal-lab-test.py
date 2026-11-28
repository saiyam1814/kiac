#!/usr/bin/env python3
"""Exercise the native Metal lab entry point with no Mac, VMs or network."""
import contextlib
import importlib.util
import io
import json
import os
from pathlib import Path
import subprocess
import tempfile
import textwrap
import unittest
from unittest.mock import patch

path = Path(__file__).resolve().parents[2] / "examples" / "native-metal-lab.py"
spec = importlib.util.spec_from_file_location("kiac_lab", path)
lab = importlib.util.module_from_spec(spec)
spec.loader.exec_module(lab)
# Use the exact standard-library Python block from the checked-in fixture.
source = textwrap.dedent(lab.EXAMPLE.read_text().split("      args:\n        - |\n", 1)[1])
compile(source, str(lab.EXAMPLE), "exec")


def documents():
    return [
        {"kind": "ResourceClaim", "metadata": {"name": lab.CLAIM}},
        {"kind": "Pod", "metadata": {"name": lab.POD}, "spec": {
            "restartPolicy": "Never", "containers": [{"command": ["python3", "-u", "-c"],
                                                      "args": [source]}]}},
    ]


class Child:
    def __init__(self, argv, owner):
        self.stopped = False
        self.owner = owner
        self.dir = Path(argv[argv.index("--state-dir") + 1])
        self.addr = argv[argv.index("--listen") + 1]
        self.dir.mkdir(exist_ok=True)
        port = "45678" if self.addr.endswith(":0") else self.addr.split(":")[1]
        (self.dir / "service.json").write_text(json.dumps({"endpoint": "https://192.168.64.1:" + port}))

    def poll(self):
        return 0 if self.stopped else None

    def terminate(self):
        self.owner.events.append("stop broker")
        self.stopped = True
        (self.dir / "service.json").unlink()

    def wait(self, timeout):
        assert self.stopped
        return 0


class TestLab(unittest.TestCase):
    def setUp(self):
        root = tempfile.TemporaryDirectory()
        self.addCleanup(root.cleanup)
        self.base = Path(root.name)
        self.model = self.base / "local model.gguf"
        self.model.write_bytes(b"GGUF")
        self.default_config = self.base / "existing-kubeconfig"
        self.default_config.write_text("must not change")
        self.events, self.children = [], []
        self.kubeconfig = self.name = None
        self.fail_uninstall = self.fail_create = self.fail_pod_delete = False
        self.change_uid = self.failed_recovery_once = False
        self.stderr = io.StringIO()
        stack = contextlib.ExitStack()
        self.addCleanup(stack.close)
        for target, val in [
            (lab.platform, ("system", lambda: "Darwin")),
            (lab.platform, ("machine", lambda: "arm64")),
            (lab.shutil, ("which", lambda x: "/mock/" + x)),
            (lab.time, ("sleep", lambda _: None)),
            (lab, ("run", self.run_command)),
            (lab.subprocess, ("Popen", self.start_child)),
        ]:
            stack.enter_context(patch.object(target, *val))
        stack.enter_context(patch.dict(os.environ, {"KUBECONFIG": str(self.default_config)}))
        stack.enter_context(patch.object(lab.tempfile, "tempdir", str(self.base)))
        stack.enter_context(contextlib.redirect_stdout(io.StringIO()))
        stack.enter_context(contextlib.redirect_stderr(self.stderr))

    def start_child(self, argv, **kwargs):
        self.assertEqual(kwargs["env"]["KUBECONFIG"], self.kubeconfig)
        self.assertTrue(kwargs["start_new_session"])
        if self.children:
            self.assertTrue(self.children[-1].stopped)
        p = Child(argv, self)
        self.children.append(p)
        self.events.append("start broker")
        return p

    def run_command(self, *argv, env=None, data=None, **_):
        if argv[:1] == ("sw_vers",):
            return "26.1"
        if argv[0] == "xcrun" or argv[-1] == "--help" or argv == ("kiac", "doctor"):
            return ""
        k = Path(env["KUBECONFIG"])
        self.assertEqual(k.parent.parent, self.base)
        self.assertNotEqual(k, self.default_config)
        if self.kubeconfig:
            self.assertEqual(str(k), self.kubeconfig)
        self.kubeconfig = str(k)
        if argv[:3] == ("kiac", "get", "clusters"):
            return "[]"
        if argv[:3] == ("kiac", "create", "cluster"):
            self.name = argv[argv.index("--name") + 1]
            self.assertTrue(self.name.startswith("metal-lab-"))
            self.events.append("create cluster")
            if self.fail_create:
                raise subprocess.CalledProcessError(1, argv)
            k.write_text("lab only")
            return
        if argv[:2] == ("container", "exec"):
            self.assertEqual(argv[2], "kiac-" + self.name + "-worker-1")
            return "default via 192.168.64.1 dev eth0\n"
        if argv[:3] == ("kiac", "gpu", "native"):
            if argv[3] == "uninstall":
                self.assertFalse(self.children[-1].stopped)
                self.events.append("uninstall")
                if self.fail_uninstall:
                    raise subprocess.CalledProcessError(1, argv)
            return "{}"
        if argv[:3] == ("kiac", "delete", "cluster"):
            self.assertEqual(argv[-1], self.name)
            self.events.append("delete cluster")
            return
        self.assertEqual(argv[:5], ("kubectl", "--context", "kiac-" + self.name, "--namespace", "default"))
        args = argv[5:]
        if "--dry-run=client" in args:
            return "\n".join(json.dumps(obj) for obj in documents())
        if args[0] == "create":
            contents = json.loads(data)
            self.assertEqual(contents["kind"], "List")
            self.assertIn("time.sleep", contents["items"][1]["spec"]["containers"][0]["args"][0])
            return
        if args[0] == "wait":
            return
        if args[0] == "get":
            return "new" if self.change_uid and len(self.children) == 2 else args[1] + "-uid"
        if args[0] == "delete":
            self.events.append("delete " + args[1].split("/")[0])
            if self.fail_pod_delete and args[1].startswith("pod/"):
                raise subprocess.CalledProcessError(1, argv)
            return
        self.assertEqual(args, ("exec", "-i", lab.POD, "--", "python3", "-u", "-"))
        self.assertEqual(data, source)
        if len(self.children) == 2 and not self.failed_recovery_once:
            self.failed_recovery_once = True  # prior lease not yet refreshed
            raise subprocess.CalledProcessError(1, argv)
        self.events.append("inference")
        return ('{"test":"native-metal","device":"mock","verifiedElements":65536,"maximumError":0}\n'
                '{"test":"native-inference","completionTokens":2,"text":"ok"}\n')

    def run_lab(self):
        lab.main(["--model", str(self.model)])

    def test_end_to_end(self):
        self.run_lab()
        self.assertEqual(self.events, ["create cluster", "start broker", "inference", "stop broker",
                                      "start broker", "inference", "delete pod", "delete resourceclaim",
                                      "uninstall", "delete cluster", "stop broker"])
        self.assertEqual(self.children[0].addr, "192.168.64.1:0")
        self.assertEqual(self.children[1].addr, "192.168.64.1:45678")
        self.assertEqual(self.children[0].dir, self.children[1].dir)
        self.assertFalse(Path(self.kubeconfig).parent.exists())
        self.assertEqual(self.default_config.read_text(), "must not change")

    def test_unconfirmed_create_never_deletes(self):
        self.fail_create = True
        with self.assertRaises(subprocess.CalledProcessError):
            self.run_lab()
        self.assertEqual(self.events, ["create cluster"])
        self.assertIn("do not delete blindly", self.stderr.getvalue())

    def test_failed_cleanup_retains_cluster_and_credentials_but_stops_child(self):
        self.fail_pod_delete = self.fail_uninstall = True
        with self.assertRaisesRegex(RuntimeError, "cleanup incomplete"):
            self.run_lab()
        self.assertEqual(self.events[-4:], ["delete pod", "delete resourceclaim", "uninstall", "stop broker"])
        self.assertNotIn("delete cluster", self.events)
        self.assertTrue(Path(self.kubeconfig).is_file())
        self.assertIn("kiac gpu native serve", self.stderr.getvalue())

    def test_replaced_pod_invalidates_recovery(self):
        self.change_uid = True
        with self.assertRaisesRegex(RuntimeError, "replaced"):
            self.run_lab()
        self.assertIn("delete cluster", self.events)
        self.assertFalse(Path(self.kubeconfig).exists())

    def test_malformed_gguf_fails_before_creating_anything(self):
        self.model.write_bytes(b"nope")
        with self.assertRaisesRegex(ValueError, "GGUF"):
            self.run_lab()
        self.assertEqual(self.events, [])

    def test_manifest_framing_and_gateway(self):
        objs = documents()
        for raw in (json.dumps({"kind": "List", "items": objs}), "\n".join(map(json.dumps, objs))):
            self.assertEqual(lab.workload(raw)[1], source)
        with self.assertRaises(ValueError):
            lab.workload(json.dumps({"kind": "List", "items": objs + [objs[0]]}))
        for route in ("default via 0.0.0.0", "default via 203.0.113.2", "default dev eth0"):
            with self.assertRaises(ValueError):
                lab.gateway(route)


if __name__ == "__main__":
    unittest.main()

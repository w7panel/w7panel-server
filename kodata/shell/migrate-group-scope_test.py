"""Exercise the actual upgrade shell using a persistent, local kubectl simulator."""
import base64
import json
import os
from pathlib import Path
import signal
import subprocess
import sys
import tempfile
import unittest

HERE = Path(__file__).resolve().parent
LABEL = "w7panel.com/namespace"
GROUPS = "appgroups.w7panel.com"
WORKLOADS = "workloads.w7panel.com"
MICRO = "microapps.w7panel.com"


def initial():
    db = {"crd": {}, "secret": {}, "seq": 10}
    for key in (GROUPS, WORKLOADS, MICRO):
        db["crd"][key] = {"kind": "CustomResourceDefinition", "metadata": {"name": key},
                          "spec": {"scope": "Namespaced"}}
        db[key] = []
        for ns in ("default", "team"):
            meta = {"name": "mysql", "namespace": ns, "uid": ns + key, "resourceVersion": "1"}
            if key == MICRO:
                meta["ownerReferences"] = [{"name": "mysql", "uid": ns + GROUPS}]
            elif key == GROUPS:
                meta["finalizers"] = ["w7panel.com/finalizer"]
            db[key].append({"apiVersion": "w7panel.com/v1alpha1",
                            "kind": "AppGroup" if key == GROUPS else "Workload",
                            "metadata": meta, "spec": {"title": ns}, "status": {"ready": True}})
    return db


def kubectl(args):
    file = Path(os.environ["TEST_DB"])
    db = json.loads(file.read_text())
    action, key = args[:2]
    name = args[2] if len(args) > 2 else ""
    ns = args[args.index("-n")+1] if "-n" in args else None

    def done(value=None):
        file.write_text(json.dumps(db))
        if value is not None:
            print(json.dumps(value) if isinstance(value, dict) else value)
        sys.exit(0)

    def fault(point):
        if db.get("fault") == point:
            db.pop("fault")
            file.write_text(json.dumps(db))
            if point.startswith("kill"):
                assert os.getppid() == int(os.environ["TEST_JOB_PID"])
                os.kill(os.getppid(), signal.SIGKILL)
            sys.exit(1)

    if action == "delete" and key == "--raw":
        path = name.split("/")
        assert path[:4] == ["", "apis", "w7panel.com", "v1alpha1"] and path[-2] == "appgroups"
        ns = path[5] if path[4] == "namespaces" else None
        obj = next(o for o in db[GROUPS] if o["metadata"]["name"] == path[-1]
                   and o["metadata"].get("namespace") == ns)
        meta = obj["metadata"]
        options = json.loads(Path(args[args.index("-f")+1]).read_text())
        assert options["preconditions"] == {k: meta[k] for k in ("uid", "resourceVersion")}
        assert meta["finalizers"] and not meta.get("deletionTimestamp")
        db.setdefault("uninstalls", []).append(name)
        meta.update(deletionTimestamp="2026-12-18T08:00:00Z", deletionGracePeriodSeconds=0)
        fault("kill-uninstall")
        done(obj)
    if action == "wait" and key == "--for=delete":
        resource, item = name.split("/")
        assert all(o["metadata"].get("finalizers") == ["orphan"] for o in db[resource]
                   if o["metadata"]["name"] == item and o["metadata"].get("namespace") == ns)
        db[resource] = [obj for obj in db[resource] if not (
            obj["metadata"]["name"] == item and obj["metadata"].get("namespace") == ns
            and obj["metadata"].get("deletionTimestamp"))]
        done()
    if action in ("wait", "rollout"):
        done()
    if key == "configmap":
        done(db.get("state"))
    if key == "pod":
        if name == db.get("expired"):
            assert "--ignore-not-found" in args
            done()
        done({"metadata": {"uid": name, "namespace": ns}, "status": {"phase": "Running"},
              "spec": {"serviceAccountName": "panel"}})
    if key == "pods":
        done({"items": [{"metadata": {"labels": {"w7panel.com/group-transition": "true"}},
                         "status": {"phase": "Running", "conditions": [{"type": "Ready", "status": "True"}]}}]})
    if key == "secret":
        if action == "get":
            done(db["secret"][name])
        part = Path(next(x.split("=", 2)[2] for x in args if x.startswith("--from-file=")))
        done({"kind": "Secret", "metadata": {"name": args[3]}, "data": {
            "snapshot": base64.b64encode(part.read_bytes()).decode()}})
    if action in ("create", "replace"):
        src = Path(args[args.index("-f")+1])
        if src.suffix == ".yaml":
            assert "scope: Cluster" in src.read_text()
            done({"metadata": {"name": src.stem.split("_")[1]+".w7panel.com"}, "spec": {"scope": "Cluster"}})
        obj = json.loads(src.read_text())
        meta = obj["metadata"]
        db["seq"] += 1
        if obj["kind"] == "ConfigMap":
            if action == "replace":
                assert meta["resourceVersion"] == db["state"]["metadata"]["resourceVersion"]
            else:
                assert "state" not in db
            meta["resourceVersion"] = str(db["seq"])
            db["state"] = obj
        elif obj["kind"] == "Secret":
            assert obj["immutable"] and ns == "kube-system"
            db["secret"][meta["name"]] = obj["data"]["snapshot"]
        elif obj["kind"] == "CustomResourceDefinition":
            db["crd"][meta["name"]] = obj
        else:
            key = GROUPS if obj["kind"] == "AppGroup" else WORKLOADS
            assert (db["crd"][key]["spec"]["scope"] == "Namespaced") == ("namespace" in meta)
            assert meta.get("namespace") == ns
            assert "deletionTimestamp" not in meta and "deletionGracePeriodSeconds" not in meta
            meta.update(uid=str(db["seq"]), resourceVersion="1")
            if key == WORKLOADS:
                if db.get("fault") in ("kill-rollback", "kill-pending-rollback"):
                    db["fault"] = "kill-rollback-start" if db["fault"] == "kill-rollback" else "kill-rollback-created"
                    file.write_text(json.dumps(db))
                    sys.exit(1)
                fault("fail-workload")
                obj.pop("status", None)
            db[key].append(obj)
            if key == GROUPS:
                if ns and meta["name"] == "cc-doh-probe-50-e5f656":
                    fault("kill-rollback-created")
                fault("kill-partial")
        done(obj)
    if key == "crd":
        if action == "delete":
            assert db[name] == [] and db["secret"]
            db["crd"].pop(name)
            fault("kill-gap")
            done()
        crd = db["crd"].get(name)
        if not crd:
            assert "--ignore-not-found" in args
            done()
        done(crd["spec"]["scope"] if "jsonpath={.spec.scope}" in args else crd)
    if "-A" in args:
        done({"items": db[key]})
    obj = next((i for i in db[key] if i["metadata"]["name"] == name
                and i["metadata"].get("namespace") == ns), None)
    if not obj:
        assert "--ignore-not-found" in args
        done()
    if action == "patch":
        patch = json.loads(args[args.index("-p")+1]) if "-p" in args else json.loads(
            Path(args[args.index("--patch-file")+1]).read_text())
        if "status" in patch:
            assert "--subresource=status" in args
            obj.update(patch)
        else:
            assert patch["metadata"]["resourceVersion"] == obj["metadata"]["resourceVersion"]
            obj["metadata"].update(patch["metadata"])
            if obj["metadata"].get("deletionTimestamp") and not obj["metadata"].get("finalizers"):
                assert db["secret"] and db["state"]["data"]["phase"] in ("restore", "rollback")
                db[key].remove(obj)
                fault("kill-release")
    if action == "delete":
        assert "--cascade=orphan" in args and not obj["metadata"].get("finalizers")
        fault("kill-rollback-start")
        for app in db[MICRO]:
            m = app["metadata"]
            m["ownerReferences"] = [ref for ref in m["ownerReferences"] if ref["uid"] != obj["metadata"]["uid"]]
        if db.get("fault") == "kill-orphan":
            obj["metadata"].update(deletionTimestamp="2026-12-16T00:00:00Z", finalizers=["orphan"])
            fault("kill-orphan")
        db[key].remove(obj)
    done(obj)


class ScopeTest(unittest.TestCase):
    def setUp(self):
        root = tempfile.TemporaryDirectory()
        self.addCleanup(root.cleanup)
        self.file = Path(root.name)/"db"
        self.tool = Path(root.name)/"kubectl"
        self.tool.write_text(f'#!/bin/sh\nexec "{sys.executable}" "{Path(__file__).resolve()}" mock "$@"\n')
        self.tool.chmod(0o700)
        self.transition = Path(root.name)/"transition.json"
        self.transition.write_text(json.dumps({"metadata": {"name": GROUPS}, "spec": {"scope": "Cluster"}}))

    def run_job(self, db, success=True, pod="job"):
        self.file.write_text(json.dumps(db))
        result = subprocess.run(["sh", "-c", 'export TEST_JOB_PID=$$; exec sh "$1" "$2"', "test",
                                 str(HERE/"migrate-group-scope.sh"), str(self.transition)], env=dict(
            os.environ, KUBECTL=str(self.tool), TEST_DB=str(self.file), KO_DATA_PATH=str(HERE.parent),
            GROUP_MIGRATION_NAMESPACE="default", GROUP_MIGRATION_POD=pod, DEPLOYMENT_NAME="panel",
            TMPDIR=str(self.file.parent),
            LOCAL_MOCK="true"), capture_output=True, text=True, timeout=100)
        self.assertEqual(result.returncode == 0, success, result.stdout+result.stderr)
        self.stderr = result.stderr
        return json.loads(self.file.read_text())

    def verify(self, db, rollback=False):
        self.assertEqual(db["state"]["data"]["phase"], "rolledback" if rollback else "complete")
        for key in (GROUPS, WORKLOADS):
            self.assertEqual(db["crd"][key]["spec"]["scope"], "Namespaced" if rollback else "Cluster")
            self.assertEqual(len(db[key]), 2)
            for obj in db[key]:
                ns = obj["spec"]["title"]
                self.assertTrue(obj["status"]["ready"])
                if rollback:
                    self.assertEqual(obj["metadata"]["namespace"], ns)
                else:
                    self.assertEqual(obj["metadata"]["labels"][LABEL], ns)
                    self.assertEqual(obj["metadata"]["name"], "mysql" if ns == "default" else ns + ".mysql")
        for app in db[MICRO]:
            group = next(g for g in db[GROUPS] if g["spec"] == app["spec"])
            self.assertEqual(app["metadata"]["ownerReferences"][0]["uid"], group["metadata"]["uid"])

    def test_upgrade_and_skip(self):
        db = self.run_job(initial())
        self.verify(db)
        self.assertEqual(self.run_job(db), db)

    def test_fresh_install(self):
        db = dict(initial(), crd={})
        self.assertEqual(self.run_job(db), db)

    def test_one_legacy_crd(self):
        db = initial()
        db["crd"][WORKLOADS]["spec"]["scope"] = "Cluster"
        db[WORKLOADS] = []
        after = self.run_job(db)
        self.assertEqual(after["state"]["data"]["phase"], "complete")
        self.assertEqual(after[WORKLOADS], [])
        self.assertEqual(after["crd"][WORKLOADS], db["crd"][WORKLOADS])

    def test_corrupt_backup_blocks_resume(self):
        db = self.run_job(dict(initial(), fault="kill-gap"), False)
        db["secret"][next(iter(db["secret"]))] = "YWJj"
        after = self.run_job(db, False)
        self.assertEqual(after["crd"], db["crd"])
        self.assertEqual(after[WORKLOADS], db[WORKLOADS])
        self.assertEqual(after["state"]["data"]["phase"], "restore")

    def test_resume(self):
        for point in ("kill-gap", "kill-orphan", "kill-partial", "kill-rollback"):
            with self.subTest(point=point):
                db = self.run_job(dict(initial(), fault=point), False)
                self.assertIn("owner", db["state"]["data"])
                db["expired"] = "job"
                self.verify(self.run_job(db, point != "kill-rollback", pod="retry"), point=="kill-rollback")

    def test_failure_rolls_back(self):
        db = self.run_job(dict(initial(), fault="fail-workload"), False)
        self.verify(db, True)
        self.verify(self.run_job(db, pod="retry"))

    def test_conflict(self):
        db = initial()
        db[GROUPS][0]["metadata"]["name"] = "team.mysql"
        after = self.run_job(db, False)
        self.assertEqual(after[GROUPS], db[GROUPS])
        self.assertFalse(after["secret"])

    def pending(self):
        db = initial()
        db[MICRO].pop(0)
        db[GROUPS][0]["metadata"].update(
            name="cc-doh-probe-50-e5f656", deletionTimestamp="2026-12-18T07:45:59Z",
            deletionGracePeriodSeconds=0, finalizers=["w7panel.com/finalizers"])
        return db

    def test_pending_uninstall(self):
        for point in (None, "kill-release", "kill-partial", "kill-uninstall", "fail-workload", "kill-pending-rollback"):
            with self.subTest(point=point):
                before = self.pending()
                db = self.run_job(dict(before, fault=point), point is None)
                rollback = point in ("fail-workload", "kill-pending-rollback")
                if point and point != "fail-workload":
                    db["expired"] = "job"
                    db = self.run_job(db, not rollback, pod="retry")
                self.assertEqual(db["state"]["data"]["phase"], "rolledback" if rollback else "complete")
                group = next(obj for obj in db[GROUPS] if obj["spec"]["title"] == "default")
                meta = group["metadata"]
                self.assertTrue(meta["deletionTimestamp"])
                self.assertEqual(meta["finalizers"], ["w7panel.com/finalizers"])
                self.assertEqual(group["status"], before[GROUPS][0]["status"])
                self.assertEqual(meta.get("namespace"), "default" if rollback else None)
                prefix = "/apis/w7panel.com/v1alpha1/"
                suffix = "appgroups/cc-doh-probe-50-e5f656"
                expected = [prefix + suffix]
                if rollback:
                    expected.append(prefix + "namespaces/default/" + suffix)
                self.assertEqual(db["uninstalls"], expected)

    def test_rollback_never_deletes_a_replacement(self):
        db = self.run_job(dict(self.pending(), fault="kill-pending-rollback"), False)
        self.assertEqual(db["state"]["data"]["phase"], "rollback")
        db["expired"] = "job"
        meta = db[GROUPS][0]["metadata"]
        meta["uid"] = "replacement"
        del meta["annotations"]["w7panel.com/scope-source-uid"]
        after = self.run_job(db, False, pod="retry")
        self.assertIn("unexpected existing", self.stderr)
        self.assertEqual(after[GROUPS], db[GROUPS])
        self.assertEqual(after["uninstalls"], db["uninstalls"])

    def test_unsafe_deletion_blocks_before_writes(self):
        for key, change, reason in (
            (GROUPS, {"finalizers": ["w7panel.com/finalizers", "example.org/hold"]}, "example.org/hold"),
            (GROUPS, {"ownerReferences": [{"uid":"other"}]}, "ownerReferences"),
            (GROUPS, {"annotations": {"w7.cc/uninstall-crds":"private-value"}}, "original UID"),
            (GROUPS, {"finalizers": []}, "deletion in progress"),
            (GROUPS, {"labels": {LABEL: "team"}}, "namespace label mismatch"),
            (GROUPS, {"deletionGracePeriodSeconds": 30}, "deletion in progress"),
            (WORKLOADS, {"deletionTimestamp":"2026-12-18T07:45:59Z"}, "deletion in progress"),
            (GROUPS, {}, "still owns MicroApp"),
        ):
            with self.subTest(reason=reason):
                db = self.pending()
                if not change:
                    db[MICRO] = initial()[MICRO]
                db[key][0]["metadata"].update(change)
                after = self.run_job(db, False)
                self.assertIn(reason, self.stderr)
                self.assertNotIn("private-value", self.stderr)
                self.assertNotIn("owner", after["state"]["data"])
                for field in (GROUPS, WORKLOADS, MICRO, "crd", "secret"):
                    self.assertEqual(after[field], db[field])

    def test_concurrent_job(self):
        db = initial()
        db["state"] = {"data":{"owner":"other", "phase":"prepare", "pod":"other","ns":"default"}}
        self.assertEqual(self.run_job(db,False), db)


if __name__ == "__main__":
    if sys.argv[1:2] == ["mock"]:
        kubectl(sys.argv[2:])
    unittest.main()

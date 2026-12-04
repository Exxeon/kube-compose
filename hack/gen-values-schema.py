#!/usr/bin/env python3
"""Generate charts/kube-compose/values.schema.json.

The RGD part (rgds.*.spec) is derived from kro's own ResourceGraphDefinition CRD,
read from the kro subchart pinned in Chart.lock, so the values schema follows the
kro version the chart ships (design section 11.4). The rest is hand-written below.

Usage: hack/gen-values-schema.py [--check]
  --check  exit 1 if the committed file is out of date (used in CI)
"""

import copy
import io
import json
import pathlib
import sys
import tarfile

import yaml

ROOT = pathlib.Path(__file__).resolve().parent.parent
CHART = ROOT / "charts" / "kube-compose"
OUT = CHART / "values.schema.json"


def kro_rgd_spec_schema():
    lock = yaml.safe_load((CHART / "Chart.lock").read_text())
    kro = next(d for d in lock["dependencies"] if d["name"] == "kro")
    tgz = CHART / "charts" / f"kro-{kro['version']}.tgz"
    if not tgz.exists():
        sys.exit(f"{tgz} not found: run `helm dependency build {CHART}` first")
    with tarfile.open(tgz) as tar:
        member = tar.extractfile("kro/crds/kro.run_resourcegraphdefinitions.yaml")
        crd = yaml.safe_load(io.TextIOWrapper(member, encoding="utf-8"))
    version = next(v for v in crd["spec"]["versions"] if v.get("storage"))
    return version["schema"]["openAPIV3Schema"]["properties"]["spec"], kro["version"]


def to_json_schema(node):
    """OpenAPI v3 (structural CRD) -> JSON Schema draft-07, closely enough for Helm."""
    if isinstance(node, list):
        return [to_json_schema(n) for n in node]
    if not isinstance(node, dict):
        return node
    out = {}
    for key, value in node.items():
        if key.startswith("x-kubernetes-"):
            continue
        out[key] = to_json_schema(value)
    if node.get("x-kubernetes-int-or-string"):
        out.pop("type", None)
        out["anyOf"] = [{"type": "integer"}, {"type": "string"}]
    # The API server prunes unknown fields; in values that's a typo, so reject it.
    if (
        out.get("type") == "object"
        and "properties" in out
        and "additionalProperties" not in out
        and not node.get("x-kubernetes-preserve-unknown-fields")
    ):
        out["additionalProperties"] = False
    # Fields with a default are filled in by the API server, so don't require them.
    if "required" in out and "properties" in out:
        out["required"] = [
            r for r in out["required"] if "default" not in out["properties"].get(r, {})
        ]
        if not out["required"]:
            del out["required"]
    return out


def rgd_values_schema():
    spec, kro_version = kro_rgd_spec_schema()
    spec = to_json_schema(copy.deepcopy(spec))
    # The chart's one change to kro's format: resources is a map keyed by id.
    item = spec["properties"]["resources"]["items"]
    item["properties"].pop("id", None)
    item["required"] = [r for r in item.get("required", []) if r != "id"]
    if not item["required"]:
        del item["required"]
    item["properties"]["enabled"] = {
        "type": "boolean",
        "description": "Chart-only: false skips this resource. Removed before rendering.",
    }
    spec["properties"]["resources"] = {
        "type": "object",
        "description": "kro resources keyed by id (^[a-zA-Z][a-zA-Z0-9]*$); rendered as kro's list.",
        "propertyNames": {"pattern": "^[a-zA-Z][a-zA-Z0-9]*$"},
        "additionalProperties": item,
    }
    return {
        "type": "object",
        "description": f"ResourceGraphDefinitions, keyed by metadata.name. Schema from kro {kro_version}.",
        "additionalProperties": {
            "type": "object",
            "additionalProperties": False,
            "required": ["spec"],
            "properties": {
                "enabled": {"type": "boolean"},
                "spec": spec,
            },
        },
    }


def obj(properties, required=None, additional=False):
    s = {"type": "object", "additionalProperties": additional, "properties": properties}
    if required:
        s["required"] = required
    return s


STRING = {"type": "string"}
BOOL = {"type": "boolean"}
INT = {"type": "integer"}
ANY_OBJECT = {"type": "object"}
STRINGS = {"type": "array", "items": STRING}
RESOURCES = obj({"requests": ANY_OBJECT, "limits": ANY_OBJECT})
IMAGE = obj({"repository": STRING, "tag": STRING, "pullPolicy": STRING})
SIZE = {"anyOf": [{"type": "integer"}, {"type": "string"}]}
PROFILE = obj({"type": {"enum": ["", "Localhost"]}, "localhostProfile": STRING})

SCHEMA = {
    "$schema": "http://json-schema.org/draft-07/schema#",
    "title": "kube-compose chart values",
    "type": "object",
    "additionalProperties": False,
    "properties": {
        # Helm passes `global` to every chart.
        "global": ANY_OBJECT,
        "namespace": obj({"create": BOOL, "extraLabels": {"type": "object", "additionalProperties": STRING}}),
        # Passed to the kro subchart, which validates its own values.
        "kro": {"type": "object", "properties": {"enabled": BOOL}},
        "controller": obj(
            {
                "enabled": BOOL,
                "image": IMAGE,
                "replicas": {"type": "integer", "minimum": 1},
                "logLevel": {"enum": ["debug", "info", "warn", "error"]},
                "resources": RESOURCES,
                "nodeSelector": ANY_OBJECT,
                "tolerations": {"type": "array"},
                "affinity": ANY_OBJECT,
                "builds": obj(
                    {
                        "maxConcurrent": {"type": "integer", "minimum": 1},
                        "maxConcurrentPerNamespace": {"type": "integer", "minimum": 1},
                        "timeout": STRING,
                        "backoff": obj({"initial": STRING, "max": STRING}),
                        "sourceDateEpoch": {"enum": ["commit", "none"]},
                        "platformSecret": obj({"name": STRING}),
                    }
                ),
                "git": obj({"allowedHosts": STRINGS}),
                "buildkitTLS": obj({"validity": STRING, "rotateBefore": STRING}),
                "metrics": obj({"enabled": BOOL, "serviceMonitor": BOOL}),
            }
        ),
        "registry": obj(
            {
                "host": STRING,
                "repositoryPrefix": STRING,
                "insecure": BOOL,
                "push": obj({"secretName": STRING, "secretKey": STRING}),
            }
        ),
        "buildkit": obj(
            {
                "securityMode": {"enum": ["rootless", "userns"]},
                "image": obj({"repository": STRING, "tag": STRING}),
                "replicas": {"type": "integer", "minimum": 1},
                "extraArgs": STRINGS,
                "persistence": obj({"enabled": BOOL, "size": STRING, "storageClass": STRING}),
                "gc": obj({"reservedSpace": SIZE, "maxUsedSpace": SIZE, "minFreeSpace": SIZE}),
                "seccompProfile": PROFILE,
                "appArmorProfile": PROFILE,
                "resources": RESOURCES,
                "nodeSelector": ANY_OBJECT,
                "tolerations": {"type": "array"},
                "affinity": ANY_OBJECT,
                "admissionPolicy": obj(
                    {
                        "enabled": BOOL,
                        "engine": {"enum": ["vap"]},
                        "statefulSetControllerUsers": STRINGS,
                    }
                ),
                "networkPolicy": obj({"enabled": BOOL, "egressCIDRs": STRINGS}),
            }
        ),
        "rgds": None,  # filled in below
    },
}


def main():
    schema = copy.deepcopy(SCHEMA)
    schema["properties"]["rgds"] = rgd_values_schema()
    text = json.dumps(schema, indent=2, sort_keys=False) + "\n"
    if "--check" in sys.argv:
        if not OUT.exists() or OUT.read_text() != text:
            sys.exit(f"{OUT.relative_to(ROOT)} is out of date: run hack/gen-values-schema.py")
        return
    OUT.write_text(text)
    print(f"wrote {OUT.relative_to(ROOT)}")


if __name__ == "__main__":
    main()

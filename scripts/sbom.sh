#!/usr/bin/env bash
# P64.0 — generate a CycloneDX 1.5 SBOM (Go modules + npm packages from lockfile + Python env).
# Usage: bash scripts/sbom.sh [output.json]   (default: docs/security/sbom-cyclonedx.json)
set -euo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
OUT="${1:-$ROOT/docs/security/sbom-cyclonedx.json}"
mkdir -p "$(dirname "$OUT")"
# Make local toolchains discoverable without overriding an existing PATH setup.
if [ -x "$ROOT/../.toolchains/go/bin/go" ]; then export PATH="$ROOT/../.toolchains/go/bin:$PATH"; fi
if [ -d "$HOME/go/bin" ]; then export PATH="$HOME/go/bin:$PATH"; fi

TMP_GO="$(mktemp)"; TMP_NPM="$(mktemp)"; TMP_PY="$(mktemp)"
trap 'rm -f "$TMP_GO" "$TMP_NPM" "$TMP_PY"' EXIT

# Go modules: parse services/api/go.mod directly (go list -m all may try to reach
# the module proxy, which is slow/unavailable in offline environments).
cat "$ROOT/services/api/go.mod" > "$TMP_GO" 2>/dev/null || true
if [ -f "$ROOT/apps/web/pnpm-lock.yaml" ]; then
  # Extract package name/version keys from the pnpm lockfile "packages:" block.
  awk '
    /^packages:/ {inpackages=1; next}
    /^[^[:space:]]/ {inpackages=0}
    inpackages && /^  ['"'"'"]?[^[:space:]].*:$/ {
      line=$0
      sub(/^  /, "", line); sub(/:$/, "", line); gsub(/['"'"'"]/, "", line)
      at=line; sub(/^.*@/, "", at)          # version = after last @
      name=substr(line, 1, length(line)-length(at)-1)
      if (name != "" && at ~ /^[0-9]/) print name "\t" at
    }
  ' "$ROOT/apps/web/pnpm-lock.yaml" | sort -u > "$TMP_NPM" || true
fi
python3 -m pip freeze 2>/dev/null > "$TMP_PY" || true

python3 - "$ROOT" "$OUT" "$TMP_GO" "$TMP_NPM" "$TMP_PY" <<'PY'
import json, os, sys, datetime
root, out, go_path, npm_path, py_path = sys.argv[1:6]
components = []
seen = set()

def add(kind, name, version, purl):
    key = purl.lower()
    if not name or not version or key in seen:
        return
    seen.add(key)
    components.append({"type": "library", "name": name, "version": version, "purl": purl, "scope": "required"})

# Go modules: go.mod require lines (direct + indirect).
import re as _re
go_mod = open(go_path, encoding="utf-8", errors="ignore").read()
for _m in _re.finditer(r"(?m)^\s*(?:require\s+)?([A-Za-z0-9][\w.\-/]*\.[A-Za-z0-9][\w.\-/]*)\s+(v[0-9][\w.\-+]*)\s*(?://.*)?$", go_mod):
    _name, _version = _m.group(1), _m.group(2)
    if _name and _version:
        add("go", _name, _version, f"pkg:golang/{_name}@{_version}")

# npm packages from pnpm-lock.yaml (all packages incl. dev).
for line in open(npm_path, encoding="utf-8", errors="ignore"):
    parts = line.rstrip("\n").split("\t")
    if len(parts) == 2 and parts[0] and parts[1]:
        name, version = parts
        add("npm", name, version, f"pkg:npm/{name.replace('@', '%40')}@{version}")

# Python environment (pip freeze).
for line in open(py_path, encoding="utf-8", errors="ignore"):
    line = line.strip()
    if "==" not in line:
        continue
    name, version = line.split("==", 1)
    if name and version:
        add("pypi", name, version, f"pkg:pypi/{name.lower()}@{version}")

components.sort(key=lambda c: c["purl"].lower())
try:
    web_version = json.load(open(os.path.join(root, "apps/web/package.json"))).get("version", "0.0.0")
except Exception:
    web_version = "0.0.0"
bom = {
    "bomFormat": "CycloneDX", "specVersion": "1.5", "version": 1,
    "metadata": {
        "timestamp": datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
        "tools": [{"vendor": "digital-twin-platform", "name": "scripts/sbom.sh", "version": "1.0.0"}],
        "component": {"type": "application", "name": "digital-twin-platform", "version": f"P64.0 ({web_version})",
                      "description": "数字孪生安防平台（Go API + Vue 3 Web + Python inference/simulator）"},
        "properties": [
            {"name": "dtp:component:count", "value": str(len(components))},
            {"name": "dtp:source:go", "value": "services/api/go.mod"},
            {"name": "dtp:source:npm", "value": "apps/web/pnpm-lock.yaml"},
            {"name": "dtp:source:pypi", "value": "python3 -m pip freeze"},
        ],
    },
    "components": components,
}
with open(out, "w", encoding="utf-8") as fh:
    json.dump(bom, fh, ensure_ascii=False, indent=2)
    fh.write("\n")
by = {}
for c in components:
    eco = c["purl"].split(":", 1)[1].split("/", 1)[0]
    by[eco] = by.get(eco, 0) + 1
print(f"SBOM written: {out}")
print(f"components: {len(components)} ({', '.join(f'{k}={v}' for k, v in sorted(by.items()))})")
PY

#!/bin/sh
set -eu

root=$(CDPATH= cd "$(dirname "$0")/.." && pwd)
compose=${PRODUCTION_COMPOSE:-$root/deploy/production/health/docker-compose.yml}
resolver=$root/scripts/resolve-production-pair.sh
frontend_nginx=$root/apps/web/container/nginx.conf
tmp=$(mktemp -d "${TMPDIR:-/tmp}/health-production-routing.XXXXXX")
trap 'rm -rf "$tmp"' EXIT HUP INT TERM

backend_digest=sha256:$(printf 'b%.0s' $(seq 1 64))
frontend_digest=sha256:$(printf 'f%.0s' $(seq 1 64))
pair_digest=sha256:$(printf 'a%.0s' $(seq 1 64))
pair_revision=$(printf '1%.0s' $(seq 1 40))
backend_revision=$(printf '2%.0s' $(seq 1 40))
frontend_revision=$(printf '3%.0s' $(seq 1 40))

# Sample paths for the React routes in apps/web/src/App.tsx. Traefik must send
# each to the frontend and Nginx must answer each with the SPA shell.
spa_paths="/ /sleep /activity /cardio /recovery /energy /trends /inbox /inbox/item-1 /settings /admin /metrics /metrics/heart_rate"
backend_paths="/api/inbox /api/settings /health /mcp /inboxes /settingsx /metrics/a/b /metrics/ /sleep/x /login /setup /auth/session /auth/device /logout"
# /login /setup /auth/session /auth/device /logout are backend-owned (health-auth router);
# the frontend root rule must never claim them.

python3 - "$frontend_nginx" "$spa_paths" <<'PY'
import pathlib
import re
import sys

nginx = pathlib.Path(sys.argv[1]).read_text(encoding="utf-8")
exact = set(re.findall(r"location\s+=\s+(\S+)\s*\{", nginx))
patterns = [re.compile(p) for p in re.findall(r"location\s+~\s+(\^\S+\$)\s*\{", nginx)]
for path in sys.argv[2].split():
    assert path in exact or any(p.fullmatch(path) for p in patterns), f"Nginx does not serve the SPA for {path}"
PY

fake=$tmp/docker
: > "$tmp/runtime.env"
cat > "$fake" <<'EOF'
#!/bin/sh
set -eu
if [ "$1" = pull ]; then exit 0; fi
[ "$1" = image ] && [ "$2" = inspect ] && [ "$3" = --format ]
format=$4
target=$5
case "$format:$target" in
  *RepoDigests*:*pair:compatible) echo "ghcr.io/dzarlax-ai/health_dashboard-pair@$FAKE_PAIR_DIGEST" ;;
  *Architecture*:*pair:compatible) echo amd64 ;;
  *Architecture*:*@*) echo amd64 ;;
  *image-role*:*pair:compatible) echo compatibility-pair ;;
  *pair-revision*:*pair:compatible) echo "$FAKE_PAIR_REVISION" ;;
  *api-contract-version*:*pair:compatible) echo 1.0.0 ;;
  *backend-image*:*pair:compatible) echo "${FAKE_BACKEND_IMAGE:-ghcr.io/dzarlax-ai/health_dashboard}" ;;
  *backend-digest*:*pair:compatible) echo "$FAKE_BACKEND_DIGEST" ;;
  *backend-revision*:*pair:compatible) echo "$FAKE_BACKEND_REVISION" ;;
  *frontend-image*:*pair:compatible) echo ghcr.io/dzarlax-ai/health_dashboard-frontend ;;
  *frontend-digest*:*pair:compatible) echo "$FAKE_FRONTEND_DIGEST" ;;
  *frontend-revision*:*pair:compatible) echo "$FAKE_FRONTEND_REVISION" ;;
  *image-role*:*health_dashboard@*) echo backend ;;
  *image-role*:*health_dashboard-frontend@*) echo frontend ;;
  *revision*:*health_dashboard@*) echo "$FAKE_BACKEND_REVISION" ;;
  *revision*:*health_dashboard-frontend@*) echo "${FAKE_ACTUAL_FRONTEND_REVISION:-$FAKE_FRONTEND_REVISION}" ;;
  *api-contract-version*:*@*) echo 1.0.0 ;;
  *) echo "unexpected fake docker request: $format $target" >&2; exit 1 ;;
esac
EOF
chmod +x "$fake"

export DOCKER_BIN=$fake
export FAKE_PAIR_DIGEST=$pair_digest
export FAKE_PAIR_REVISION=$pair_revision
export FAKE_BACKEND_DIGEST=$backend_digest
export FAKE_FRONTEND_DIGEST=$frontend_digest
export FAKE_BACKEND_REVISION=$backend_revision
export FAKE_FRONTEND_REVISION=$frontend_revision

assert_config() {
  mode=$1
  browser_auth=${2:-existing}
  release=$tmp/$mode-$browser_auth.env
  rendered=$tmp/$mode-$browser_auth.yml
  gate_rendered=$tmp/$mode-$browser_auth-gate.yml
  gate_digest=sha256:$(printf '9%.0s' $(seq 1 64))
  gate_image=ghcr.io/dzarlax-ai/health_dashboard@$gate_digest
  "$resolver" --mode "$mode" --host health.example.com --output "$release" --browser-auth "$browser_auth"
  HEALTH_RUNTIME_ENV_FILE="$tmp/runtime.env" docker compose --env-file "$release" -f "$compose" config --format json > "$rendered"
  python3 - "$mode" "$browser_auth" "$rendered" <<'PY'
import json, sys

mode, browser_auth, path = sys.argv[1:]
# Must match HEALTH_FRONTEND_ROOT_RULE in the deployed release.env.
SPA_PATHS = (
    "(Path(`/`) || Path(`/sleep`) || Path(`/activity`) || Path(`/cardio`) || Path(`/recovery`) || Path(`/energy`) || Path(`/trends`)"
    " || Path(`/inbox`) || PathPrefix(`/inbox/`) || Path(`/settings`) || Path(`/admin`)"
    " || Path(`/metrics`) || PathRegexp(`^/metrics/[^/]+\\z`))"
)
SPA_METHODS = "(Method(`GET`) || Method(`HEAD`))"
with open(path, encoding="utf-8") as stream:
    config = json.load(stream)
services = config["services"]
assert set(services) == {"health-receiver", "health-frontend"}
backend = services["health-receiver"]
frontend = services["health-frontend"]
assert backend["image"].startswith("ghcr.io/dzarlax-ai/health_dashboard@sha256:")
assert frontend["image"].startswith("ghcr.io/dzarlax-ai/health_dashboard-frontend@sha256:")
# Network names belong to the deployment; check the shape instead. The
# frontend joins only the proxy network, the backend joins it plus the
# database network, and Traefik reaches each service on the proxy network.
networks = config.get("networks", {})
def network_name(key):
    return networks.get(key, {}).get("name", key)
assert len(frontend["networks"]) == 1, frontend["networks"]
proxy_key = next(iter(frontend["networks"]))
assert proxy_key in backend["networks"], backend["networks"]
assert len(backend["networks"]) >= 2, backend["networks"]
# Different keys may still resolve to one external network, which would put the
# frontend on the database network.
backend_names = [network_name(key) for key in backend["networks"]]
assert len(set(backend_names)) == len(backend_names), f"networks resolve to the same name: {backend_names}"
for key in set(backend["networks"]) | set(frontend["networks"]):
    assert networks.get(key, {}).get("external") is True, key
assert backend["labels"]["traefik.docker.network"] == network_name(proxy_key)
assert frontend["labels"]["traefik.docker.network"] == network_name(proxy_key)
b = backend["labels"]
f = frontend["labels"]
assert b["traefik.http.routers.health-machine.rule"].endswith("(PathPrefix(`/health`) || PathPrefix(`/mcp`) || Path(`/.well-known/oauth-protected-resource/mcp`))")
assert "middlewares" not in {
    key.rsplit(".", 1)[-1]: value
    for key, value in b.items()
    if key.startswith("traefik.http.routers.health-machine.")
}
assert "middlewares" not in {
    key.rsplit(".", 1)[-1]: value
    for key, value in b.items()
    if key.startswith("traefik.http.routers.health-browser-api.")
}
assert "HeaderRegexp(`X-API-Key`, `.+`)" in b["traefik.http.routers.health-api-key.rule"]
assert "middlewares" not in {
    key.rsplit(".", 1)[-1]: value
    for key, value in b.items()
    if key.startswith("traefik.http.routers.health-api-key.")
}
middleware = "health-access-chain" if browser_auth == "cloudflare" else "authentik-auth"
assert backend["environment"]["BROWSER_AUTH_MODE"] == browser_auth
assert b["traefik.http.routers.health-auth.rule"] == (
    "Host(`health.example.com`) && (Path(`/login`) || Path(`/setup`) || Path(`/auth/session`) || Path(`/auth/device`) || Path(`/logout`))"
), "health-auth must match exactly the five auth endpoints"
assert b["traefik.http.routers.health-auth.service"] == "health-backend"
assert b["traefik.http.routers.health-auth.middlewares"] == middleware
assert b["traefik.http.routers.health-auth.tls"] == "true"
assert int(b["traefik.http.routers.health-auth.priority"]) > int(f["traefik.http.routers.health-frontend-root.priority"])
assert int(b["traefik.http.routers.health-auth.priority"]) > int(f["traefik.http.routers.health-frontend-assets.priority"])
assert not any("health-legacy" in k for k in b), "the legacy Go UI routers must be gone"
assert b["traefik.http.middlewares.health-access-auth.forwardauth.address"] == "http://health-receiver:8080/_internal/cloudflare-access/verify"
assert b["traefik.http.middlewares.health-access-auth.forwardauth.authrequestheaders"] == "Cf-Access-Jwt-Assertion,Cookie"
assert b["traefik.http.middlewares.health-access-auth.forwardauth.trustforwardheader"] == "false"
assert b["traefik.http.middlewares.health-access-chain.chain.middlewares"] == "health-access-clear,health-access-auth"
# docker compose config escapes a literal "$" as "$$".
root = f["traefik.http.routers.health-frontend-root.rule"].replace("$$", "$")
assets = f["traefik.http.routers.health-frontend-assets.rule"]
assert f["traefik.http.routers.health-frontend-root.middlewares"] == middleware
assert f["traefik.http.routers.health-frontend-assets.middlewares"] == middleware
assert mode == "cutover"
assert f["traefik.enable"] == "true"
assert root == "Host(`health.example.com`) && " + SPA_PATHS + " && " + SPA_METHODS
assert assets == "Host(`health.example.com`) && PathPrefix(`/assets/`)"
PY
  HEALTH_IMAGE="$gate_image" HEALTH_RUNTIME_ENV_FILE="$tmp/runtime.env" \
    docker compose --env-file "$release" -f "$compose" config --format json > "$gate_rendered"
  python3 - "$gate_image" "$gate_rendered" <<'PY'
import json, sys

expected, path = sys.argv[1:]
with open(path, encoding="utf-8") as stream:
    config = json.load(stream)
actual = config["services"]["health-receiver"]["image"]
assert actual == expected, f"schema gate image override = {actual!r}, want {expected!r}"
PY
}

for auth in existing cloudflare; do
  assert_config cutover "$auth"
done

# An ordinary pair update must preserve the deployment's chosen auth mode.
"$resolver" --mode cutover --host health.example.com --output "$tmp/saved.env" --browser-auth cloudflare
"$resolver" --mode cutover --host health.example.com --output "$tmp/saved.env"
grep -qx "HEALTH_BROWSER_AUTH_MODE=cloudflare" "$tmp/saved.env"
grep -qx "HEALTH_BROWSER_MIDDLEWARE=health-access-chain" "$tmp/saved.env"
"$resolver" --mode cutover --host health.example.com --output "$tmp/saved.env" --browser-auth existing
grep -qx "HEALTH_BROWSER_AUTH_MODE=existing" "$tmp/saved.env"
if "$resolver" --mode cutover --host health.example.com --output "$tmp/invalid-auth.env" --browser-auth invalid >/dev/null 2>&1; then
  echo "invalid browser auth mode unexpectedly succeeded" >&2; exit 1
fi
printf "HEALTH_BROWSER_AUTH_MODE=invalid\n" > "$tmp/invalid-saved.env"
if "$resolver" --mode cutover --host health.example.com --output "$tmp/invalid-saved.env" >/dev/null 2>&1; then
  echo "invalid saved auth mode unexpectedly succeeded" >&2; exit 1
fi

# The rendered root rule must route every SPA path, and nothing else, to the frontend.
"$resolver" --mode cutover --host health.example.com --output "$tmp/routes.env"
python3 - "$tmp/routes.env" "$spa_paths" "$backend_paths" <<'PY'
import re, sys

rule = next(line.split("=", 1)[1].strip("'") for line in open(sys.argv[1], encoding="utf-8")
            if line.startswith("HEALTH_FRONTEND_ROOT_RULE=")).strip().strip("'")
exact = re.findall(r"\bPath\(`([^`]*)`\)", rule)
prefixes = re.findall(r"\bPathPrefix\(`([^`]*)`\)", rule)
regexps = [re.compile(r.replace("\\z", "\\Z")) for r in re.findall(r"\bPathRegexp\(`([^`]*)`\)", rule)]
def routed(path):
    return path in exact or any(path.startswith(p) for p in prefixes) or any(r.match(path) for r in regexps)
for path in sys.argv[2].split():
    assert routed(path), f"frontend root rule does not route {path}"
for path in sys.argv[3].split():
    assert not routed(path), f"frontend root rule unexpectedly routes {path}"
assert rule.endswith("&& (Method(`GET`) || Method(`HEAD`))"), "frontend root rule must be limited to GET/HEAD"
PY

# The backend runtime env path must survive in-place updates, so the release
# file works with docker compose and the schema gate as installed.
runtime_saved=$tmp/runtime-marker.env
echo "HEALTH_TEST_RUNTIME_MARKER=from-release-env" > "$runtime_saved"
"$resolver" --mode cutover --host health.example.com --output "$tmp/runtime-saved.env" --runtime-env "$runtime_saved"
grep -qx "HEALTH_RUNTIME_ENV_FILE=$runtime_saved" "$tmp/runtime-saved.env"
"$resolver" --mode cutover --host health.example.com --output "$tmp/runtime-saved.env"
grep -qx "HEALTH_RUNTIME_ENV_FILE=$runtime_saved" "$tmp/runtime-saved.env"
[ "$(grep -c '^HEALTH_RUNTIME_ENV_FILE=' "$tmp/runtime-saved.env")" = 1 ]
"$resolver" --mode cutover --host health.example.com --output "$tmp/runtime-saved.env" --runtime-env /srv/health/other.env
grep -qx "HEALTH_RUNTIME_ENV_FILE=/srv/health/other.env" "$tmp/runtime-saved.env"
"$resolver" --mode cutover --host health.example.com --output "$tmp/runtime-saved.env" --runtime-env "$runtime_saved"
# Without HEALTH_RUNTIME_ENV_FILE in the process environment, the release file alone selects the env file.
env -u HEALTH_RUNTIME_ENV_FILE docker compose --env-file "$tmp/runtime-saved.env" -f "$compose" config --format json > "$tmp/runtime-saved.json"
python3 - "$tmp/runtime-saved.json" <<'PY'
import json, sys
config = json.load(open(sys.argv[1], encoding="utf-8"))
environment = config["services"]["health-receiver"]["environment"]
assert environment.get("HEALTH_TEST_RUNTIME_MARKER") == "from-release-env", "backend did not load the release's runtime env file"
PY
printf "HEALTH_RUNTIME_ENV_FILE='%s'\n" "$runtime_saved" > "$tmp/runtime-quoted.env"
"$resolver" --mode cutover --host health.example.com --output "$tmp/runtime-quoted.env"
grep -qx "HEALTH_RUNTIME_ENV_FILE=$runtime_saved" "$tmp/runtime-quoted.env"
"$resolver" --mode cutover --host health.example.com --output "$tmp/runtime-absent.env"
if grep -q '^HEALTH_RUNTIME_ENV_FILE=' "$tmp/runtime-absent.env"; then
  echo "runtime env file unexpectedly written without a saved or explicit value" >&2; exit 1
fi
printf 'HEALTH_RUNTIME_ENV_FILE=/a.env\nHEALTH_RUNTIME_ENV_FILE=/b.env\n' > "$tmp/runtime-dup.env"
if "$resolver" --mode cutover --host health.example.com --output "$tmp/runtime-dup.env" >/dev/null 2>&1; then
  echo "duplicate saved runtime env file unexpectedly succeeded" >&2; exit 1
fi
printf 'HEALTH_RUNTIME_ENV_FILE=/srv/$(id).env\n' > "$tmp/runtime-unsafe.env"
if "$resolver" --mode cutover --host health.example.com --output "$tmp/runtime-unsafe.env" >/dev/null 2>&1; then
  echo "unsafe saved runtime env file unexpectedly succeeded" >&2; exit 1
fi
for bad in '' 'with space.env' '/srv/${HOME}.env'; do
  if "$resolver" --mode cutover --host health.example.com --output "$tmp/runtime-bad.env" --runtime-env "$bad" >/dev/null 2>&1; then
    echo "invalid --runtime-env '$bad' unexpectedly succeeded" >&2; exit 1
  fi
done

# canary and rollback are no longer supported: fail closed with a clear message.
for removed in canary rollback; do
  if "$resolver" --mode "$removed" --host health.example.com --output "$tmp/removed-$removed.env" 2>"$tmp/removed-$removed.err"; then
    echo "removed mode $removed unexpectedly succeeded" >&2; exit 1
  fi
  grep -q "no longer supported" "$tmp/removed-$removed.err"
  [ ! -e "$tmp/removed-$removed.env" ]
done
if "$resolver" --mode invalid --host health.example.com --output "$tmp/invalid.env" >/dev/null 2>&1; then
  echo "invalid mode unexpectedly succeeded" >&2
  exit 1
fi
if FAKE_FRONTEND_DIGEST=mutable "$resolver" --mode cutover --host health.example.com --output "$tmp/bad.env" >/dev/null 2>&1; then
  echo "invalid digest unexpectedly succeeded" >&2
  exit 1
fi
if FAKE_BACKEND_IMAGE=ghcr.io/example/other "$resolver" --mode cutover --host health.example.com --output "$tmp/wrong-image.env" >/dev/null 2>&1; then
  echo "unexpected backend repository unexpectedly succeeded" >&2
  exit 1
fi
if FAKE_ACTUAL_FRONTEND_REVISION=$backend_revision "$resolver" --mode cutover --host health.example.com --output "$tmp/mismatch.env" >/dev/null 2>&1; then
  echo "mismatched frontend revision unexpectedly succeeded" >&2
  exit 1
fi
if "$resolver" --mode cutover --host 'bad host' --output "$tmp/bad-host.env" >/dev/null 2>&1; then
  echo "invalid host unexpectedly succeeded" >&2
  exit 1
fi

echo "production routing config tests passed"

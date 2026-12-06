#!/bin/sh
set -eu

root=$(CDPATH= cd "$(dirname "$0")/.." && pwd)
compose=$root/deploy/production/health/docker-compose.yml
traefik_image=${TRAEFIK_IMAGE:-traefik:v3.6}
tmp=$(mktemp -d "${TMPDIR:-/tmp}/health-traefik-rules.XXXXXX")
name=health-traefik-rules-$$
owner_label=io.health-dashboard.traefik-rule-test
owner_token=$name

owned_container() {
  [ "$(docker container inspect --format "{{ index .Config.Labels \"$owner_label\" }}" "$name" 2>/dev/null || true)" = "$owner_token" ]
}

remove_owned_container() {
  if owned_container; then
    docker rm -f "$name" >/dev/null 2>&1 || true
  fi
}

cleanup() {
  remove_owned_container
  rm -rf "$tmp"
}
trap cleanup EXIT HUP INT TERM
: > "$tmp/runtime.env"

write_release() {
  mode=$1
  case "$mode" in
    canary)
      root_rule='Host(`health.example.com`) && (Path(`/`) || Path(`/sleep`) || Path(`/activity`) || Path(`/cardio`) || Path(`/recovery`) || Path(`/energy`) || Path(`/inbox`) || PathPrefix(`/inbox/`) || Path(`/settings`) || Path(`/admin`) || Path(`/metrics`) || PathRegexp(`^/metrics/[^/]+\z`)) && (Method(`GET`) || Method(`HEAD`)) && HeaderRegexp(`Cookie`, `(^|;[ ]*)health_frontend_canary=1(;|[ ]*$)`)'
      assets_rule='Host(`health.example.com`) && PathPrefix(`/assets/`) && HeaderRegexp(`Cookie`, `(^|;[ ]*)health_frontend_canary=1(;|[ ]*$)`)'
      ;;
    cutover)
      root_rule='Host(`health.example.com`) && (Path(`/`) || Path(`/sleep`) || Path(`/activity`) || Path(`/cardio`) || Path(`/recovery`) || Path(`/energy`) || Path(`/inbox`) || PathPrefix(`/inbox/`) || Path(`/settings`) || Path(`/admin`) || Path(`/metrics`) || PathRegexp(`^/metrics/[^/]+\z`)) && (Method(`GET`) || Method(`HEAD`))'
      assets_rule='Host(`health.example.com`) && PathPrefix(`/assets/`)'
      ;;
    *) exit 2 ;;
  esac
  {
    echo "HEALTH_BACKEND_IMAGE=example.invalid/backend@sha256:$(printf 'b%.0s' $(seq 1 64))"
    echo "HEALTH_FRONTEND_IMAGE=example.invalid/frontend@sha256:$(printf 'f%.0s' $(seq 1 64))"
    echo "HEALTH_HOST=health.example.com"
    echo "HEALTH_BROWSER_AUTH_MODE=$browser_auth"
    echo "HEALTH_BROWSER_MIDDLEWARE=$browser_middleware"
    echo "HEALTH_FRONTEND_TRAEFIK_ENABLED=true"
    printf "HEALTH_FRONTEND_ROOT_RULE='%s'\n" "$root_rule"
    printf "HEALTH_FRONTEND_ASSETS_RULE='%s'\n" "$assets_rule"
  } > "$tmp/release.env"
}

render_dynamic_config() {
  mode=$1
  write_release "$mode"
  HEALTH_RUNTIME_ENV_FILE="$tmp/runtime.env" docker compose \
    --env-file "$tmp/release.env" -f "$compose" config --format json > "$tmp/compose.json"
  python3 - "$tmp/compose.json" "$tmp/dynamic.yml" <<'PY'
import json, sys

source, target = sys.argv[1:]
with open(source, encoding="utf-8") as stream:
    compose = json.load(stream)

routers = {}
for service in compose["services"].values():
    labels = service.get("labels", {})
    if labels.get("traefik.enable") != "true":
        continue
    prefix = "traefik.http.routers."
    names = {key[len(prefix):].split(".", 1)[0] for key in labels if key.startswith(prefix)}
    for name in names:
        base = f"{prefix}{name}."
        router = {
            "rule": labels[base + "rule"],
            "service": labels[base + "service"],
            "entryPoints": ["https"],
            "tls": {},
        }
        if base + "priority" in labels:
            router["priority"] = int(labels[base + "priority"])
        middleware = labels.get(base + "middlewares")
        if middleware:
            router["middlewares"] = middleware.split(",")
        routers[name] = router

dynamic = {
    "http": {
        "routers": routers,
        "middlewares": {
            "authentik-auth": {
                "forwardAuth": {
                    "address": "http://127.0.0.1:9999/auth",
                    "trustForwardHeader": True,
                }
            },
            "health-legacy-root": {"replacePath": {"path": "/"}},
            "health-access-clear": {"headers": {"customRequestHeaders": {
                "X-authentik-username": "", "X-authentik-email": ""
            }}},
            "health-access-auth": {"forwardAuth": {
                "address": compose["services"]["health-receiver"]["labels"]["traefik.http.middlewares.health-access-auth.forwardauth.address"],
                "trustForwardHeader": False,
                "authRequestHeaders": ["Cf-Access-Jwt-Assertion", "Cookie"],
            }},
            "health-access-chain": {"chain": {"middlewares": ["health-access-clear", "health-access-auth"]}},
        },
        "services": {
            "health-backend": {"loadBalancer": {"servers": [{"url": "http://127.0.0.1:9001"}]}},
            "health-frontend": {"loadBalancer": {"servers": [{"url": "http://127.0.0.1:9002"}]}},
        },
    }
}
with open(target, "w", encoding="utf-8") as stream:
    json.dump(dynamic, stream)
PY
}

docker pull "$traefik_image" >/dev/null
for browser_auth in existing cloudflare; do
  if [ "$browser_auth" = cloudflare ]; then browser_middleware=health-access-chain; else browser_middleware=authentik-auth; fi
for mode in canary cutover; do
  render_dynamic_config "$mode"
  if docker container inspect "$name" >/dev/null 2>&1; then
    owned_container || {
      echo "refusing to replace unrelated container $name" >&2
      exit 1
    }
    remove_owned_container
  fi
  docker run -d --name "$name" \
    --label "$owner_label=$owner_token" \
    -p 127.0.0.1::8080 \
    -v "$tmp/dynamic.yml:/dynamic.yml:ro" \
    "$traefik_image" \
    --api.insecure=true \
    --entrypoints.https.address=:8443 \
    --providers.file.filename=/dynamic.yml >/dev/null

  address=$(docker port "$name" 8080/tcp | tail -n 1)
  attempt=0
  until curl --fail --silent "http://$address/api/rawdata" > "$tmp/rawdata.json" &&
    python3 - "$tmp/rawdata.json" <<'PY'
import json, sys
with open(sys.argv[1], encoding="utf-8") as stream:
    raw = json.load(stream)
raise SystemExit(0 if len(raw.get("routers", {})) >= 9 else 1)
PY
  do
    attempt=$((attempt + 1))
    [ "$attempt" -lt 30 ] || {
      docker logs "$name" >&2
      echo "Traefik API did not become ready for $mode" >&2
      exit 1
    }
    sleep 1
  done
  python3 - "$mode" "$browser_middleware" "$tmp/rawdata.json" <<'PY'
import json, sys

mode, browser_middleware, path = sys.argv[1:]
with open(path, encoding="utf-8") as stream:
    raw = json.load(stream)
errors = []
for kind in ("routers", "middlewares", "services"):
    for name, item in raw.get(kind, {}).items():
        errors.extend(f"{kind}.{name}: {error}" for error in item.get("errors", []))
if errors:
    raise SystemExit(f"{mode} Traefik configuration errors:\n" + "\n".join(errors))
expected = {
    "health-machine@file",
    "health-api-key@file",
    "health-telegram-webhook@file",
    "health-browser-api@file",
    "health-auth@file",
    "health-legacy@file",
    "health-legacy-root@file",
    "health-frontend-root@file",
    "health-frontend-assets@file",
}
missing = expected.difference(raw.get("routers", {}))
if missing:
    raise SystemExit(
        f"{mode} missing enabled routers: {sorted(missing)}; "
        f"loaded={sorted(raw.get('routers', {}))}"
    )
browser_api = raw["routers"]["health-browser-api@file"]
if browser_api.get("middlewares"):
    raise SystemExit("browser API must rely on backend credentials, not ForwardAuth")
auth = raw["routers"]["health-auth@file"]
if browser_middleware + "@file" not in auth.get("middlewares", []) or auth.get("service") != "health-backend@file":
    raise SystemExit("health-auth must route to the backend behind " + browser_middleware)
if auth.get("priority", 0) <= raw["routers"]["health-frontend-root@file"].get("priority", 0):
    raise SystemExit("health-auth must outrank the frontend root router")
for name in ("health-frontend-root@file", "health-frontend-assets@file"):
    if browser_middleware + "@file" not in raw["routers"][name].get("middlewares", []):
        raise SystemExit(f"{name} must remain protected by {browser_middleware}")
PY
  remove_owned_container
done
done

echo "production Traefik rule tests passed (existing and cloudflare browser auth)"

#!/bin/sh
# e2e test runner — runs Caddy in Docker, exercises every endpoint, checks results.
set -eu

TMP=$(mktemp -d /tmp/caddy-templates-e2e-XXXXXX)
SLUG=$(sed -n '1s/^[^:]*: //p' ./NOTICE)
IMAGE="${E2E_IMAGE:-${SLUG}:test}"
CONTAINER_NAME="caddytemplates-e2e-runner"
PASS=0
FAIL=0

cleanup() {
	docker rm -f "$CONTAINER_NAME" >/dev/null 2>&1 || true
	rm -rf "$TMP"
}
trap cleanup EXIT

# ── Create test Caddyfile ──────────────────────────────
cat > "$TMP/Caddyfile" << 'CADDY'
{
	templates {
		include /data/site/functions
		include /data/site/parts .tmpl
	}
}

:80 {
	root * /data/site
	templates {
		attach Route {http.request.uri.path}
	}
	file_server
}

:8081 {
	root * /data/site
	templates {
		between <% %>
	}
	file_server
}

:8082 {
	templates {
		root /data/site/renderroot
		render /thing.tpl
	}
}

:8083 {
	@route path_regexp re /blog/([^/]+)/([^/]+)
	handle @route {
		templates {
			attach Route {re}
			attach R0 {re.0}
			attach R1 {re.1}
			attach R2 {re.2}
		}
		respond "route0=[{{ index .Route 0 }}] r0=[{{ .R0 }}] r1=[{{ .R1 }}] r2=[{{ .R2 }}]"
	}
}
CADDY

# ── Start the container ────────────────────────────────
docker rm -f "$CONTAINER_NAME" >/dev/null 2>&1 || true

docker run -d --name "$CONTAINER_NAME" \
	-p "127.0.0.1:9090:80" \
	-p "127.0.0.1:9091:8081" \
	-p "127.0.0.1:9092:8082" \
	-p "127.0.0.1:9093:8083" \
	-e E2E_VAR=envval \
	-v "$PWD/test/e2e/fixtures/site:/data/site:ro" \
	-v "$TMP/Caddyfile:/etc/caddy/Caddyfile:ro" \
	"$IMAGE" run --config /etc/caddy/Caddyfile --adapter caddyfile >/dev/null 2>&1

# ── Wait for Caddy ─────────────────────────────────────
READY=0
for i in 1 2 3 4 5 6 7 8 9 10; do
	if curl -sf http://127.0.0.1:9090/index.html >/dev/null 2>&1; then
		echo "Caddy ready after ${i}s"
		READY=1
		break
	fi
	sleep 1
done

if [ "$READY" -eq 0 ]; then
	echo "FAIL: Caddy never answered on port 9090"
	docker logs "$CONTAINER_NAME" 2>&1 | tail -20 | sed 's/^/    /'
	FAIL=$((FAIL + 1))
	echo ""
	echo "=========================================="
	echo "  PASS: $PASS   FAIL: $FAIL"
	echo "=========================================="
	exit 1
fi

check() {
	local desc="$1" expected="$2" actual="$3"
	if echo "$actual" | grep -qiF "$expected"; then
		echo "  PASS: $desc"
		PASS=$((PASS + 1))
	else
		echo "  FAIL: $desc"
		echo "    expected to contain: $expected"
		echo "    got: $actual"
		FAIL=$((FAIL + 1))
	fi
}

# ── Version check ──────────────────────────────────────
echo ""
echo "=== Test 0: Caddy version ==="
want_caddy=$(awk '/caddyserver\/caddy\/v2/ {print $2}' go.mod)
got_caddy=$(docker run --rm --entrypoint /bin/caddy "$IMAGE" version 2>/dev/null)
case "$got_caddy" in
	*"$want_caddy"*) echo "  PASS: version $got_caddy"; PASS=$((PASS + 1)) ;;
	*) echo "  FAIL: version"; echo "    want $want_caddy got $got_caddy"; FAIL=$((FAIL + 1)) ;;
esac

# ── Validate ───────────────────────────────────────────
echo ""
echo "=== Test 1: config validation ==="
if docker run --rm --entrypoint /bin/caddy -v "$PWD/test/e2e/fixtures:/test:ro" "$IMAGE" \
	validate --config /test/Caddyfile --adapter caddyfile 2>&1 | grep -q 'Valid configuration'; then
	echo "  PASS: valid config accepted"; PASS=$((PASS + 1))
else
	echo "  FAIL: valid config rejected"; FAIL=$((FAIL + 1))
fi

if docker run --rm --entrypoint /bin/caddy -v "$PWD/test/e2e/fixtures:/test:ro" "$IMAGE" \
	validate --config /test/broken.caddyfile --adapter caddyfile >/dev/null 2>&1; then
	echo "  FAIL: broken config accepted"; FAIL=$((FAIL + 1))
else
	echo "  PASS: broken config rejected"; PASS=$((PASS + 1))
fi

# ── Core rendering ─────────────────────────────────────
echo ""
echo "=== Test 2: rendering ==="
RESP=$(curl -sf http://127.0.0.1:9090/index.html)
check "index hello world" 'hello world' "$RESP"

RESP=$(curl -sf http://127.0.0.1:9090/sprig.html)
check "sprig uppercase" 'HI' "$RESP"

RESP=$(curl -sf http://127.0.0.1:9090/include.html)
check "include snippet" 'SNIPPET' "$RESP"

RESP=$(curl -sf http://127.0.0.1:9090/humanize.html)
check "humanize" '83 MB' "$RESP"

RESP=$(curl -sf http://127.0.0.1:9090/env.html)
check "env var" 'envval' "$RESP"

RESP=$(curl -sf http://127.0.0.1:9090/placeholder.html)
check "placeholder" '/placeholder.html' "$RESP"

RESP=$(curl -sf http://127.0.0.1:9090/ph.html)
check "ph alias" '/ph.html' "$RESP"

RESP=$(curl -sf http://127.0.0.1:9090/maybe.html)
check "maybe" 'done' "$RESP"

RESP=$(curl -sf http://127.0.0.1:9090/fileexists.html)
check "fileexists" 'true|false' "$RESP"

RESP=$(curl -sf http://127.0.0.1:9090/readfile.html)
check "readfile" 'SNIPPET' "$RESP"

RESP=$(curl -sf http://127.0.0.1:9090/listfiles.html)
check "listfiles" '[a.txt b.txt]' "$RESP"

RESP=$(curl -sf http://127.0.0.1:9090/filestat.html)
check "filestat" 'index.html' "$RESP"

RESP=$(curl -sf http://127.0.0.1:9090/striphtml.html)
check "striphtml" 'x' "$RESP"

RESP=$(curl -sf http://127.0.0.1:9090/pathescape.html)
check "pathescape" 'a%20b' "$RESP"

RESP=$(curl -sf http://127.0.0.1:9090/markdown.html)
check "markdown" '<h1 id="hi">Hi</h1>' "$RESP"

RESP=$(curl -sf http://127.0.0.1:9090/httpinc.html)
check "httpinclude" 'SNIPPET' "$RESP"

RESP=$(curl -sf http://127.0.0.1:9090/importer.html)
check "importer" 'IMPORTED' "$RESP"

RESP=$(curl -sf http://127.0.0.1:9090/globimport.html)
check "globimport" 'BASE-OTHER' "$RESP"

RESP=$(curl -sf http://127.0.0.1:9090/attach.html)
check "attach" 'attached:/attach.html' "$RESP"

# ── Render root ────────────────────────────────────────
echo ""
echo "=== Test 3: render root ==="
RESP=$(curl -sf http://127.0.0.1:9092/anything)
check "render thing.tpl" 'RENDERED:page' "$RESP"

# ── Attach with regex captures ─────────────────────────
echo ""
echo "=== Test 4: attach regex captures ==="
RESP=$(curl -sf http://127.0.0.1:9093/blog/hello/2026)
check "attach route" 'route0=[/blog/hello/2026] r0=[/blog/hello/2026] r1=[hello] r2=[2026]' "$RESP"

# ── Front matter ───────────────────────────────────────
echo ""
echo "=== Test 5: front matter ==="
RESP=$(curl -sf http://127.0.0.1:9090/frontmatter.html)
check "fm-yaml" 'Hello|Body here' "$RESP"

RESP=$(curl -sf http://127.0.0.1:9090/fm-toml.html)
check "fm-toml" 'Toml|TomlBody' "$RESP"

RESP=$(curl -sf http://127.0.0.1:9090/fm-json.html)
check "fm-json" 'Json|JsonBody' "$RESP"

# ── Serialization ──────────────────────────────────────
echo ""
echo "=== Test 6: serialization ==="
RESP=$(curl -sf http://127.0.0.1:9090/json.html)
check "to-json" '{"a":1}' "$RESP"

RESP=$(curl -sf http://127.0.0.1:9090/fromjson.html)
check "from-json" '1' "$RESP"

RESP=$(curl -sf http://127.0.0.1:9090/yaml.html)
check "to-yaml" 'a: 1' "$RESP"

RESP=$(curl -sf http://127.0.0.1:9090/fromyaml.html)
check "from-yaml" '1' "$RESP"

# ── MIME types ─────────────────────────────────────────
echo ""
echo "=== Test 7: MIME types ==="
RESP=$(curl -sf http://127.0.0.1:9090/plain.txt)
check "text/plain" 'plain' "$RESP"

# ── Content-length ─────────────────────────────────────
echo ""
echo "=== Test 8: content-length ==="
CLEN=$(curl -s -D - -o /dev/null "http://127.0.0.1:9090/index.html" | grep -i '^Content-Length:' | tr -d '\r' | sed 's/[^0-9]//g')
check "content length 11" '11' "$CLEN"

# ── Components ─────────────────────────────────────────
echo ""
echo "=== Test 9: components ==="
RESP=$(curl -sf http://127.0.0.1:9090/component.html)
check "component" '[Title|Body]' "$RESP"

RESP=$(curl -sf http://127.0.0.1:9090/ns.html)
check "namespace" 'admin:X' "$RESP"

RESP=$(curl -sf http://127.0.0.1:9090/ret.html)
check "return" 'Hi:There' "$RESP"

RESP=$(curl -sf http://127.0.0.1:9090/part.html)
check "part-tmpl" 'PART:hi' "$RESP"

# ── Response aborting ──────────────────────────────────
echo ""
echo "=== Test 10: response ==="
RESP=$(curl -s -i "http://127.0.0.1:9090/header.html")
check "header sets X-E2E" 'X-E2E: yes' "$RESP"

RESP=$(curl -s -o /dev/null -w '%{http_code}' "http://127.0.0.1:9090/redirect.html")
check "redirect status" '301' "$RESP"

RESP=$(curl -s -o /dev/null -w '%{redirect_url}' "http://127.0.0.1:9090/redirect.html")
check "redirect location" 'target' "$RESP"

RESP=$(curl -s -i "http://127.0.0.1:9090/respond.html")
check "respond sets Retry-After" 'Retry-After: 30' "$RESP"

RESP=$(curl -s -o /dev/null -w '%{http_code}' "http://127.0.0.1:9090/httperror.html")
check "httperror status" '404' "$RESP"

# ── Errors ─────────────────────────────────────────────
echo ""
echo "=== Test 11: errors ==="
RESP=$(curl -s -o /dev/null -w '%{http_code}' "http://127.0.0.1:9090/missing.html")
check "missing function returns 500" '500' "$RESP"

RESP=$(curl -s -o /dev/null -w '%{http_code}' "http://127.0.0.1:9090/nope.html")
check "not found returns 404" '404' "$RESP"

# ── MIME gating ────────────────────────────────────────
echo ""
echo "=== Test 12: MIME gating ==="
RESP=$(curl -sf http://127.0.0.1:9090/data.json)
check "json not rendered" '{{"not rendered"}}' "$RESP"

# ── Custom delimiters ──────────────────────────────────
echo ""
echo "=== Test 13: custom delimiters ==="
RESP=$(curl -sf -H 'Host: localhost:9091' http://127.0.0.1:9091/delim.html)
check "custom delimiters" 'custom' "$RESP"

# ── Summary ────────────────────────────────────────────
echo ""
echo "=========================================="
echo "  PASS: $PASS   FAIL: $FAIL"
echo "=========================================="

[ "$FAIL" -eq 0 ]

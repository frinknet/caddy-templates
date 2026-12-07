#!/bin/sh
# End-to-end test for the caddy-templates plugin.
#
# Runs the image built by ./build.sh (caddy-templates:test) with the Caddyfile
# and document root under test/e2e/fixtures/, publishes the fixture ports on the
# host, and compares exact response bytes and statuses with curl. It also checks
# that the image resolves the same Caddy version as go.mod and that caddy
# validate accepts the good config and rejects a broken one.
#
# The harness never builds the image; run ./build.sh first.
set -u

cd "$(dirname "$0")/.."

IMG=${IMG:-caddy-templates:test}
NAME=caddy-templates-e2e
P1=8080
P2=8081
P3=8082
P4=8083
BASE1="http://127.0.0.1:${P1}"
BASE2="http://127.0.0.1:${P2}"
BASE3="http://127.0.0.1:${P3}"
BASE4="http://127.0.0.1:${P4}"
FIX="$PWD/test/e2e/fixtures"
BODY=/tmp/caddy-templates-e2e-body
HDR=/tmp/caddy-templates-e2e-hdr

cleanup() {
	docker rm -f "$NAME" >/dev/null 2>&1 || true
	rm -f "$BODY" "$HDR"
}
trap cleanup EXIT

pass=0
fail=0
ok()  { printf 'ok   %-22s %s\n' "$1" "$2"; pass=$((pass + 1)); }
bad() { printf 'FAIL %-22s %s\n' "$1" "$2"; fail=$((fail + 1)); }

# req <name> <want-status> <want-body> <path> [port]
req() {
	name=$1; want=$2; wantbody=$3; path=$4; port=${5:-$P1}
	got=$(curl -s -o "$BODY" -w '%{http_code}' "http://127.0.0.1:${port}${path}")
	body=$(cat "$BODY")
	if [ "$got" = "$want" ] && [ "$body" = "$wantbody" ]; then
		ok "$name" "$got"
	else
		bad "$name" "want $want [$wantbody] got $got [$body]"
	fi
}

# reqh <name> <want-status> <header-name> <want-header-value> <want-body> <path>
reqh() {
	name=$1; want=$2; hname=$3; hwant=$4; wantbody=$5; path=$6
	got=$(curl -s -D "$HDR" -o "$BODY" -w '%{http_code}' "http://127.0.0.1:${P1}${path}")
	body=$(cat "$BODY")
	hgot=$(grep -i "^${hname}:" "$HDR" | tr -d '\r' | sed "s/^[^:]*: *//")
	if [ "$got" = "$want" ] && [ "$body" = "$wantbody" ] && [ "$hgot" = "$hwant" ]; then
		ok "$name" "$got"
	else
		bad "$name" "want $want [$wantbody] $hname=$hwant got $got [$body] $hname=$hgot"
	fi
}

echo "e2e: image ${IMG}"
docker image inspect "$IMG" >/dev/null 2>&1 || {
	echo "e2e: image ${IMG} not found; run ./build.sh first" >&2
	exit 1
}

# version: the image must resolve the same Caddy version as go.mod
echo "e2e: version"
want_caddy=$(awk '/caddyserver\/caddy\/v2/ {print $2}' go.mod)
got_caddy=$(docker run --rm --entrypoint /bin/caddy "$IMG" version 2>/dev/null)
case "$got_caddy" in
	*"$want_caddy"*) ok version "$got_caddy" ;;
	*) bad version "want $want_caddy got $got_caddy" ;;
esac

# validate: good config accepted, broken config rejected
echo "e2e: validate"
if docker run --rm --entrypoint /bin/caddy -v "$FIX:/test:ro" "$IMG" \
	validate --config /test/Caddyfile --adapter caddyfile 2>&1 | grep -q 'Valid configuration'; then
	ok validate "valid"
else
	bad validate "valid config rejected"
fi
if docker run --rm --entrypoint /bin/caddy -v "$FIX:/test:ro" "$IMG" \
	validate --config /test/broken.caddyfile --adapter caddyfile >/dev/null 2>&1; then
	bad validate "broken config accepted"
else
	ok validate "broken rejected"
fi

# start the container
echo "e2e: starting container"
docker rm -f "$NAME" >/dev/null 2>&1 || true
docker run -d --name "$NAME" \
-p "127.0.0.1:${P1}:${P1}" \
-p "127.0.0.1:${P2}:${P2}" \
-p "127.0.0.1:${P3}:${P3}" \
-p "127.0.0.1:${P4}:${P4}" \
	-e E2E_VAR=envval \
	-v "$FIX:/test:ro" \
	"$IMG" run --config /test/Caddyfile --adapter caddyfile >/dev/null

echo "e2e: waiting for server"
i=0
while [ "$i" -lt 60 ]; do
	if curl -s -o /dev/null "${BASE1}/index.html"; then break; fi
	i=$((i + 1))
	sleep 1
done
if [ "$i" -ge 60 ]; then
	echo "e2e: server did not come up" >&2
	docker logs "$NAME" >&2 || true
	exit 1
fi

# core rendering
echo "e2e: rendering"
req index        200 'hello world'      /index.html
req sprig        200 'HI'                 /sprig.html
req include      200 'SNIPPET'            /include.html
req humanize     200 '83 MB'              /humanize.html
req env          200 'envval'             /env.html
req placeholder  200 '/placeholder.html'  /placeholder.html
req ph           200 '/ph.html'           /ph.html
req maybe        200 'done'               /maybe.html
req fileexists   200 'true|false'         /fileexists.html
req readfile     200 'SNIPPET'            /readfile.html
req listfiles    200 '[a.txt b.txt]'      /listfiles.html
req filestat     200 'index.html'         /filestat.html
req striphtml    200 'x'                  /striphtml.html
req pathescape   200 'a%20b'              /pathescape.html
req markdown     200 '<h1 id="hi">Hi</h1>' /markdown.html
req httpinclude  200 'SNIPPET'            /httpinc.html
req importer     200 'IMPORTED'           /importer.html
req globimport   200 'BASE-OTHER'         /globimport.html
req attach       200 'attached:/attach.html' /attach.html
req render       200 'RENDERED:page'      /anything "$P3"
req attach-re    200 'route0=[/blog/hello/2026] r0=[/blog/hello/2026] r1=[hello] r2=[2026]' /blog/hello/2026 "$P4"

# front matter in all three formats
echo "e2e: front matter"
req fm-yaml      200 'Hello|Body here'    /frontmatter.html
req fm-toml      200 'Toml|TomlBody'      /fm-toml.html
req fm-json      200 'Json|JsonBody'      /fm-json.html

# to/from YAML and JSON
echo "e2e: serialization"
req to-json      200 '{"a":1}'            /json.html
req from-json    200 '1'                  /fromjson.html
req to-yaml      200 'a: 1'               /yaml.html
req from-yaml    200 '1'                  /fromyaml.html

# text/plain is rendered too
echo "e2e: mime types"
req text-plain   200 'plain'              /plain.txt

# GET reports the rendered length, not the template length
echo "e2e: content-length"
clen=$(curl -s -D - -o /dev/null "${BASE1}/index.html" | grep -i '^Content-Length:' | tr -d '\r' | sed 's/[^0-9]//g')
if [ "$clen" = 11 ]; then ok get-length '11'; else bad get-length "want 11 got $clen"; fi

# components and function directories
echo "e2e: components"
req component    200 '[Title|Body]'       /component.html
req namespace    200 'admin:X'            /ns.html
req return       200 'Hi:There'           /ret.html
req part-tmpl    200 'PART:hi'            /part.html

# response-aborting functions
echo "e2e: response"
reqh header      200 'X-E2E' 'yes' 'BODY' /header.html
req  redirect    301 ''                   /redirect.html
curl -s -o /dev/null -w '%{redirect_url}' "${BASE1}/redirect.html" | grep -q '/target$' \
	&& ok redirect-location 'Location /target' || bad redirect-location 'missing Location /target'
reqh respond     429 'Retry-After' '30' '' /respond.html
req  httperror   404 ''                   /httperror.html

# errors
echo "e2e: errors"
got=$(curl -s -o "$BODY" -w '%{http_code}' "${BASE1}/missing.html")
if [ "$got" = 500 ]; then
	ok missing-function "500"
else
	bad missing-function "want 500, got $got [$(cat "$BODY")]"
fi
req notfound     404 ''                   /nope.html

# mime gating: application/json is not rendered
echo "e2e: mime gating"
req json-gate    200 '{{"not rendered"}}' /data.json

# custom delimiters on the second site
echo "e2e: delimiters"
req custom-delim 200 'custom'             /delim.html "$P2"

echo "e2e: ${pass} passed, ${fail} failed"
[ "$fail" -eq 0 ]
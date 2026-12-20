#!/usr/bin/env bash
# covers:
# relic package setup --write, then the real clients with only what it wrote
# and printed, from contexts that trust the TLS proxy's authority
# (--ca-file). go, set up from an address with a port, reads its .netrc
# machine host:port; pip, twine and Poetry trust the authority from their
# own configuration, with the system's trust store left out; npm, pnpm, Yarn 3
# and Yarn 4 trust it once the printed line has run, next to a registry they
# trusted before, and Yarn 3 works in other projects without it; Poetry, for a repository named pypi, keeps its
# credentials off Poetry's PyPI name.
source "$(dirname "$0")/lib.sh"
if [[ -z "${SCENARIO_TLS_URL:-}" || -z "${SCENARIO_USER:-}" || ! -f "${TLS_CA:-}" ]] ||
  ! command -v relic >/dev/null || ! command -v go >/dev/null || ! command -v npm >/dev/null ||
  ! command -v poetry >/dev/null || ! command -v twine >/dev/null; then
  echo "skipped: SCENARIO_TLS_URL/SCENARIO_USER/TLS_CA, relic, go, npm, poetry or twine missing" >&2
  exit 0
fi
GO=relic-scenario-setup-go
NPM=relic-scenario-setup-npm
PYPI=pypi
ALL=("$GO" "$NPM" "$PYPI")
for r in "${ALL[@]}"; do delete_repo "$r"; done
cat >repos.json <<JSON
[{"key":"$GO","rclass":"local","packageType":"go"},
 {"key":"$NPM","rclass":"local","packageType":"npm"},
 {"key":"$PYPI","rclass":"local","packageType":"pypi"}]
JSON
jf rt rc repos.json
trap 'for r in "${ALL[@]}"; do delete_repo "$r"; done; rm -rf "$WORK"' EXIT
unset RELIC_URL RELIC_TOKEN NODE_USE_SYSTEM_CA
export JFROG_CLI_HOME_DIR="${JFROG_CLI_HOME_DIR:-$HOME/.jfrog}"
export HOME="$WORK/home" RELIC_CONFIG="$WORK/relic.yaml"
export GOPATH="$WORK/gopath" GOCACHE="$WORK/gocache" GOFLAGS=-modcacherw GOTOOLCHAIN=local
unset GOPROXY GONOSUMDB GOPRIVATE GONOPROXY GOINSECURE GOSUMDB
mkdir -p "$HOME"
host=${SCENARIO_TLS_URL#https://}
host=${host%%/*}
server="https://$host:443"
# A trust store without the proxy's authority, for the clients that must
# take it from what setup wrote.
mkdir -p "$WORK/no-ca"
cp /usr/share/ca-certificates/mozilla/ISRG_Root_X1.crt "$WORK/no-ca/bundle.pem"
without_system_trust() { SSL_CERT_FILE="$WORK/no-ca/bundle.pem" SSL_CERT_DIR="$WORK/no-ca" "$@"; }

login() { # login <url> <context>
  printf '%s\n' "$SCENARIO_PASSWORD" |
    relic auth login "$1" --context "$2" --user "$SCENARIO_USER" --password-stdin --ca-file "$TLS_CA" >/dev/null
}

step "go: setup writes a .netrc machine with the port, and go get authenticates with it"
mkdir -p "mod/relic.test/setup@v1.0.0"
printf 'module relic.test/setup\n\ngo 1.21\n' >"mod/relic.test/setup@v1.0.0/go.mod"
printf 'package setup\n\nfunc Hello() string { return "hello from setup" }\n' >"mod/relic.test/setup@v1.0.0/setup.go"
(cd mod && zip -qrD ../v1.0.0.zip "relic.test/setup@v1.0.0")
printf '{"Version":"v1.0.0","Time":"2026-01-01T00:00:00Z"}' >v1.0.0.info
for f in v1.0.0.mod v1.0.0.info v1.0.0.zip; do
  src=$f
  [[ $f == v1.0.0.mod ]] && src="mod/relic.test/setup@v1.0.0/go.mod"
  curl -sf -u "$SCENARIO_USER:$SCENARIO_PASSWORD" -T "$src" "$SCENARIO_TLS_URL/go/$GO/relic.test/setup/@v/$f" >/dev/null
done
login "$server" ported
relic package setup go "$GO" --private 'relic.test/*' --write
grep -q "^machine $host:443 " "$HOME/.netrc"
go env GOPROXY GONOSUMDB
mkdir goapp && cd goapp
printf 'module relic.test/goapp\n\ngo 1.21\n' >go.mod
printf 'package main\n\nimport (\n\t"fmt"\n\n\t"relic.test/setup"\n)\n\nfunc main() { fmt.Println(setup.Hello()) }\n' >main.go
go get relic.test/setup@v1.0.0
[[ "$(go run .)" == "hello from setup" ]]
cd ..

step "Poetry for a repository named pypi: its own name, the printed source add and publish -r work"
login "$SCENARIO_TLS_URL" plain
relic package setup poetry "$PYPI" --write | tee poetry-setup.txt
grep -q "poetry publish -r relic-pypi" poetry-setup.txt
poetry config repositories.relic-pypi | output_matches "/pypi/$PYPI"
if grep -q 'http-basic.pypi\]' "$HOME/.config/pypoetry/auth.toml" 2>/dev/null ||
  poetry config http-basic.pypi >/dev/null 2>&1; then
  echo "setup stored credentials under Poetry's pypi name" >&2
  exit 1
fi
poetry new -q relic-setup-demo
cd relic-setup-demo
sed -n 's/^For dependencies: //p' ../poetry-setup.txt | sh
grep -q 'name = "relic-pypi"' pyproject.toml
poetry build -q
without_system_trust poetry publish -r relic-pypi
cd ..
jf rt s "$PYPI/*relic_setup_demo-0.1.0*" | jq -e 'length >= 1' >/dev/null

step "twine: setup writes ca_cert to ~/.pypirc; upload trusts it without the system store"
relic package setup twine "$PYPI" --write
grep -q '^ca_cert = ' "$HOME/.pypirc"
(cd relic-setup-demo && poetry version -q 0.2.0 && poetry build -q)
without_system_trust twine upload -r "$PYPI" relic-setup-demo/dist/*0.2.0*

step "pip: setup writes cert to pip.conf; a download trusts it without the system store"
relic package setup pip "$PYPI" --write
python3 -m venv venv
without_system_trust venv/bin/pip download -q --no-deps --no-cache-dir -d dl relic-setup-demo==0.2.0
ls dl | output_matches 'relic_setup_demo-0.2.0'

step "npm: refuses the authority before setup; with the variable setup prints, publish and install trust it, and npmjs.org still works"
if npm ping --registry="$SCENARIO_TLS_URL/npm/$NPM/" --fetch-retries=0 >npm-untrusted.txt 2>&1; then
  echo "npm trusted the authority before setup" >&2
  exit 1
fi
grep -Eq 'SELF_SIGNED|UNABLE_TO|unable to (get|verify)' npm-untrusted.txt
relic package setup npm "$NPM" --write | tee npm-setup.txt
eval "$(grep '^export NODE_EXTRA_CA_CERTS=' npm-setup.txt)"
mkdir npmpkg && cd npmpkg
printf '{"name":"relic-setup-demo","version":"1.0.0","main":"index.js"}\n' >package.json
printf 'module.exports = "hello from setup";\n' >index.js
npm publish
cd ..
mkdir npmapp && cd npmapp
npm init -y >/dev/null
npm install relic-setup-demo@1.0.0
[[ "$(node -p 'require("relic-setup-demo")')" == "hello from setup" ]]
[[ "$(npm view is-number@7.0.0 version --registry=https://registry.npmjs.org/)" == "7.0.0" ]]
cd ..

step "npm, pnpm and Yarn: a registry with a certificate authority of its own still works after setup"
mkdir company && cd company
openssl req -x509 -newkey rsa:2048 -nodes -keyout ca.key -out ca.pem -days 2 -subj /CN=company 2>/dev/null
openssl req -newkey rsa:2048 -nodes -keyout server.key -out server.csr -subj /CN=localhost 2>/dev/null
printf 'subjectAltName=DNS:localhost\nextendedKeyUsage=serverAuth\n' >names
openssl x509 -req -in server.csr -CA ca.pem -CAkey ca.key -CAcreateserial -days 2 -extfile names -out server.pem 2>/dev/null
mkdir package && echo '{"name":"@company/lib","version":"1.0.0"}' >package/package.json
(cd package && npm pack --silent --pack-destination ..)
cat >server.mjs <<'JS'
import https from 'node:https'
import fs from 'node:fs'
import crypto from 'node:crypto'
const archive = fs.readFileSync('company-lib-1.0.0.tgz')
const integrity = 'sha512-' + crypto.createHash('sha512').update(archive).digest('base64')
const server = https.createServer({ key: fs.readFileSync('server.key'), cert: fs.readFileSync('server.pem') }, (request, response) => {
  if (request.url.endsWith('.tgz')) return response.end(archive)
  const tarball = `https://localhost:${server.address().port}/@company/lib/-/lib-1.0.0.tgz`
  const time = '2020-01-01T00:00:00.000Z'
  response.setHeader('content-type', 'application/json')
  response.end(JSON.stringify({
    name: '@company/lib', 'dist-tags': { latest: '1.0.0' }, time: { created: time, modified: time, '1.0.0': time },
    versions: { '1.0.0': { name: '@company/lib', version: '1.0.0', dist: { tarball, integrity } } }
  }))
})
server.listen(0, () => fs.writeFileSync('port', String(server.address().port)))
JS
node server.mjs &
company_server=$!
trap 'kill "$company_server"; for r in "${ALL[@]}"; do delete_repo "$r"; done; rm -rf "$WORK"' EXIT
for _ in $(seq 50); do [[ -s port ]] && break; sleep 0.1; done
company="https://localhost:$(cat port)/"
printf %s "$(cat ca.pem)" >extra.pem
export NODE_EXTRA_CA_CERTS="$PWD/extra.pem"
cd ..
npm install --silent --no-save --prefix yarn3 @yarnpkg/cli-dist@3.8.7 --registry=https://registry.npmjs.org/
yarn3="$PWD/yarn3/node_modules/@yarnpkg/cli-dist/bin/yarn.js"

project() { # project <dir>
  mkdir "$1"
  echo '{"name":"app","private":true,"dependencies":{"relic-setup-demo":"1.0.0","@company/lib":"1.0.0"}}' >"$1/package.json"
  echo "@company:registry=$company" >"$1/.npmrc"
  printf 'nodeLinker: node-modules\nnpmScopes:\n  company:\n    npmRegistryServer: "%s"\n' "${company%/}" >"$1/.yarnrc.yml"
  touch "$1/yarn.lock"
}
installed() { # installed <dir>
  [[ -f "$1/node_modules/relic-setup-demo/package.json" && -f "$1/node_modules/@company/lib/package.json" ]]
}

relic package setup npm "$NPM" --write | tee npm-setup.txt
eval "$(grep -E '^(echo \| cat|export NODE_EXTRA_CA_CERTS=)' npm-setup.txt)"
project with-npm
(cd with-npm && rm yarn.lock .yarnrc.yml && npm install)
installed with-npm

relic package setup pnpm "$NPM" --write
project with-pnpm
(cd with-pnpm && rm yarn.lock .yarnrc.yml && pnpm install --no-frozen-lockfile)
installed with-pnpm

relic package setup yarn "$NPM" --write
mkdir other-project && echo '{"name":"other","private":true}' >other-project/package.json && touch other-project/yarn.lock
(cd other-project && unset NODE_EXTRA_CA_CERTS && YARN_ENABLE_IMMUTABLE_INSTALLS=0 node "$yarn3" install)
project with-yarn3
(cd with-yarn3 && YARN_ENABLE_IMMUTABLE_INSTALLS=0 node "$yarn3" install)
installed with-yarn3
project with-yarn4
echo 'npmMinimalAgeGate: 0' >>with-yarn4/.yarnrc.yml
(cd with-yarn4 && YARN_ENABLE_IMMUTABLE_INSTALLS=0 yarn install)
installed with-yarn4

#!/bin/bash
# Build personad and install it on every machine of the config (docs/operations/config.md); (re)start the hub on its machine.
#   ./scripts/deploy/deploy.sh                 # all machines
#   ./scripts/deploy/deploy.sh <hub machine>   # only the hub
#   ./scripts/deploy/deploy.sh <machine id>    # only one machine (node binary; the hub restarts its connection)
#   ./scripts/deploy/deploy.sh web             # only the web client (web/, docs/web/web.md): no restart
# The checkout must contain the remote's default branch (it fetches it first), else nothing is deployed;
# PERSONA_DEPLOY_ANY_COMMIT=1 skips the check.
# Who may open the hub's admin UI (docs/operations/admin.md): --admin-access <loopback|lan|cidrs|any> [--admin-cidrs a,b] (or
# PERSONA_ADMIN_ACCESS / PERSONA_ADMIN_CIDRS) sets it on the hub; without them a hub that never had one chosen asks on
# a terminal, else keeps the default (lan) and says so.
set -euo pipefail
cd "$(dirname "$0")/../.."
# All callers, including remote build computers, serialize against the hub's lock.
if [ "${PERSONA_OPERATION_DEPLOY_LOCKED:-}" != 1 ]; then
  exec python3 scripts/operations/operation_lock.py deploy -- bash "$PWD/scripts/deploy/deploy.sh" "$@"
fi
# Shared default-branch resolution and detached-worktree helper; sourcing it keeps this script and out-of-tree build
# orchestration from hardcoding master (#1064, #2361).
# shellcheck source=scripts/deploy/default-branch.sh
source "$PWD/scripts/deploy/default-branch.sh"
# Normalize caller overrides before reading deployment options; never print their values.
eval "$(python3 scripts/persona_identity.py --env)"
# The question, its explanations and their language catalog live in install.sh (the public installer asks the same).
eval "$(sed -n -e '/^# >>> install language/,/^# <<< install language/p' \
  -e '/^# >>> admin access/,/^# <<< admin access/p' scripts/deploy/install.sh)"
INSTALL_LANG=$(install_language)
ADMIN_ACCESS="${PERSONA_ADMIN_ACCESS:-}"
ADMIN_CIDRS="${PERSONA_ADMIN_CIDRS:-}"
ARGS=()
while [ $# -gt 0 ]; do
  case "$1" in
    --admin-access)
      [ $# -ge 2 ] || { echo "--admin-access needs a value" >&2; exit 2; }
      ADMIN_ACCESS="$2"; shift ;;
    --admin-access=*) ADMIN_ACCESS="${1#*=}" ;;
    --admin-cidrs)
      [ $# -ge 2 ] || { echo "--admin-cidrs needs a value" >&2; exit 2; }
      ADMIN_CIDRS="$2"; shift ;;
    --admin-cidrs=*) ADMIN_CIDRS="${1#*=}" ;;
    *) ARGS+=("$1") ;;
  esac
  shift
done
if [ -n "$ADMIN_ACCESS" ] && ! admin_access_valid "$ADMIN_ACCESS" "$ADMIN_CIDRS"; then
  echo "--admin-access must be loopback, lan, cidrs (with --admin-cidrs a,b) or any" >&2
  exit 2
fi
set -- ${ARGS[@]+"${ARGS[@]}"}
# Only from a checkout that has everything already on the default branch: a hub or web deploy from an older branch
# puts back what other people deployed since (docs/lessons/server.md "Deploying from a stale branch").
# PERSONA_DEPLOY_ANY_COMMIT=1 deploys anyway, e.g. to roll back on purpose.
# The default branch is the remote's current one (remote symref, else the clone's possibly-stale origin/HEAD, else
# master), validated and fetched as refs/heads/<name>; persona_default_branch / persona_fetch_default_branch in
# default-branch.sh hold that logic and are shared with build orchestration.
if [ -z "${PERSONA_DEPLOY_ANY_COMMIT:-}" ]; then
  DEFAULT_BRANCH=$(persona_default_branch)
  if ! persona_fetch_default_branch "$DEFAULT_BRANCH" 2>/dev/null; then
    echo "deploy: could not fetch origin/$DEFAULT_BRANCH to check this checkout is up to date; PERSONA_DEPLOY_ANY_COMMIT=1 deploys anyway" >&2
    exit 2
  fi
  if ! git merge-base --is-ancestor FETCH_HEAD HEAD; then
    echo "deploy: this checkout ($(git rev-parse --short HEAD)) is missing commits on origin/$DEFAULT_BRANCH ($(git rev-parse --short FETCH_HEAD))." >&2
    echo "  Deploying it would undo what was deployed from them: merge origin/$DEFAULT_BRANCH in or rebase onto it (or deploy from a fresh" >&2
    echo "  'git worktree add --detach <dir> origin/$DEFAULT_BRANCH'); PERSONA_DEPLOY_ANY_COMMIT=1 deploys it anyway." >&2
    exit 2
  fi
fi
_env=$(python3 scripts/persona_config.py env) || exit $?
eval "$_env"; unset _env
cd server
# Straight from the default branch, for when a change cannot wait for a release: the build number is the build time
# (UTC), so an older release never replaces it and the next release does (docs/operations/hub-update.md "Direct deploys").
BUILD="$(date -u +%Y%m%d%H%M)"
# The nearest vX.Y.Z tag names it, a lightweight one too (a GitHub release's tag is one; plain `git describe` counts
# annotated tags only, so builds after v0.4.0 read v0.3.1-…, #7201); testflight/<build> and other tags never do.
VERSION="$(git describe --tags --match 'v[0-9]*' --always --dirty 2>/dev/null || echo dev)-$BUILD"
TARGETS=("$@")
[ ${#TARGETS[@]} -eq 0 ] && read -ra TARGETS <<< "$PERSONA_MACHINES"
HUB="$PERSONA_HUB_MACHINE"
# machine <id> <field>: a field of a machine in the config (ssh host, os, arch, hostnames, via).
field() { python3 ../scripts/persona_config.py machine "$1" | python3 -c "import json,sys;v=json.load(sys.stdin).get('$2','');print(' '.join(v) if isinstance(v,list) else v)"; }
state_root() { python3 ../scripts/persona_identity.py --service "${1:-hub}" --prepare; }
state_prefix() { python3 ../scripts/persona_identity.py --service "${1:-hub}" --prepare --prefix -; }
remote_state() {
  local host=$1 command=$2 role=${3:-hub}
  ssh -o ConnectTimeout=10 "$host" "$(state_prefix "$role")
$command"
}
# is_here <machine id>: the config lists this computer's host name for it. Only non-empty names count (#1725): a
# machine without hostnames is remote, and an empty `hostname -s` or scutil (none on Linux) matches nothing.
is_here() {
  local here name
  here=" $(field "$1" hostnames) "
  [[ "$here" == *[![:space:]]* ]] || return 1
  for name in "$(hostname -s 2>/dev/null)" "$(scutil --get LocalHostName 2>/dev/null)"; do
    [ -n "$name" ] && [[ "$here" == *" $name "* ]] && return 0
  done
  return 1
}
hub_state() {
  local command=$1 role=${2:-hub} prefix
  if [ -n "${HUB:-}" ] && is_here "$HUB"; then
    prefix=$(state_prefix "$role") || return $?
    bash -c "$prefix
$command"
  else
    remote_state "$PERSONA_HUB_SSH" "$command" "$role"
  fi
}

# web_deps (in web/): npm ci when there is no node_modules or package-lock.json changed since the last install, so a
# pull that adds or bumps a dependency builds with it. npm's own node_modules/.package-lock.json never equals
# package-lock.json (no root entry, no optional packages for other platforms): the lockfile's hash is kept instead.
web_deps() {
  local want
  want=$(python3 -c 'import hashlib, sys; print(hashlib.sha256(open(sys.argv[1], "rb").read()).hexdigest())' package-lock.json)
  [ -d node_modules ] && [ "$(cat node_modules/.persona-lock-sha256 2>/dev/null)" = "$want" ] && return 0
  npm ci --no-audit --no-fund && printf '%s\n' "$want" > node_modules/.persona-lock-sha256
}

# build_web: the web client's dependencies and build (web/dist), before any machine is touched (#1728): when it fails
# nothing is installed, and its output is printed (the prebuild privacy scan prints its hits on stdout).
build_web() {
  [ -f ../web/package.json ] || return 0
  local log
  log=$(mktemp)
  if ! (cd ../web && web_deps && npm run build) >"$log" 2>&1; then
    cat "$log" >&2
    rm -f "$log"
    echo "web: build failed (output above); nothing was deployed" >&2
    exit 1
  fi
  rm -f "$log"
  echo "built web"
}

# upload_web: the built web client (build_web) replaces the old one within the hub's selected state root, keeping the
# previous build's hashed assets one more deploy so a page still open loads its lazy chunks (web-swap.sh, #20716).
upload_web() {
  [ -f ../web/package.json ] || return 0
  # macOS tar packs each file's extended attributes (build output carries com.apple.provenance), useless on the hub:
  # COPYFILE_DISABLE stops the ._<name> AppleDouble entries GNU tar unpacks as files, --no-xattrs the LIBARCHIVE.xattr
  # pax headers GNU tar drops with a warning per file. GNU tar takes --no-xattrs too.
  local root script
  if [ -n "${HUB:-}" ] && is_here "$HUB"; then
    root=$(state_root hub)
    COPYFILE_DISABLE=1 tar --no-xattrs -C ../web/dist -czf - . | PERSONA_HOME="$root" bash ../scripts/deploy/web-swap.sh
  else
    root=$(python3 ../scripts/persona_identity.py --service hub --prepare --prefix -)
    script="$root
$(cat ../scripts/deploy/web-swap.sh)"
    COPYFILE_DISABLE=1 tar --no-xattrs -C ../web/dist -czf - . | ssh "$PERSONA_HUB_SSH" "$script"
  fi
  echo "web: deployed to the hub state root"
}
if [ "${TARGETS[*]}" = web ]; then build_web; upload_web; exit 0; fi
# Other machines first, the hub (restart) last: the hub only picks up a new node binary when it reconnects.
ORDERED=()
for t in "${TARGETS[@]}"; do [ "$t" != "$HUB" ] && ORDERED+=("$t"); done
for t in "${TARGETS[@]}"; do [ "$t" = "$HUB" ] && ORDERED+=("$t"); done
TARGETS=("${ORDERED[@]}")
hub_program_recovery_guard='for marker in "$PERSONA_HOME/update/pending.json" "$PERSONA_HOME/update/pending.json.watch" "$PERSONA_HOME/update/development/adopting.json"; do
  if [ -e "$marker" ] || [ -L "$marker" ]; then
    echo "deploy: a Hub update is still pending. Finish its recovery before replacing programs." >&2
    exit 1
  fi
done'
# Run the candidate on the Hub machine before the database or rollback files can change.
check_hub_upgrade() {
  local id=$1 bin=$2 prefix script result=0
  prefix=$(python3 ../scripts/persona_identity.py --service hub --prefix -) || return 1
  script="$prefix
set -e
$hub_program_recovery_guard
staging=\$(mktemp -d)
trap 'rm -rf \"\$staging\"' EXIT
cat > \"\$staging/personad\"
chmod 700 \"\$staging/personad\"
\"\$staging/personad\" upgrade check"
  if declare -F is_here >/dev/null 2>&1 && is_here "$id"; then
    bash -c "$script" < "$bin" || result=$?
  else
    ssh -o ConnectTimeout=10 "$PERSONA_HUB_SSH" "$script" < "$bin" || result=$?
  fi
  case "$result" in
    126|127) echo "$id: the ${bin##*/personad-} build does not run there" >&2 ;;
  esac
  return "$result"
}
if [ -L bin ]; then
  echo "deploy: refusing to use symlink build output directory: bin" >&2
  exit 1
fi
mkdir -p bin
# The commit it is built from, "-dirty" after it with changes in server/ not committed: a release installs itself over
# this build only when its code contains that commit (docs/operations/hub-update.md "No regression").
COMMIT="$(git rev-parse HEAD 2>/dev/null || true)"
[ -n "$COMMIT" ] && [ -n "$(git status --porcelain -- . 2>/dev/null)" ] && COMMIT="$COMMIT-dirty"
# The update source built in: the config's publish.update_url, else publish.site_url's dl/ (scripts/persona_config.py
# update_url); none without either. hub.json's update.url replaces it at run time (docs/operations/hub-update.md "Update source").
UPDATE_URL="${PERSONA_UPDATE_URL:-${PERSONA_PUBLISH_URL:+$PERSONA_PUBLISH_URL/dl}}"
# Without publish.update_url the hub carries the site's dl/, which may no longer take releases (#8108): say so once.
if [ -z "$(python3 ../scripts/persona_config.py get publish.update_url 2>/dev/null)" ]; then
  echo "note: publish.update_url is not set, so the hub's update source is ${UPDATE_URL:-none (it will not look for releases)}; publish.update_url in the config, or update.url in the hub's hub.json, sets another (docs/operations/hub-update.md \"Update source\")" >&2
fi
LDFLAGS="-s -w -X main.version=$VERSION -X main.channel=release -X main.build=$BUILD -X main.commit=$COMMIT${UPDATE_URL:+ -X main.updateURL=$UPDATE_URL}"
# The runtime packages personad carries (the DSH plugin's code, docs/integrations/runtimes.md "Auto-update"), from integrations/.
go generate ./internal/runtimepkg
# The release's tags (server/build-tags.txt): without the tailscale.com features persona never uses.
TAGS="$(cat build-tags.txt)"
# Every platform a machine can run, the same four the release and the Docker image build (docs/operations/release.md): each
# machine gets the one it runs (machine_platform), and the hub keeps all four for "Redeploy" (#3103).
PLATFORMS=(linux-amd64 linux-arm64 darwin-amd64 darwin-arm64)
WINDOWS_PLATFORMS=(windows-amd64 windows-arm64)
# prepare_build_output <path>: clear a stale untracked regular file in bin/ before `go build -o` writes it, so an
# interrupted or unrecognized previous output (e.g. bin/personad-windows-amd64.exe) never blocks a rebuild with
# "already exists and is not an object file" (#18680). Refuses symlinks, non-regular files, unexpected paths, and
# git-tracked files so deploy never removes anything it does not own.
prepare_build_output() {
  local out=$1
  if [ -L bin ]; then
    echo "deploy: refusing to use symlink build output directory: bin" >&2
    return 1
  fi
  case "$out" in
    bin/*) ;;
    *) echo "deploy: refusing to prepare build output outside bin/: $out" >&2; return 1 ;;
  esac
  case "${out#bin/}" in
    "" | */* | .* | ..) echo "deploy: refusing unexpected build output path: $out" >&2; return 1 ;;
  esac
  if [ -L "$out" ]; then
    echo "deploy: refusing to overwrite symlink build output: $out" >&2
    return 1
  fi
  if [ -e "$out" ] && [ ! -f "$out" ]; then
    echo "deploy: refusing to overwrite non-regular build output: $out" >&2
    return 1
  fi
  if [ -f "$out" ]; then
    if [ -n "$(git ls-files -- "$out" 2>/dev/null || true)" ]; then
      echo "deploy: refusing to remove git-tracked build output: $out" >&2
      return 1
    fi
    rm -f -- "$out"
  fi
}
prepare_build_outputs() {
  local target prog
  for target in "${PLATFORMS[@]}"; do
    for prog in personad persona-node persona-manager persona-link persona-hub; do
      prepare_build_output "bin/$prog-$target"
    done
  done
  for target in "${WINDOWS_PLATFORMS[@]}"; do
    for prog in personad persona-node; do
      prepare_build_output "bin/$prog-$target.exe"
    done
  done
}
prepare_build_outputs
PACKAGES=()
# Each platform gets the programs its nodes and managers can run. The connector
# package is available for a switch from SSH to Persona Link.
for plat in "${PLATFORMS[@]}"; do
  for p in personad persona-node persona-manager persona-link; do
    GOOS=${plat%-*} GOARCH=${plat#*-} CGO_ENABLED=0 go build -tags "$TAGS" -trimpath -ldflags "$LDFLAGS" -o "bin/$p-$plat" "./cmd/$p"
    PACKAGES+=("$p-$plat")
  done
done
# The Windows node programs, named with .exe as the release names them (publish.sh): no machine this script installs
# runs Windows, but the hub keeps them for Redeploy. Without them the hub's version has no Windows build of its own,
# and the one an earlier deploy or update left there is another build (#12958).
for plat in "${WINDOWS_PLATFORMS[@]}"; do
  for p in personad persona-node; do
    GOOS=${plat%-*} GOARCH=${plat#*-} CGO_ENABLED=0 go build -tags "$TAGS" -trimpath -ldflags "$LDFLAGS" -o "bin/$p-$plat.exe" "./cmd/$p"
    PACKAGES+=("$p-$plat.exe")
  done
done
# adhoc_identifiers <dir-or-binary>: the darwin builds in dir (or one darwin binary), signed ad hoc again under their
# program's identifier (com.nwverse.personad, com.nwverse.persona-node, ...) in place of the a.out Go's linker always
# writes. Only the name changes: an ad-hoc signature's designated requirement stays the build's cdhash, so keeping macOS
# privacy permissions across updates takes a certificate on the node's Mac (docs/operations/mac-node-signing.md). Only
# on a Mac, which has codesign; builds made elsewhere keep a.out.
adhoc_identifiers() {
  local f prog files=()
  [ "$(uname -s)" = Darwin ] && command -v codesign >/dev/null 2>&1 || return 0
  if [ -d "$1" ]; then
    files=("$1"/*-darwin-amd64 "$1"/*-darwin-arm64)
  else
    case "$1" in
      *-darwin-amd64 | *-darwin-arm64) files=("$1") ;;
      *) return 0 ;;
    esac
  fi
  for f in "${files[@]}"; do
    [ -f "$f" ] || continue
    prog=${f##*/}
    prog=${prog%-darwin-*}
    codesign --force --sign - --identifier "com.nwverse.$prog" "$f" 2>/dev/null ||
      echo "note: $f keeps the Go linker's ad-hoc identifier a.out (codesign failed)" >&2
  done
}
adhoc_identifiers bin
echo "built $VERSION"
# The web client goes with the hub: built here with the binaries, uploaded after the hub restarts.
if [[ " ${TARGETS[*]} " == *" $HUB "* ]]; then build_web; fi

# machine_platform <machine id>: the os-arch of the binary that machine runs ("<os>-<arch>", bin/personad-<os>-<arch>).
# `os` and `arch` in the config win; whatever it leaves out is asked of the machine itself (`uname -s` / `uname -m`,
# the mapping scripts/deploy/install.sh makes), so an Intel Mac is not handed an Apple-silicon build and an ARM Linux
# box not an amd64 one. A platform there is no build for is an error, never a silent install (#3103).
# Returns 3 when the machine could not be asked at all (asleep, no route): that is an unreachable machine, which is a
# normal deploy (`unreachable, skipped`), not a platform the hub has no build for. 1 is a platform it cannot run.
machine_platform() {
  local id=$1 host via vh os arch said answered said_os said_arch
  os=$(field "$id" os)
  arch=$(field "$id" arch)
  if [ -z "$os" ] || [ -z "$arch" ]; then
    host=$(field "$id" ssh); host=${host:-$id}
    via=$(field "$id" via)
    if is_here "$id"; then
      said=$(uname -s 2>/dev/null; uname -m 2>/dev/null) || said=
      answered=1
    elif [ -n "$via" ]; then
      vh=$(field "$via" ssh); vh=${vh:-$via}
      if said=$(ssh -o ConnectTimeout=10 "$vh" "ssh -o BatchMode=yes -o ConnectTimeout=15 $host 'uname -s; uname -m'" 2>/dev/null); then answered=1; else said=; fi
    else
      if said=$(ssh -o ConnectTimeout=10 "$host" 'uname -s; uname -m' 2>/dev/null); then answered=1; else said=; fi
    fi
    # The last two lines of the answer: a login shell that prints a banner first does not hide them.
    said_arch=${said##*$'\n'}
    said_os=${said%$'\n'*}
    said_os=${said_os##*$'\n'}
    case "$said_os" in
      Linux) said_os=linux ;;
      Darwin) said_os=darwin ;;
      *) said_os= ;;
    esac
    case "$said_arch" in
      x86_64 | amd64) said_arch=amd64 ;;
      arm64 | aarch64) said_arch=arm64 ;;
      *) said_arch= ;;
    esac
    os=${os:-${said_os:-}}
    arch=${arch:-${said_arch:-}}
  fi
  if [ -z "$os" ] || [ -z "$arch" ]; then
    if [ -z "$answered" ]; then
      echo "$id: could not reach it to ask its os and arch; write os / arch for it in the config (machines[])" >&2
      return 3
    fi
    echo "$id: could not tell its os and arch; write os / arch for it in the config (machines[])" >&2
    return 1
  fi
  case "$os-$arch" in
    linux-amd64 | linux-arm64 | darwin-amd64 | darwin-arm64) printf '%s-%s\n' "$os" "$arch" ;;
    *)
      echo "$id: no personad build for $os/$arch (linux or darwin; amd64 or arm64)" >&2
      return 1 ;;
  esac
}

# install_bin <machine-id> <binary>: put the binary in place and check that it runs there before the node restarts
# onto it: a build of another platform cannot exec, and that was the deploy saying "installed" anyway (#3103).
install_bin() {
  local id=$1 bin=$2 host via root command keep out role=node plat
  plat=${bin##*/personad-}
  [ "$id" != "$HUB" ] || role=hub
  host=$(field "$id" ssh); host=${host:-$id}
  via=$(field "$id" via)
  if is_here "$id"; then
    root=$(state_root "$role")
    mkdir -p "$root/bin" || return 1
    # The hub's binary before it is replaced: hub-systemd.sh switches the running edge to the new one and goes back
    # to this one if it fails while taking over (docs/operations/hub-restart.md "Blue-green switching: the hub's edge").
    if [ "$role" = hub ]; then
      local previous
      previous=$(python3 ../scripts/persona_identity.py --service hub --shell) || return 1
      eval "$previous"
      PERSONA_HOME="$root" sh -c "$hub_program_recovery_guard" || return 1
    fi
    { cp "$bin" "$root/bin/personad.new"; } || return 1
    if [[ "$plat" == darwin-* && "$(uname -s)" == Darwin ]]; then
      python3 internal/update/macsign.py binary "$root/bin/personad.new" "$root/bin/personad" "$root" personad ||
        { rm -f "$root/bin/personad.new"; return 1; }
    fi
    if ! out=$(PERSONA_HOME="$root" "$root/bin/personad.new" version 2>&1); then
      rm -f "$root/bin/personad.new"
      echo "$id: the $plat build does not run there: $out" >&2
      return 1
    fi
    if [ "$role" = hub ] && [ -f "$_PERSONA_HUB_BIN" ]; then
      cp -p "$_PERSONA_HUB_BIN" "$root/bin/personad.prev" || { rm -f "$root/bin/personad.new"; return 1; }
    fi
    mv "$root/bin/personad.new" "$root/bin/personad" || return 1
    python3 ../scripts/persona_identity.py --alias-binaries "$root/bin" || return 1
    if [ "$role" != hub ]; then PERSONA_HOME="$root" restart_resident; fi
  else
    keep=
    [ "$role" = hub ] && keep="$hub_program_recovery_guard"$'\n''{ [ ! -f "$_PERSONA_HUB_BIN" ] || cp -p "$_PERSONA_HUB_BIN" "$PERSONA_HOME/bin/personad.prev"; } && '
    command=$keep'mkdir -p "$PERSONA_HOME/bin" && cat > "$PERSONA_HOME/bin/personad.new" && chmod 755 "$PERSONA_HOME/bin/personad.new" && if "$PERSONA_HOME/bin/personad.new" version >/dev/null; then mv "$PERSONA_HOME/bin/personad.new" "$PERSONA_HOME/bin/personad" && persona_alias_binaries "$PERSONA_HOME/bin"; else result=$?; rm -f "$PERSONA_HOME/bin/personad.new"; exit "$result"; fi'
    if [ -n "$via" ]; then
      local vh quoted
      vh=$(field "$via" ssh); vh=${vh:-$via}
      quoted=$(python3 -c 'import shlex,sys; print(shlex.quote(sys.argv[1]))' "$(state_prefix "$role")
$command")
      if ! out=$(ssh -o ConnectTimeout=10 "$vh" "ssh -o BatchMode=yes -o ConnectTimeout=15 $host $quoted" < "$bin" 2>&1); then
        echo "$id: the $plat build is not installed or does not run there: $out" >&2
        return 1
      fi
    else
      if ! out=$(remote_state "$host" "$command" "$role" < "$bin" 2>&1); then
        echo "$id: the $plat build is not installed or does not run there: $out" >&2
        return 1
      fi
      if [ "$role" != hub ]; then
        python3 ../scripts/persona_identity.py --service node --prefix ../scripts/deploy/node-launchd.sh | ssh "$host" 'bash -s restart-idle' 2>/dev/null || true
      fi
    fi
  fi
}

# install_program <hub machine id> <os-arch> <program>: the hub and manager programs released with personad
# (update.ProgramNames; docs/server/server.md). Keep a .prev for rollback after a failed switch.
install_program() {
  local id=$1 plat=$2 name=$3 bin guard= save_prev= out
  bin="bin/$name-$plat"
  if [ "$name" != persona-manager ]; then
    if declare -F prepare_build_output >/dev/null 2>&1; then
      prepare_build_output "$bin" || return 1
    fi
    GOOS=${plat%-*} GOARCH=${plat#*-} CGO_ENABLED=0 go build -tags "$TAGS" -trimpath -ldflags "$LDFLAGS" -o "$bin" "./cmd/$name" || return 1
    if declare -F adhoc_identifiers >/dev/null 2>&1; then
      adhoc_identifiers "$bin"
    fi
  fi
  case $name in persona-hub | persona-manager)
    guard="$hub_program_recovery_guard"$'\n'
    save_prev="{ if [ -f \"\$PERSONA_HOME/bin/$name\" ]; then cp -p \"\$PERSONA_HOME/bin/$name\" \"\$PERSONA_HOME/bin/$name.prev\"; else rm -f \"\$PERSONA_HOME/bin/$name.prev\"; fi; } && " ;;
  esac
  if is_here "$id"; then
    local root target
    root=$(state_root)
    mkdir -p "$root/bin" || return 1
    if [ -n "$guard" ]; then
      PERSONA_HOME="$root" sh -c "$guard" || return 1
    fi
    target="$root/bin/$name"
    cp "$bin" "$target.new" && chmod 755 "$target.new" || return 1
    if [[ "$plat" == darwin-* && "$(uname -s)" == Darwin ]]; then
      python3 internal/update/macsign.py binary "$target.new" "$target" "$root" "$name" ||
        { rm -f "$target.new"; return 1; }
    fi
    if ! out=$(PERSONA_HOME="$root" "$target.new" version 2>&1); then
      rm -f "$target.new"
      echo "$id: the $name $plat build does not run there: $out" >&2
      return 1
    fi
    if [ -n "$save_prev" ]; then
      if [ -f "$target" ]; then
        cp -p "$target" "$target.prev" || { rm -f "$target.new"; return 1; }
      else
        rm -f "$target.prev" || { rm -f "$target.new"; return 1; }
      fi
    fi
    { [ ! -L "$target" ] || rm -f "$target"; } && mv "$target.new" "$target" || return 1
    python3 ../scripts/persona_identity.py --alias-binaries "$root/bin"
  else
    if ! out=$(remote_state "$PERSONA_HUB_SSH" "$guard""mkdir -p \"\$PERSONA_HOME/bin\" && cat > \"\$PERSONA_HOME/bin/$name.new\" && chmod 755 \"\$PERSONA_HOME/bin/$name.new\" && if \"\$PERSONA_HOME/bin/$name.new\" version >/dev/null; then ${save_prev}{ [ ! -L \"\$PERSONA_HOME/bin/$name\" ] || rm -f \"\$PERSONA_HOME/bin/$name\"; } && mv \"\$PERSONA_HOME/bin/$name.new\" \"\$PERSONA_HOME/bin/$name\" && persona_alias_binaries \"\$PERSONA_HOME/bin\"; else result=\$?; rm -f \"\$PERSONA_HOME/bin/$name.new\"; exit \"\$result\"; fi" < "$bin" 2>&1); then
      echo "$id: the $name $plat build is not installed or does not run there: $out" >&2
      return 1
    fi
  fi
}

# herdr on a machine that has none (scripts/deploy/ensure-herdr.sh; PERSONA_SKIP_HERDR=1 skips it): a first install should
# leave a machine whose Agents show up. Never fails the deploy.
ensure_herdr() { # machine-id
  local id=$1 host via vh
  [ "${PERSONA_SKIP_HERDR:-}" = 1 ] && return 0
  host=$(field "$id" ssh); host=${host:-$id}
  via=$(field "$id" via)
  if is_here "$id"; then
    sh ../scripts/deploy/ensure-herdr.sh
  elif [ -n "$via" ]; then
    vh=$(field "$via" ssh); vh=${vh:-$via}
    ssh -o ConnectTimeout=10 "$vh" "ssh -o BatchMode=yes -o ConnectTimeout=15 $host 'sh -s'" < ../scripts/deploy/ensure-herdr.sh
  else
    ssh -o ConnectTimeout=10 "$host" 'sh -s' < ../scripts/deploy/ensure-herdr.sh
  fi 2>&1 | sed "s/^/$id: /" || true
}

# bubblewrap on a Linux hub that has none (scripts/deploy/ensure-bwrap.sh; PERSONA_SKIP_BWRAP=1 skips it): an update must
# not leave extension sandboxes switched off. Never fails the deploy.
ensure_bwrap() { # machine-id
  local id=$1 host via vh
  [ "${PERSONA_SKIP_BWRAP:-}" = 1 ] && return 0
  host=$(field "$id" ssh); host=${host:-$id}
  via=$(field "$id" via)
  if is_here "$id"; then
    sh ../scripts/deploy/ensure-bwrap.sh
  elif [ -n "$via" ]; then
    vh=$(field "$via" ssh); vh=${vh:-$via}
    ssh -o ConnectTimeout=10 "$vh" "ssh -o BatchMode=yes -o ConnectTimeout=15 $host 'sh -s'" < ../scripts/deploy/ensure-bwrap.sh
  else
    ssh -o ConnectTimeout=10 "$host" 'sh -s' < ../scripts/deploy/ensure-bwrap.sh
  fi 2>&1 | sed "s/^/$id: /" || true
}

# A resident node (scripts/deploy/node-launchd.sh, Mac or Linux) keeps the old binary until it restarts: it does so
# once none of the assistant's conversations is busy, which go on across hub restarts (docs/operations/hub-restart.md).
restart_resident() { ../scripts/deploy/node-launchd.sh restart-idle || true; }

# The admin UI's scope on the hub (its new binary is in place, the hub restarts right after): what was given, else a
# question when it was never chosen and there is a terminal, else the default and one line about it.
hub_admin_access() {
  local current out cmd
  if [ -z "$ADMIN_ACCESS" ]; then
    current=$(hub_state '"$PERSONA_HOME/bin/personad" hub admin access --get' 2>/dev/null || true)
    [ -n "$current" ] && return 0
    ask_admin_access || { admin_access_reminder; return 0; }
  fi
  # Both were checked against fixed shapes (admin_access_valid) before they get into a remote command line.
  cmd='"$PERSONA_HOME/bin/personad" hub admin access '"'$ADMIN_ACCESS'"
  [ "$ADMIN_ACCESS" = cidrs ] && cmd='"$PERSONA_HOME/bin/personad" hub admin access cidrs --cidrs '"'$ADMIN_CIDRS'"
  if out=$(hub_state "$cmd" 2>/dev/null); then
    echo "hub: ${out%%$'\n'*}"
  else
    echo "hub: could not set the admin UI's scope (personad hub admin access on the hub machine)" >&2
  fi
}

for t in "${TARGETS[@]}"; do
  case "$t" in
    "$HUB")
      hub_plat=$(machine_platform "$t") || exit 2
      check_hub_upgrade "$t" "bin/personad-$hub_plat"
      if declare -F is_here >/dev/null 2>&1 && is_here "$t"; then
        python3 ../scripts/persona_identity.py --service hub --prepare --prefix ../scripts/deploy/db.sh | bash -s
      else
        python3 ../scripts/persona_identity.py --service hub --prepare --prefix ../scripts/deploy/db.sh | ssh "$PERSONA_HUB_SSH" 'bash -s'
      fi
      install_bin "$t" "bin/personad-$hub_plat"
      for p in persona-hub persona-manager; do install_program "$t" "$hub_plat" "$p"; done
      # Use the same publisher as Hub self-update. The private staging directory
      # keeps a partial upload out of package lookup and away from release pointers.
      COPYFILE_DISABLE=1 tar -C bin -cf - "${PACKAGES[@]}" |
        hub_state 'set -e
          staging=$(mktemp -d "$PERSONA_HOME/.node-packages.XXXXXXXX")
          trap '\''rm -rf "$staging"'\'' EXIT
          tar -xf - -C "$staging"
          "$PERSONA_HOME/bin/personad" hub publish-packages "$staging"'
      # What this build contains, beside its binary: the hub's deploy checks read it before asking GitHub, and it names
      # the open PRs the build runs (docs/assistant/todo-status-sop.md "Without GitHub"). Never fails the deploy.
      if python3 ../scripts/deploy/deployed_commits.py ${COMMIT:+--commit "${COMMIT%-dirty}"} --out bin/deployed-commits.txt; then
        hub_state 'cat > "$PERSONA_HOME/bin/deployed-commits.txt.new" && mv "$PERSONA_HOME/bin/deployed-commits.txt.new" "$PERSONA_HOME/bin/deployed-commits.txt"' < bin/deployed-commits.txt ||
          echo "hub: deployed-commits.txt not written; its deploy checks ask GitHub" >&2
      else
        echo "hub: deployed-commits.txt not made; its deploy checks ask GitHub" >&2
      fi
      ensure_herdr "$t"
      ensure_bwrap "$t"
      hub_admin_access
      if is_here "$t"; then
        python3 ../scripts/persona_identity.py --service hub --prepare --prefix ../scripts/deploy/hub-systemd.sh | bash -s
      else
        python3 ../scripts/persona_identity.py --service hub --prepare --prefix ../scripts/deploy/hub-systemd.sh | ssh "$PERSONA_HUB_SSH" 'bash -s'
      fi
      hub_state '"$PERSONA_HOME/bin/personad" hub sync-local-node' ||
        echo "hub: could not request an idle restart of its resident node" >&2
      echo "$t: hub on the new binary"
      upload_web ;;
    *)
      [[ " $PERSONA_MACHINES " == *" $t "* ]] || { echo "unknown machine $t (not in the config)" >&2; exit 2; }
      # A machine that could not be asked is unreachable (asleep, no route), exactly as before: it is skipped and the
      # run still succeeds. A platform there is no build for is skipped by name and fails the run at the end (#3103).
      if plat=$(machine_platform "$t"); then
        if install_bin "$t" "bin/personad-$plat"; then echo "$t: installed"; ensure_herdr "$t"; else echo "$t: not installed, skipped" >&2; fi
      elif [ $? = 3 ]; then
        echo "$t: unreachable, skipped" >&2
      else
        echo "$t: skipped" >&2
        NO_PLATFORM=1
      fi ;;
  esac
done
if [ -n "${NO_PLATFORM:-}" ]; then
  echo "deploy: some machines have no personad build for their platform (see above)" >&2
  exit 2
fi

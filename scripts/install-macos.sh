#!/bin/bash
# Builds this checkout and runs it as a macOS LaunchAgent in place of the current proxy.
#
#   scripts/install-macos.sh            build and switch over
#   scripts/install-macos.sh --update   merge the latest upstream release and test first
#   scripts/install-macos.sh --homebrew switch back to Homebrew (interrupts open requests)
#
# There are two slots, a and b. The new version starts in the free slot and waits
# for the port (CLIPROXY_TAKEOVER). The old one gets SIGTERM, stops accepting, and
# finishes its open requests for up to server.shutdown-timeout seconds. If the new
# version does not serve, the old one is started again.
#
# Homebrew releases cut requests after 30 seconds, so replacing one waits for a
# moment without open requests. That needs the management key in $CLIPROXY_KEY_FILE.
set -euo pipefail
cd "$(dirname "$0")/.."

brew_label=sh.brew.cliproxyapi
brew_bin=$(brew --prefix)/opt/cliproxyapi/bin/cliproxyapi
config=${CLIPROXY_CONFIG:-$(brew --prefix)/etc/cliproxyapi.conf}
key_file=${CLIPROXY_KEY_FILE:-$HOME/.cli-proxy-api/management-key}
port=${CLIPROXY_PORT:-8317}
prefix=${CLIPROXY_LABEL:-local.cliproxyapi}
root=${CLIPROXY_ROOT:-$HOME/.local/opt/cliproxyapi}
agents=$HOME/Library/LaunchAgents
domain=gui/$(id -u)

die() { echo "$*" >&2; exit 1; }
loaded() { launchctl print "$domain/$1" >/dev/null 2>&1; }
job_pid() { launchctl print "$domain/$1" 2>/dev/null | awk '$1 == "pid" && !pid {pid = $3} END {print pid}' || true; }
port_pid() { lsof -nP -t -a -iTCP:"$port" -sTCP:LISTEN 2>/dev/null | head -1 || true; }

wait_until() { # seconds, command...
  local tries=$(($1 * 10))
  shift
  while ((tries-- > 0)); do
    "$@" && return 0
    sleep 0.1
  done
  return 1
}

unloaded() { ! loaded "$1"; }
unload() {
  loaded "$1" || return 0
  launchctl bootout "$domain/$1" 2>/dev/null || true
  wait_until 60 unloaded "$1"
}

# True when the job itself, not another process, answers on the port.
serves() {
  local pid
  pid=$(job_pid "$1")
  [[ -n $pid && $pid == "$(port_pid)" ]] &&
    curl -s -o /dev/null --max-time 5 "http://127.0.0.1:$port/healthz"
}

exited() { ! kill -0 "$1" 2>/dev/null; }

idle() {
  curl -sf --max-time 2 -H @- "http://127.0.0.1:$port/v8/management/observability/requests/in-flight" \
    <<<"Authorization: Bearer $(<"$key_file")" | grep -q '"in_flight":0[,}]'
}

current=
for label in "$brew_label" "$prefix.a" "$prefix.b"; do
  pid=$(job_pid "$label")
  if [[ -n $pid && $pid == "$(port_pid)" ]]; then
    current=$label
    current_pid=$pid
  fi
done
[[ -n $current || -z $(port_pid) ]] || die "port $port belongs to a process this script does not manage"

case ${1:-} in
--homebrew)
  [[ $current != "$brew_label" ]] || die "Homebrew already runs"
  ! grep -qE '^  extra:' "$config" || die "remove models.extra from $config first, Homebrew releases reject it"
  [[ -z $current ]] || unload "$current"
  brew services start cliproxyapi >/dev/null
  if wait_until 30 serves "$brew_label"; then
    rm -f "$agents/$prefix.a.plist" "$agents/$prefix.b.plist"
    echo "Homebrew runs on port $port"
    exit
  fi
  brew services stop cliproxyapi >/dev/null || true
  [[ -z $current ]] || launchctl bootstrap "$domain" "$agents/$current.plist"
  die "Homebrew did not start, restored ${current:-nothing}"
  ;;
--update)
  [[ -z $(git status --porcelain) ]] || die "commit or remove local changes first"
  git fetch --quiet --tags upstream
  git merge --no-edit "$(git describe --tags --abbrev=0 upstream/main)"
  go test ./internal/registry ./internal/config ./internal/cmd ./internal/kvstore ./sdk/cliproxy
  ;;
"") ;;
*) die "unknown option: $1" ;;
esac

slot=a
[[ $current != "$prefix.a" ]] || slot=b
next=$prefix.$slot
bin=$root/$slot/cliproxyapi
plist=$agents/$next.plist
[[ -z $(job_pid "$next") ]] || die "$next still finishes its last requests, try again later"
unload "$next"

version=$(git describe --tags --always --dirty)
mkdir -p "$root/$slot" "$agents"
go build -trimpath -ldflags "-s -w -X main.Version=${version#v} -X main.Commit=$(git rev-parse --short HEAD) -X main.BuildDate=$(date -u +%Y-%m-%dT%H:%M:%SZ)" -o "$bin" ./cmd/server
"$bin" --check-config --config "$config" >/dev/null || die "$config is not valid for $version"

cat >"$plist" <<PLIST
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>$next</string>
	<key>ProgramArguments</key>
	<array>
		<string>$bin</string>
		<string>--config</string>
		<string>$config</string>
	</array>
	<key>EnvironmentVariables</key>
	<dict>
		<key>CLIPROXY_TAKEOVER</key>
		<string>1</string>
	</dict>
	<key>ProcessType</key>
	<string>Interactive</string>
	<key>RunAtLoad</key>
	<true/>
	<key>KeepAlive</key>
	<dict>
		<key>SuccessfulExit</key>
		<false/>
	</dict>
</dict>
</plist>
PLIST

# Until the old process is told to stop, any exit just removes the waiting one.
cancel() {
  unload "$next" || true
  rm -f "$plist"
}
trap cancel EXIT
trap 'exit 1' INT TERM HUP
launchctl bootstrap "$domain" "$plist"

if [[ $current == "$brew_label" ]]; then
  [[ -r $key_file ]] || die "cannot read $key_file"
  echo "waiting for a moment without open requests"
  # Restart the waiting process now and then so that it holds the current config.
  until wait_until 600 idle; do
    launchctl kickstart -k "$domain/$next"
    sleep 1
  done
fi

trap '' INT TERM HUP
trap - EXIT
[[ -z $current ]] || kill -TERM "$current_pid"

if wait_until 60 serves "$next"; then
  [[ -z $current ]] || rm -f "$agents/$current.plist"
  echo "$version runs on port $port"
  if [[ $current == "$brew_label" ]]; then
    # Its KeepAlive would restart it forever.
    wait_until 45 exited "$current_pid" || true
    unload "$brew_label"
  fi
  exit
fi

cancel
if [[ -n $current ]]; then
  wait_until 60 exited "$current_pid" || true
  launchctl kickstart "$domain/$current" || true
  wait_until 60 serves "$current" || die "$version did not start and $current did not come back"
fi
die "$version did not start, restored ${current:-nothing}"

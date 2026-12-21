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
  local deadline=$((SECONDS + $1))
  shift
  while ((SECONDS < deadline)); do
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

in_flight() {
  curl -sf --max-time 2 -H @- "http://127.0.0.1:$port/v8/management/observability/requests/in-flight" \
    <<<"Authorization: Bearer $(<"$key_file")"
}
idle() { in_flight | grep -q '"in_flight":0[,}]'; }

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
  if brew services start cliproxyapi >/dev/null && wait_until 30 serves "$brew_label"; then
    unload "$prefix.a"
    unload "$prefix.b"
    rm -f "$agents/$prefix.a.plist" "$agents/$prefix.b.plist"
    echo "Homebrew runs on port $port"
    exit
  fi
  brew services stop cliproxyapi >/dev/null || true
  [[ -n $current ]] || die "Homebrew did not start"
  launchctl bootstrap "$domain" "$agents/$current.plist"
  wait_until 60 serves "$current" || die "Homebrew did not start and $current did not come back"
  die "Homebrew did not start, restored $current"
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
  # A wrong key must stop here: repeated failures lock out the management API.
  in_flight >/dev/null || die "cannot read the open requests, check $key_file"
  echo "waiting for a moment without open requests"
  # Restart the waiting process now and then so that it holds the current config.
  until wait_until 600 idle; do
    launchctl kickstart -k "$domain/$next"
    sleep 1
  done
fi

# The old process may have restarted during the build or the wait.
if [[ -n $current ]]; then
  current_pid=$(job_pid "$current")
  [[ -n $current_pid && $current_pid == "$(port_pid)" ]] || die "$current changed, nothing was switched"
  trap '' INT TERM HUP
  kill -TERM "$current_pid"
fi
trap '' INT TERM HUP
trap - EXIT

if [[ $current == "$brew_label" ]]; then
  # KeepAlive restarts it as soon as it exits, so remove the job right away.
  wait_until 45 exited "$current_pid" || true
  unload "$brew_label" || true
fi

if wait_until 30 serves "$next"; then
  [[ -z $current ]] || rm -f "$agents/$current.plist"
  echo "$version runs on port $port"
  exit
fi

unload "$next" || true
if [[ $current == "$brew_label" ]]; then
  rm -f "$plist"
  brew services start cliproxyapi >/dev/null || true
  restored=$current
elif [[ -n $current ]]; then
  # The old process may still finish requests, so its build restarts in the free slot.
  cp "$root/${current##*.}/cliproxyapi" "$bin.old"
  mv "$bin.old" "$bin"
  launchctl bootstrap "$domain" "$plist" || true
  rm -f "$agents/$current.plist"
  restored=$next
else
  rm -f "$plist"
  die "$version did not start"
fi
wait_until 60 serves "$restored" || die "$version did not start and the previous version did not come back"
die "$version did not start, the previous version runs again"

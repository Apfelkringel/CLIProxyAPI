#!/bin/bash
# Builds this checkout and runs it as a macOS LaunchAgent in place of the Homebrew service.
#
#   scripts/install-macos.sh            build, install, switch over
#   scripts/install-macos.sh --update   merge the latest upstream release and test first
#   scripts/install-macos.sh --homebrew switch back to the Homebrew service
#
# A failed start restores the service that ran before. Homebrew releases reject
# models.extra, so remove that section from the config before --homebrew.
set -euo pipefail
cd "$(dirname "$0")/.."

label=local.cliproxyapi
brew_label=sh.brew.cliproxyapi
config=${CLIPROXY_CONFIG:-$(brew --prefix)/etc/cliproxyapi.conf}
port=$(awk '/^server:/{s=1} s && /^  port:/{print $2; exit}' "$config")
bin=$HOME/.local/opt/cliproxyapi/cliproxyapi
plist=$HOME/Library/LaunchAgents/$label.plist
domain=gui/$(id -u)

loaded() { launchctl print "$domain/$1" >/dev/null 2>&1; }

unload() {
  loaded "$1" || return 0
  launchctl bootout "$domain/$1" 2>/dev/null || true
  for _ in $(seq 60); do
    loaded "$1" || return 0
    sleep 0.25
  done
  echo "$1 did not stop" >&2
  return 1
}

# Succeeds once the given binary, not another process, serves the port.
serving() {
  local pid
  for _ in $(seq 80); do
    pid=$(lsof -nP -tiTCP:"$port" -sTCP:LISTEN 2>/dev/null | head -1 || true)
    if [[ -n $pid && $(ps -o comm= -p "$pid") == "$1" ]] &&
      curl -s -o /dev/null --max-time 2 "http://127.0.0.1:$port/"; then
      return 0
    fi
    sleep 0.25
  done
  return 1
}

start_homebrew() {
  unload "$label"
  rm -f "$plist"
  brew services start cliproxyapi >/dev/null
  serving "$(brew --prefix)/opt/cliproxyapi/bin/cliproxyapi"
}

start_own() {
  unload "$brew_label" && unload "$label" &&
    launchctl bootstrap "$domain" "$plist" && serving "$bin"
}

case ${1:-} in
--homebrew)
  start_homebrew
  echo "Homebrew service is running on port $port"
  exit
  ;;
--update)
  [[ -z $(git status --porcelain) ]] || { echo "commit or remove local changes first" >&2; exit 1; }
  git fetch --quiet --tags upstream
  git merge --no-edit "$(git describe --tags --abbrev=0 upstream/main)"
  go test ./internal/registry ./internal/config ./sdk/cliproxy
  ;;
"") ;;
*) echo "unknown option: $1" >&2; exit 2 ;;
esac

version=$(git describe --tags --always --dirty)
mkdir -p "$(dirname "$bin")"
go build -trimpath -ldflags "-s -w -X main.Version=${version#v} -X main.Commit=$(git rev-parse --short HEAD) -X main.BuildDate=$(date -u +%Y-%m-%dT%H:%M:%SZ)" -o "$bin.new" ./cmd/server

had_own=false
if loaded "$label"; then
  had_own=true
  cp -p "$bin" "$bin.previous"
fi
mv "$bin.new" "$bin"
cat >"$plist" <<PLIST
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>$label</string>
	<key>ProgramArguments</key>
	<array>
		<string>$bin</string>
		<string>--config</string>
		<string>$config</string>
	</array>
	<key>RunAtLoad</key>
	<true/>
	<key>KeepAlive</key>
	<true/>
</dict>
</plist>
PLIST

if start_own; then
  # Keep Homebrew from starting its own copy at the next login.
  rm -f "$HOME/Library/LaunchAgents/$brew_label.plist"
  echo "$version is running on port $port"
  exit
fi

echo "$version did not start, restoring the previous service" >&2
if $had_own; then
  mv "$bin.previous" "$bin"
  start_own
else
  start_homebrew
fi
exit 1

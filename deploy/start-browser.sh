#!/bin/bash
set -euo pipefail
umask 027
export XDG_RUNTIME_DIR=/tmp/tailbrowse-runtime
install -d -m 700 "$XDG_RUNTIME_DIR"

# Each profile has its own X server and only exposes a local Unix socket.
Xvfb "$DISPLAY" -screen 0 1440x900x24 -nolisten tcp &
display_pid=$!
browser_pid=
cleanup() {
  # Give Chromium a chance to save the profile while its display still exists.
  if [[ -n "$browser_pid" ]]; then
    kill -TERM "$browser_pid" 2>/dev/null || true
    wait "$browser_pid" || true
  fi
  while read -r pid; do
    kill -TERM "$pid" 2>/dev/null || true
  done < <(jobs -pr)
  wait || true
}
trap cleanup EXIT
trap 'exit 0' TERM INT

for i in {1..50}; do
  if xdpyinfo >/dev/null 2>&1; then
    break
  fi
  kill -0 "$display_pid"
  sleep .1
done
xdpyinfo >/dev/null
openbox &
x11vnc -display "$DISPLAY" -localhost -rfbport 5900 -forever -shared -nopw &
websockify 127.0.0.1:6080 127.0.0.1:5900 &

# Check both listeners before exposing the browser to the portal.
for port in 5900 6080; do
  for i in {1..50}; do
    if ( : > "/dev/tcp/127.0.0.1/$port" ) 2>/dev/null; then
      break
    fi
    sleep .1
  done
  ( : > "/dev/tcp/127.0.0.1/$port" )
done

tailbrowse browser &
browser_pid=$!
wait -n

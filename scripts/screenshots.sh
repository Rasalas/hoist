#!/usr/bin/env bash
# Render the promo images in docs/images from hoist demo screens (make screenshots).
# Screens are captured from hoist demo in a private tmux server, then
# scripts/screenshots (Go) turns them into SVG, PNG, the social card and the GIF.
# Needs tmux, freeze, rsvg-convert (librsvg) and ffmpeg:
#   macOS:  brew install tmux charmbracelet/tap/freeze librsvg ffmpeg
#   Linux:  apt install tmux librsvg2-bin ffmpeg; go install github.com/charmbracelet/freeze@v0.2.2
# Other versions of these tools can change pixels; the images were made with
# freeze 0.2.2, librsvg 2.62 and ffmpeg 9.
set -euo pipefail
cd "$(dirname "$0")/.."
for tool in tmux freeze rsvg-convert ffmpeg; do
  command -v "$tool" >/dev/null || { echo "$tool is not installed; see scripts/screenshots.sh" >&2; exit 1; }
done

work=output/screenshots
rm -rf "$work"
mkdir -p "$work/bin" "$work/ansi"
work=$(cd "$work" && pwd)
go build -o "$work/bin/hoist" .

# The sample history is dated from this clock, so commit ids repeat.
clock=2026-12-10T09:30:00Z
tm() { tmux -L hoist-screenshots -f /dev/null "$@"; }
trap 'tm kill-server 2>/dev/null || true' EXIT

# Nothing from this machine reaches the screens: no rc files, agent, ssh config or local time.
export TZ=UTC HOIST_SSH_CONFIG=none HOIST_KNOWN_HOSTS="$work/known_hosts" HOIST_COLOR_SCHEME=dark \
  COLORTERM=truecolor TERM=xterm-256color HOIST_NO_UPDATE_CHECK=1 PATH="$work/bin:$PATH"
unset SSH_AUTH_SOCK NO_COLOR HOIST_ASCII HOIST_DEMO

screen() { tm capture-pane -t s -p; }

# wait_for TEXT: until the screen shows TEXT (fixed string).
wait_for() {
  for _ in $(seq 200); do
    grep -qF -- "$1" <<<"$(screen)" && { sleep 0.3; return; }
    sleep 0.1
  done
  echo "timed out waiting for: $1" >&2
  screen >&2
  exit 1
}

wait_gone() {
  for _ in $(seq 200); do
    grep -qF -- "$1" <<<"$(screen)" || { sleep 0.3; return; }
    sleep 0.1
  done
  echo "timed out waiting for this to go away: $1" >&2
  exit 1
}

# demo SCENARIO COLS ROWS: a demo shell with a bare prompt and an empty screen.
demo() {
  tm kill-server 2>/dev/null || true
  tm new-session -d -s s -x "$2" -y "$3" "hoist demo --scenario $1 --norc --fast --clock $clock shell"
  wait_for 'exit leaves the demo'
  # set +m: without job control bash cannot race its children for the process group ("child setpgid").
  tm send-keys -t s -l "set +m; PS1='\$ '; clear"
  tm send-keys -t s Enter
  sleep 0.5
  tm clear-history -t s
  wait_for '$'
}

snap() { tm capture-pane -t s -p -e >"$work/ansi/$1.ansi"; }
run() { tm send-keys -t s -l "$1"; tm send-keys -t s Enter; }
key() { tm send-keys -t s "$@"; }

echo "capturing push" >&2
demo push 88 30
run 'hoist push'
wait_for '› Upload'
snap push-plan

echo "capturing drift" >&2
demo drift 92 40
run 'hoist push'
wait_for 'p on a row merges'
key Up; wait_for 'p pull' # the last row
key p; wait_for "merged with the server's change"
key Enter; wait_for '@@'
snap drift-merged

echo "capturing release" >&2
demo release 92 50
run 'hoist push'
wait_for '› Deploy'
key Enter
wait_for 'undo with hoist rollback'
snap release-done

echo "capturing the folder picker" >&2
demo init 88 24
run 'hoist init --host demo.invalid --user demo --name demo'
wait_for 'Choose the remote folder'
key Down; wait_for '› acme-shop/'
snap picker

echo "capturing the push GIF" >&2
demo push 88 42
n=0
frame() { snap "$(printf 'gif-%02d-%s' "$n" "$1")"; n=$((n + 1)); }
frame prompt
typed=
for word in h o i s t ' ' p u s h; do
  tm send-keys -t s -l "$word"
  typed="$typed$word"
  if [ "$word" = ' ' ]; then sleep 0.3; else wait_for "\$ $typed"; fi # capture-pane drops trailing spaces
  frame type
done
key Enter; wait_for '› Upload'; frame plan
key Home; wait_for 'space deselect'; frame files
key Enter; wait_for '@@'; frame diff
key Escape; wait_gone '@@'; key Escape; wait_for 'enter upload'; frame back
key Enter; wait_for 'Done ·'; frame 'done'

go run ./scripts/screenshots -clock "$clock" -in "$work/ansi" -work "$work" -out docs/images

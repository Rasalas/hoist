#!/usr/bin/env bash
# Render the golden screens (internal/ui/tui/testdata/golden) to PNGs with vhs
# and write output/gallery/index.html. Needs vhs (with ttyd and ffmpeg).
#   scripts/gallery.sh            # every screen
#   scripts/gallery.sh push-      # screens whose name starts with push-
set -euo pipefail
cd "$(dirname "$0")/.."
golden=internal/ui/tui/testdata/golden
out=output/gallery
filter=${1:-}
mkdir -p "$out"
command -v vhs >/dev/null || { echo "vhs is not installed (brew install vhs)" >&2; exit 1; }

light='{ "name": "hoist-light", "background": "#fbfbf9", "foreground": "#18181b", "cursor": "#fbfbf9", "black": "#18181b", "red": "#b91c1c", "green": "#047857", "yellow": "#b45309", "blue": "#1d4ed8", "magenta": "#7e22ce", "cyan": "#0369a1", "white": "#e4e4e7", "brightBlack": "#52525b", "brightRed": "#dc2626", "brightGreen": "#059669", "brightYellow": "#d97706", "brightBlue": "#2563eb", "brightMagenta": "#9333ea", "brightCyan": "#0284c7", "brightWhite": "#fafafa", "selection": "#cbd5e1" }'
dark='{ "name": "hoist-dark", "background": "#0d1017", "foreground": "#d6dae3", "cursor": "#0d1017", "black": "#1b1f29", "red": "#f87171", "green": "#34d399", "yellow": "#facc15", "blue": "#60a5fa", "magenta": "#c084fc", "cyan": "#38bdf8", "white": "#e5e7eb", "brightBlack": "#6b7280", "brightRed": "#fca5a5", "brightGreen": "#6ee7b7", "brightYellow": "#fde68a", "brightBlue": "#93c5fd", "brightMagenta": "#d8b4fe", "brightCyan": "#7dd3fc", "brightWhite": "#ffffff", "selection": "#334155" }'

# One vhs run per variant and width: start-up dominates the time.
for variant in light dark nocolor plain; do
  for cols in 80 120; do
    files=$(ls "$golden"/"${filter}"*."$variant.$cols".ansi 2>/dev/null || true)
    [ -n "$files" ] || continue
    rows=0
    for f in $files; do n=$(wc -l <"$f"); [ "$n" -gt "$rows" ] && rows=$n; done
    rows=$((rows + 2))
    theme=$dark
    [ "$variant" = light ] && theme=$light
    tape=$(mktemp -t hoist-gallery).tape
    {
      echo "Output \"$out/.discard.gif\""
      echo 'Set Shell "bash"'
      echo 'Set FontSize 14'
      echo 'Set FontFamily "JetBrains Mono"'
      echo "Set Width $((cols * 9 + 68))" # exactly $cols columns with this font and padding
      echo "Set Height $((rows * 19 + 60))"
      echo 'Set Padding 20'
      echo 'Set TypingSpeed 1ms'
      echo "Set Theme $theme"
      echo 'Hide'
      echo "Type \"export PS1=''; tput civis\""
      echo 'Enter'
      for f in $files; do
        name=$(basename "$f" .ansi)
        echo "Hide"
        echo "Type \"clear; cat '$f'\""
        echo 'Enter'
        echo 'Sleep 400ms'
        echo 'Show'
        echo "Screenshot \"$out/$name.png\""
        echo 'Sleep 200ms' # the screenshot is taken on the next visible frame
      done
    } >"$tape"
    echo "rendering $variant at $cols columns ($(echo "$files" | wc -w | tr -d ' ') screens)"
    vhs "$tape" >/dev/null 2>&1 || { echo "vhs failed; tape kept at $tape" >&2; exit 1; }
    rm -f "$tape"
  done
done
rm -f "$out/.discard.gif"

# index.html: one section per screen, every variant side by side.
{
  echo '<!doctype html><meta charset="utf-8"><title>hoist screens</title>'
  echo '<style>body{font:14px system-ui;margin:24px;background:#f4f4f5;color:#18181b}h2{margin:32px 0 8px;font-size:16px}'
  echo '.row{display:flex;gap:12px;overflow-x:auto}.row figure{margin:0}figcaption{font-size:12px;color:#52525b}img{max-width:720px;border:1px solid #d4d4d8}</style>'
  echo '<h1>hoist screens</h1><p>Rendered from internal/ui/tui/testdata/golden by scripts/gallery.sh.</p>'
  for screen in $(for f in "$out"/*.png; do basename "$f"; done | sed 's/\.[a-z]*\.[0-9]*\.png$//' | sort -u); do
    echo "<h2 id=\"$screen\">$screen</h2>"
    for cols in 80 120; do
      echo '<div class="row">'
      for variant in light dark nocolor plain; do
        img="$screen.$variant.$cols.png"
        [ -f "$out/$img" ] && echo "<figure><img src=\"$img\" loading=\"lazy\"><figcaption>$variant · $cols</figcaption></figure>"
      done
      echo '</div>'
    done
  done
} >"$out/index.html"
echo "wrote $out/index.html"

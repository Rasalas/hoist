# Recorded by scripts/demo-gifs.sh; hoist demo needs no server.
# Without --fast, so spinners, task output and durations show.
Output output/demo/release.gif
Require hoist
Set Shell "bash"
Set FontSize 14
Set FontFamily "JetBrains Mono"
Set Width 968
Set Height 640
Set Padding 20
Set TypingSpeed 35ms
Set Theme { "name": "hoist-dark", "background": "#0d1017", "foreground": "#d6dae3", "cursor": "#d6dae3", "black": "#1b1f29", "red": "#f87171", "green": "#34d399", "yellow": "#facc15", "blue": "#60a5fa", "magenta": "#c084fc", "cyan": "#38bdf8", "white": "#e5e7eb", "brightBlack": "#6b7280", "brightRed": "#fca5a5", "brightGreen": "#6ee7b7", "brightYellow": "#fde68a", "brightBlue": "#93c5fd", "brightMagenta": "#d8b4fe", "brightCyan": "#7dd3fc", "brightWhite": "#ffffff", "selection": "#334155" }

Hide
Type "hoist demo --scenario release --norc shell" Enter
Sleep 3s
Type "clear" Enter
Sleep 300ms
Show
Type "hoist push" Enter
Sleep 3s
Enter
Sleep 9s
Hide
Type "exit" Enter
Sleep 500ms

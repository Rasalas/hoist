# Recorded by scripts/demo-gifs.sh; hoist demo needs no server.
Output output/demo/push.gif
Require hoist
Set Shell "bash"
Set FontSize 14
Set FontFamily "JetBrains Mono"
Set Width 968
Set Height 780
Set Padding 20
Set TypingSpeed 35ms
Set Theme { "name": "hoist-dark", "background": "#0d1017", "foreground": "#d6dae3", "cursor": "#d6dae3", "black": "#1b1f29", "red": "#f87171", "green": "#34d399", "yellow": "#facc15", "blue": "#60a5fa", "magenta": "#c084fc", "cyan": "#38bdf8", "white": "#e5e7eb", "brightBlack": "#6b7280", "brightRed": "#fca5a5", "brightGreen": "#6ee7b7", "brightYellow": "#fde68a", "brightBlue": "#93c5fd", "brightMagenta": "#d8b4fe", "brightCyan": "#7dd3fc", "brightWhite": "#ffffff", "selection": "#334155" }

Hide
Type "hoist demo --scenario push --norc shell" Enter
Sleep 3s
Type "clear" Enter
Sleep 300ms
Show
Type "hoist push" Enter
Sleep 4s
Up
Sleep 1s
Down Down Down
Sleep 800ms
Enter
Sleep 2s
Escape
Sleep 600ms
Escape
Sleep 600ms
Enter
Sleep 3s
Type "hoist rollback --list" Enter
Sleep 3s
Hide
Type "exit" Enter
Sleep 500ms

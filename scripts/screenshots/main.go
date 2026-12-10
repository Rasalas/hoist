// Command screenshots turns the hoist demo screens that scripts/screenshots.sh
// captured into the images in docs/images: freeze renders the terminal, this
// adds the window stage, the social card and the GIF, rsvg-convert and ffmpeg
// rasterize them. Run it through make screenshots.
package main

import (
	"encoding/base64"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Terminal colors of hoist's dark theme (scripts/gallery.sh), and the stage of the website motives.
const (
	termBG    = "#0d1017"
	fontSize  = 14
	lineH     = 1.2
	stageFont = `'JetBrains Mono', 'SF Mono', 'Fira Code', 'Cascadia Code', monospace`
)

type renderer struct {
	clock     time.Time
	in, work  string
	out       string
	fontsConf string
}

func main() {
	var r renderer
	var clock string
	flag.StringVar(&clock, "clock", "", "the demo's clock (RFC 3339); later times on screen are pinned to it")
	flag.StringVar(&r.in, "in", "", "folder of .ansi captures")
	flag.StringVar(&r.work, "work", "", "scratch folder")
	flag.StringVar(&r.out, "out", "docs/images", "output folder")
	flag.Parse()
	t, err := time.Parse(time.RFC3339, clock)
	if err != nil || r.in == "" || r.work == "" {
		fmt.Fprintln(os.Stderr, "usage: screenshots -clock RFC3339 -in DIR -work DIR [-out DIR]")
		os.Exit(2)
	}
	r.clock = t
	if err := r.run(); err != nil {
		fmt.Fprintln(os.Stderr, "screenshots:", err)
		os.Exit(1)
	}
}

// Durations come from the wall clock (the demo runs with --fast); they are
// pinned to values a paced demo run printed, in screen order.
var durations = map[string][]string{
	"release-done": {"2.7s", "0.2s", "0.1s", "1.4s", "0.0s", "1.4s", "0.5s", "6.9s"},
	"gif-done":     {"0.8s"},
}

type motive struct {
	capture, name, title, from string
}

var motives = []motive{
	{capture: "push-plan", name: "push", title: "acme-shop — hoist push"},
	{capture: "drift-merged", name: "drift", title: "acme-shop — hoist push", from: "Plan  "},
	{capture: "release-done", name: "release", title: "acme-shop — hoist push", from: "Release  "},
	{capture: "picker", name: "picker", title: "acme-shop — hoist init"},
}

func (r *renderer) run() error {
	if err := os.MkdirAll(r.out, 0o755); err != nil {
		return err
	}
	// Hero: the push plan in a plain window, with the font embedded.
	hero, err := r.freeze("push-plan", "hero", "", true, "--window", "--border.radius", "10", "--padding", "20,28,24,28",
		"--border.width", "1", "--border.color", "#252a36")
	if err != nil {
		return err
	}
	if err := r.fonts(hero); err != nil {
		return err
	}
	if err := r.write("hero.svg", hero); err != nil {
		return err
	}
	if err := r.png(hero, "hero@2x.png", 2); err != nil {
		return err
	}

	for _, m := range motives {
		inner, err := r.freeze(m.capture, "screen", m.from, true, "--padding", "0")
		if err != nil {
			return err
		}
		if err := r.write("site-"+m.name+".svg", stage(inner, m.title, true)); err != nil {
			return err
		}
		if err := r.png(stage(inner, m.title, false), "site-"+m.name+"@2x.png", 2); err != nil {
			return err
		}
	}

	inner, err := r.freeze("push-plan", "screen", "", true, "--padding", "0")
	if err != nil {
		return err
	}
	if err := r.png(card(inner), "social-card.png", 1); err != nil {
		return err
	}
	return r.gif()
}

// freeze renders one capture to SVG with hoist's dark terminal colors, from
// the line that contains from (all when empty); trim drops the empty rows below.
func (r *renderer) freeze(capture, variant, from string, trim bool, args ...string) (string, error) {
	pinKey := capture
	if strings.HasPrefix(capture, "gif-") {
		pinKey = "gif-" + capture[strings.LastIndex(capture, "-")+1:]
	}
	raw, err := os.ReadFile(filepath.Join(r.in, capture+".ansi"))
	if err != nil {
		return "", err
	}
	text, err := r.normalize(string(raw), pinKey, from, trim)
	if err != nil {
		return "", fmt.Errorf("%s: %w", capture, err)
	}
	src := filepath.Join(r.work, capture+".norm.ansi")
	dst := filepath.Join(r.work, capture+"."+variant+".svg")
	if err := os.WriteFile(src, []byte(text), 0o644); err != nil {
		return "", err
	}
	cmd := exec.Command("freeze", append([]string{src, "-l", "ansi", "-o", dst, "--background", termBG, "--margin", "0",
		"--font.size", strconv.Itoa(fontSize), "--line-height", fmt.Sprint(lineH)}, args...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("freeze %s: %v\n%s", capture, err, out)
	}
	b, err := os.ReadFile(dst)
	return string(b), err
}

var (
	stampRE    = regexp.MustCompile(`\d{8}T\d{6}Z`)
	dateRE     = regexp.MustCompile(`\d{4}-\d{2}-\d{2} \d{2}:\d{2}`)
	durationRE = regexp.MustCompile(`\d+\.\d+s\b`) // no leading \b: an SGR code ends in m
	sgrRE      = regexp.MustCompile(`\x1b\[([0-9;]*)m`)
	plainRE    = regexp.MustCompile(`\x1b\[[0-9;]*m`)
)

// normalize pins what the wall clock put on screen and rewrites SGR codes,
// since freeze ignores 49 (default background).
func (r *renderer) normalize(s, pinKey, from string, trim bool) (string, error) {
	if m := regexp.MustCompile(`(?m)^(bash|zsh|sh): .*`).FindString(plainRE.ReplaceAllString(s, "")); m != "" {
		return "", fmt.Errorf("the shell printed %q into the screen", m)
	}
	pin := r.clock.UTC()
	s = stampRE.ReplaceAllStringFunc(s, func(m string) string {
		if t, err := time.Parse("20060102T150405Z", m); err == nil && t.After(pin) {
			return pin.Format("20060102T150405Z")
		}
		return m
	})
	s = dateRE.ReplaceAllStringFunc(s, func(m string) string {
		if t, err := time.Parse("2006-01-02 15:04", m); err == nil && t.After(pin) {
			return pin.Format("2006-01-02 15:04")
		}
		return m
	})
	want := durations[pinKey]
	found := durationRE.FindAllString(plainRE.ReplaceAllString(s, ""), -1)
	if len(found) != len(want) && (len(want) > 0 || pinKey == "release-done") {
		return "", fmt.Errorf("found %d durations %v, expected %d: update durations in scripts/screenshots", len(found), found, len(want))
	}
	if len(want) > 0 {
		i := 0
		s = durationRE.ReplaceAllStringFunc(s, func(string) string { i++; return want[i-1] })
	}
	s = rewriteSGR(s)

	lines := strings.Split(strings.TrimSuffix(s, "\n"), "\n")
	if from != "" {
		for i, l := range lines {
			if strings.Contains(plainRE.ReplaceAllString(l, ""), from) {
				lines = lines[i:]
				break
			}
		}
	}
	if trim {
		for len(lines) > 0 && strings.TrimSpace(plainRE.ReplaceAllString(lines[len(lines)-1], "")) == "" {
			lines = lines[:len(lines)-1]
		}
		// The shell's next prompt is not part of the screen.
		if n := len(lines); n > 0 && strings.TrimSpace(plainRE.ReplaceAllString(lines[n-1], "")) == "$" {
			lines = lines[:n-1]
			for len(lines) > 0 && strings.TrimSpace(plainRE.ReplaceAllString(lines[len(lines)-1], "")) == "" {
				lines = lines[:len(lines)-1]
			}
		}
	}
	return strings.Join(lines, "\n") + "\n", nil
}

// rewriteSGR tracks the attributes and re-emits them after a reset wherever
// a code turns one off, so freeze only has to understand 0.
func rewriteSGR(s string) string {
	var fg, bg string
	attrs := map[string]bool{}
	return sgrRE.ReplaceAllStringFunc(s, func(m string) string {
		ps := strings.Split(sgrRE.FindStringSubmatch(m)[1], ";")
		reset := false
		for i := 0; i < len(ps); i++ {
			switch p := ps[i]; p {
			case "", "0":
				fg, bg, attrs, reset = "", "", map[string]bool{}, true
			case "1", "2", "3", "4", "7", "9":
				attrs[p] = true
			case "22":
				delete(attrs, "1")
				delete(attrs, "2")
				reset = true
			case "23", "24", "27", "29":
				delete(attrs, map[string]string{"23": "3", "24": "4", "27": "7", "29": "9"}[p])
				reset = true
			case "39":
				fg, reset = "", true
			case "49":
				bg, reset = "", true
			case "38", "48":
				n := 3
				if i+1 < len(ps) && ps[i+1] == "2" {
					n = 5
				}
				end := min(i+n, len(ps)-1)
				v := strings.Join(ps[i:end+1], ";")
				if p == "38" {
					fg = v
				} else {
					bg = v
				}
				i = end
			default:
				if len(p) == 2 && (p[0] == '3' || p[0] == '9') {
					fg = p
				} else if len(p) >= 2 && (p[0] == '4' || strings.HasPrefix(p, "10")) {
					bg = p
				}
			}
		}
		var b strings.Builder
		if reset {
			b.WriteString("\x1b[0m")
		}
		keys := make([]string, 0, len(attrs))
		for k := range attrs {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			b.WriteString("\x1b[" + k + "m")
		}
		if fg != "" {
			b.WriteString("\x1b[" + fg + "m")
		}
		if bg != "" {
			b.WriteString("\x1b[" + bg + "m")
		}
		if b.Len() == 0 {
			return "\x1b[0m"
		}
		return b.String()
	})
}

var (
	rootRE    = regexp.MustCompile(`<svg width="([0-9.]+)" height="([0-9.]+)"[^>]*>`)
	headerRE  = regexp.MustCompile(`(?s)^.*?(<svg width=)`)
	styleRE   = regexp.MustCompile(`(?s)<style>.*?</style>`)
	bgRectRE  = regexp.MustCompile(`<rect width="[0-9.]+" height="[0-9.]+" fill="` + termBG + `" x="0.00px" y="0.00px"/>`)
	fontB64RE = regexp.MustCompile(`base64,([A-Za-z0-9+/=]+)`)
)

// nest turns a freeze SVG into an element that fits the box, aligned top left,
// without its background and font (the stage supplies both).
func nest(svg string, x, y, w, h, maxScale float64) (string, float64) {
	svg = headerRE.ReplaceAllString(svg, "$1")
	svg = styleRE.ReplaceAllString(svg, "")
	svg = bgRectRE.ReplaceAllString(svg, "")
	m := rootRE.FindStringSubmatch(svg)
	iw, _ := strconv.ParseFloat(m[1], 64)
	ih, _ := strconv.ParseFloat(m[2], 64)
	s := min(w/iw, h/ih, maxScale)
	root := fmt.Sprintf(`<svg x="%.2f" y="%.2f" width="%.2f" height="%.2f" viewBox="0 0 %s %s" preserveAspectRatio="xMinYMin meet" overflow="hidden">`,
		x, y, iw*s, ih*s, m[1], m[2])
	return strings.Replace(svg, m[0], root, 1), s
}

// fontStyle is the stage's font: Google Fonts for the published SVG (like
// the website's other project images), the local font file only when rasterizing.
func fontStyle(web bool) string {
	imp := ""
	if web {
		imp = "@import url('https://fonts.googleapis.com/css2?family=JetBrains+Mono:wght@400;700&amp;display=swap');\n      "
	}
	return "<style>\n      " + imp + "text { font-family: " + stageFont + "; }\n    </style>"
}

// window draws the website motives' terminal window: shadow, body, title bar, traffic lights.
func window(x, y, w, h float64, title string) string {
	return fmt.Sprintf(`  <g transform="translate(%[1]g, %[2]g)">
    <rect x="4" y="4" width="%[3]g" height="%[4]g" rx="10" fill="#000" opacity="0.35"/>
    <rect width="%[3]g" height="%[4]g" rx="10" fill="url(#windowBg)"/>
    <rect width="%[3]g" height="36" rx="10" fill="#2a2a3c"/>
    <rect y="26" width="%[3]g" height="10" fill="#2a2a3c"/>
    <circle cx="20" cy="18" r="6" fill="#ff5f57"/>
    <circle cx="40" cy="18" r="6" fill="#febc2e"/>
    <circle cx="60" cy="18" r="6" fill="#28c840"/>
    <text x="%[5]g" y="23" text-anchor="middle" font-size="12" fill="#888">%[6]s</text>
  </g>
`, x, y, w, h, w/2, title)
}

const gradients = `    <linearGradient id="bg" x1="0" y1="0" x2="0" y2="1">
      <stop offset="0%" stop-color="#1a1a2e"/>
      <stop offset="100%" stop-color="#16131e"/>
    </linearGradient>
    <linearGradient id="windowBg" x1="0" y1="0" x2="0" y2="1">
      <stop offset="0%" stop-color="#1e1e2e"/>
      <stop offset="100%" stop-color="#181825"/>
    </linearGradient>`

// stage is a website motive: 840×520, the window at 24,24, the screen inside.
func stage(inner, title string, web bool) string {
	screen, _ := nest(inner, 44, 76, 752, 404, 1)
	return `<svg xmlns="http://www.w3.org/2000/svg" width="840" height="520" viewBox="0 0 840 520">
  <defs>
    ` + fontStyle(web) + "\n" + gradients + `
  </defs>
  <rect width="840" height="520" fill="url(#bg)"/>
` + window(24, 24, 792, 472, title) + "  " + screen + "\n</svg>\n"
}

// card is the 1200×630 social preview: name, tagline and the push plan, cut off at the bottom.
func card(inner string) string {
	screen, _ := nest(inner, 96, 286, 1008, 1000, 1.45)
	return `<svg xmlns="http://www.w3.org/2000/svg" width="1200" height="630" viewBox="0 0 1200 630">
  <defs>
    ` + fontStyle(false) + "\n" + gradients + `
  </defs>
  <rect width="1200" height="630" fill="url(#bg)"/>
  <text x="72" y="112" font-size="64" font-weight="700" fill="#f4f4f5">hoist</text>
  <text x="72" y="164" font-size="26" fill="#c0b8b0">Deploy what changed in git to FTP, SFTP and SSH servers.</text>
  <text x="72" y="204" font-size="18" fill="#38bdf8">plan · drift check · backups · rollback</text>
` + window(72, 240, 1056, 480, "acme-shop — hoist push") + "  " + screen + "\n</svg>\n"
}

// fonts extracts the JetBrains Mono that freeze embeds, so rsvg-convert renders with
// the same font on every machine instead of whatever fontconfig finds.
func (r *renderer) fonts(svg string) error {
	m := fontB64RE.FindStringSubmatch(svg)
	if m == nil {
		return fmt.Errorf("freeze embedded no font")
	}
	ttf, err := base64.StdEncoding.DecodeString(m[1])
	if err != nil {
		return err
	}
	dir := filepath.Join(r.work, "fonts")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "JetBrainsMono-Regular.ttf"), ttf, 0o644); err != nil {
		return err
	}
	r.fontsConf = filepath.Join(r.work, "fonts.conf")
	conf := `<?xml version="1.0"?><!DOCTYPE fontconfig SYSTEM "fonts.dtd"><fontconfig><dir>` + dir +
		`</dir><cachedir>` + filepath.Join(r.work, "fontcache") + `</cachedir></fontconfig>`
	return os.WriteFile(r.fontsConf, []byte(conf), 0o644)
}

func (r *renderer) png(svg, name string, zoom int) error {
	return r.raster(svg, filepath.Join(r.out, name), zoom)
}

func (r *renderer) raster(svg, dst string, zoom int) error {
	src := filepath.Join(r.work, filepath.Base(dst)+".svg")
	if err := os.WriteFile(src, []byte(svg), 0o644); err != nil {
		return err
	}
	cmd := exec.Command("rsvg-convert", "-z", strconv.Itoa(zoom), "-o", dst, src)
	cmd.Env = append(os.Environ(), "FONTCONFIG_FILE="+r.fontsConf)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("rsvg-convert %s: %v\n%s", dst, err, out)
	}
	return nil
}

func (r *renderer) write(name, content string) error {
	return os.WriteFile(filepath.Join(r.out, name), []byte(content), 0o644)
}

// gif assembles push.gif from the captured frames, each held for its own time.
func (r *renderer) gif() error {
	hold := map[string]string{"prompt": "0.8", "type": "0.09", "plan": "2.8", "files": "1.4", "diff": "2.8", "back": "1.0", "done": "4.0"}
	frames, err := filepath.Glob(filepath.Join(r.in, "gif-*.ansi"))
	if err != nil || len(frames) == 0 {
		return fmt.Errorf("no GIF frames in %s", r.in)
	}
	sort.Strings(frames)
	dir := filepath.Join(r.work, "gif")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	var list strings.Builder
	last := ""
	for _, f := range frames {
		capture := strings.TrimSuffix(filepath.Base(f), ".ansi")
		kind := capture[strings.LastIndex(capture, "-")+1:]
		svg, err := r.freeze(capture, "frame", "", false, "--window", "--border.radius", "0", "--padding", "16,20,8,20", "--width", "780")
		if err != nil {
			return err
		}
		png := filepath.Join(dir, capture+".png")
		if err := r.raster(svg, png, 1); err != nil {
			return err
		}
		fmt.Fprintf(&list, "file '%s'\nduration %s\n", png, hold[kind])
		last = png
	}
	fmt.Fprintf(&list, "file '%s'\n", last) // the concat demuxer drops the last duration otherwise
	listFile := filepath.Join(dir, "frames.txt")
	if err := os.WriteFile(listFile, []byte(list.String()), 0o644); err != nil {
		return err
	}
	cmd := exec.Command("ffmpeg", "-v", "error", "-y", "-f", "concat", "-safe", "0", "-i", listFile,
		"-vf", "split[a][b];[a]palettegen=max_colors=64:stats_mode=full[p];[b][p]paletteuse=dither=none",
		"-fps_mode", "vfr", "-loop", "0", "-bitexact", filepath.Join(r.out, "push.gif"))
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("ffmpeg: %v\n%s", err, out)
	}
	return nil
}

// Package format renders sizes, durations and paths for both plain and TUI output.
package format

import (
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Size renders bytes as "0 B", "1.4 KB", "142 KB", "2.8 MB".
func Size(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	v := float64(n)
	for _, u := range []string{"KB", "MB", "GB", "TB"} {
		v /= unit
		if v < unit || u == "TB" {
			if v >= 100 {
				return fmt.Sprintf("%.0f %s", v, u)
			}
			return fmt.Sprintf("%.1f %s", v, u)
		}
	}
	return ""
}

// ParseSize reads "5242880", "512K", "5M", "5MB", "5MiB" or "1G"; units are powers of 1024.
func ParseSize(s string) (int64, error) {
	t := strings.ToUpper(strings.TrimSpace(s))
	t = strings.TrimSuffix(strings.TrimSuffix(t, "B"), "I")
	mult := int64(1)
	if t != "" {
		if i := strings.IndexByte("KMGT", t[len(t)-1]); i >= 0 {
			mult = int64(1) << (10 * (i + 1))
			t = strings.TrimSpace(t[:len(t)-1])
		}
	}
	n, err := strconv.ParseFloat(t, 64)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("invalid size %q (examples: 5MiB, 512K, 1048576)", s)
	}
	return int64(n * float64(mult)), nil
}

// Duration renders "0.2s", "12s", "1m05s".
func Duration(d time.Duration) string {
	switch {
	case d < 10*time.Second:
		return fmt.Sprintf("%.1fs", d.Seconds())
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	default:
		return fmt.Sprintf("%dm%02ds", int(d.Minutes()), int(d.Seconds())%60)
	}
}

// Clock renders an elapsed time as mm:ss.
func Clock(d time.Duration) string {
	s := int(d.Seconds())
	return fmt.Sprintf("%02d:%02d", s/60, s%60)
}

// LeftTruncate shortens a path from the left so the file name survives:
// "wp-content/themes/acme/header.php" -> "…/acme/header.php".
func LeftTruncate(p string, width int, ellipsis string) string {
	if utf8.RuneCountInString(p) <= width || width <= 0 {
		return p
	}
	parts := strings.Split(p, "/")
	out := parts[len(parts)-1]
	for i := len(parts) - 2; i >= 0; i-- {
		next := parts[i] + "/" + out
		if utf8.RuneCountInString(ellipsis+"/"+next) > width {
			break
		}
		out = next
	}
	out = ellipsis + "/" + out
	if r := []rune(out); len(r) > width {
		return ellipsis + string(r[len(r)-width+utf8.RuneCountInString(ellipsis):])
	}
	return out
}

// MiddleTruncate shortens s in the middle: "/var/www/…/httpdocs".
func MiddleTruncate(s string, width int, ellipsis string) string {
	r := []rune(s)
	if len(r) <= width || width <= 0 {
		return s
	}
	e := utf8.RuneCountInString(ellipsis)
	if width <= e {
		return string(r[:width])
	}
	left := (width - e) / 2
	right := width - e - left
	return string(r[:left]) + ellipsis + string(r[len(r)-right:])
}

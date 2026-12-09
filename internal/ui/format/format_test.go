package format

import (
	"testing"
	"time"
)

func TestSize(t *testing.T) {
	for n, want := range map[int64]string{0: "0 B", 1023: "1023 B", 1434: "1.4 KB", 145408: "142 KB", 2936013: "2.8 MB"} {
		if got := Size(n); got != want {
			t.Errorf("Size(%d) = %q, want %q", n, got, want)
		}
	}
}

func TestDuration(t *testing.T) {
	for d, want := range map[time.Duration]string{200 * time.Millisecond: "0.2s", 12 * time.Second: "12s", 65 * time.Second: "1m05s"} {
		if got := Duration(d); got != want {
			t.Errorf("Duration(%v) = %q, want %q", d, got, want)
		}
	}
}

func TestTruncate(t *testing.T) {
	if got := LeftTruncate("wp-content/themes/acme/header.php", 20, "…"); got != "…/acme/header.php" {
		t.Errorf("LeftTruncate = %q", got)
	}
	if got := LeftTruncate("short.php", 20, "…"); got != "short.php" {
		t.Errorf("LeftTruncate short = %q", got)
	}
	if got := LeftTruncate("a/averyveryverylongfilename.php", 10, "…"); len([]rune(got)) != 10 {
		t.Errorf("LeftTruncate long name = %q", got)
	}
	if got := MiddleTruncate("/var/www/vhosts/acme/httpdocs", 20, "…"); got != "/var/www/…/httpdocs" && len([]rune(got)) != 20 {
		t.Errorf("MiddleTruncate = %q", got)
	}
}

func TestParseSize(t *testing.T) {
	for in, want := range map[string]int64{"5242880": 5 << 20, "5MiB": 5 << 20, "5M": 5 << 20, "5 MB": 5 << 20, "512k": 512 << 10, "1.5G": 3 << 29, "100B": 100} {
		if got, err := ParseSize(in); err != nil || got != want {
			t.Errorf("ParseSize(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, in := range []string{"", "five", "-1M", "5X"} {
		if _, err := ParseSize(in); err == nil {
			t.Errorf("ParseSize(%q) should fail", in)
		}
	}
}

package version

import (
	"runtime/debug"
	"strings"
	"testing"
)

func TestFromBuildInfo(t *testing.T) {
	cases := []struct {
		main string
		want string
	}{
		{"v0.3.1", "0.3.1"}, // go install github.com/rasalas/hoist@v0.3.1
		{"(devel)", Dev},    // go build in a checkout
		{"", Dev},
		{"v0.3.2-0.20261210120000-abcdef123456", "0.3.2-0.20261210120000-abcdef123456"},
	}
	for _, c := range cases {
		bi := &debug.BuildInfo{Main: debug.Module{Version: c.main}, Settings: []debug.BuildSetting{
			{Key: "vcs.revision", Value: "abc123"}, {Key: "vcs.time", Value: "2026-12-10T09:15:00Z"}, {Key: "vcs.modified", Value: "true"}}}
		i := fromBuildInfo(bi)
		if i.Version != c.want || i.Commit != "abc123" || i.Date != "2026-12-10T09:15:00Z" || !i.Modified || i.Release {
			t.Errorf("%q: %+v", c.main, i)
		}
	}
}

func TestLdflagsWin(t *testing.T) {
	version, commit, date = "v1.2.3", "deadbeef", "2026-12-10T09:15:00Z"
	defer func() { version, commit, date = "", "", "" }()
	i := Get()
	if i.Version != "1.2.3" || !i.Release || i.Commit != "deadbeef" {
		t.Fatalf("%+v", i)
	}
	s := i.String()
	for _, want := range []string{"hoist 1.2.3\n", "commit  deadbeef\n", "built   2026-12-10T09:15:00Z\n", "go      go"} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q in\n%s", want, s)
		}
	}
}

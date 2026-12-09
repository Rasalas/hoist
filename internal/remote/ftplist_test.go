package remote

import (
	"io/fs"
	"net/textproto"
	"sort"
	"strings"
	"testing"
	"time"
)

// fakeFTP answers listing commands like a particular server would.
type fakeFTP struct {
	files    []string // names in the current folder
	mlsd     bool
	mlsdDots bool   // MLSD shows dotfiles
	listA    string // "ok", "path" (reads -a as a file name), "refuse", "ignore" (behaves like LIST)
	calls    []string
}

func (f *fakeFTP) run(cmd string) ([]Entry, error) {
	f.calls = append(f.calls, cmd)
	var names []string
	dots := false
	switch cmd {
	case "MLSD":
		if !f.mlsd {
			return nil, &textproto.Error{Code: 500, Msg: "Unknown command"}
		}
		dots = f.mlsdDots
		names = append(names, ".", "..")
	case "LIST -a":
		switch f.listA {
		case "refuse":
			return nil, &textproto.Error{Code: 550, Msg: "-a: No such file or directory"}
		case "path":
			for _, n := range f.files {
				if n == "-a" {
					return []Entry{{Name: "-a"}}, nil
				}
			}
			return nil, nil
		case "ok":
			dots = true
			names = append(names, ".", "..")
		}
	}
	for _, n := range f.files {
		if dots || !strings.HasPrefix(n, ".") {
			names = append(names, n)
		}
	}
	var out []Entry
	for _, n := range names {
		out = append(out, Entry{Name: n})
	}
	return out, nil
}

func names(es []Entry) string {
	var s []string
	for _, e := range es {
		s = append(s, e.Name)
	}
	sort.Strings(s)
	return strings.Join(s, ",")
}

func TestListerChoosesAMethodThatShowsDotfiles(t *testing.T) {
	cases := []struct {
		name   string
		server fakeFTP
		want   listMethod
	}{
		{"pure-ftpd and vsftpd: no MLSD, LIST -a", fakeFTP{listA: "ok"}, methodListA},
		{"ProFTPD: MLSD with dotfiles", fakeFTP{mlsd: true, mlsdDots: true, listA: "ok"}, methodMLSD},
		{"MLSD hides dotfiles", fakeFTP{mlsd: true, listA: "ok"}, methodListA},
		{"MLSD with dotfiles, -a read as a path", fakeFTP{mlsd: true, mlsdDots: true, listA: "path"}, methodMLSD},
		{"no MLSD, -a refused", fakeFTP{listA: "refuse"}, methodList},
		{"no MLSD, -a read as a path", fakeFTP{listA: "path"}, methodList},
		{"no MLSD, -a ignored", fakeFTP{listA: "ignore"}, methodListA},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := tc.server
			srv.files = []string{".htaccess", "-a", "a b.php", "ümlaut.txt"}
			l := lister{mlsd: srv.mlsd}
			got, err := l.list(srv.run)
			if err != nil {
				t.Fatal(err)
			}
			if l.method != tc.want {
				t.Errorf("method = %v, want %v (calls %v)", l.method, tc.want, srv.calls)
			}
			want := "-a,.htaccess,a b.php,ümlaut.txt"
			if tc.want == methodList || srv.listA == "ignore" {
				want = "-a,a b.php,ümlaut.txt" // nothing shows dotfiles on such a server
			}
			if names(got) != want {
				t.Errorf("entries = %s, want %s", names(got), want)
			}
			srv.calls = nil
			if _, err := l.list(srv.run); err != nil || len(srv.calls) != 1 {
				t.Errorf("a decided method needs one command per listing, got %v (%v)", srv.calls, err)
			}
		})
	}
}

func TestListerKeepsProbingUntilADotfileDecides(t *testing.T) {
	srv := fakeFTP{mlsd: true, listA: "ok", files: []string{"index.php"}}
	l := lister{mlsd: true}
	for i := 0; i < 3; i++ {
		got, err := l.list(srv.run)
		if err != nil || names(got) != "index.php" {
			t.Fatalf("list = %s, %v", names(got), err)
		}
	}
	if l.method != methodUnknown {
		t.Fatalf("no dotfile seen yet, method should stay open, got %v", l.method)
	}
	srv.files = []string{".htaccess", "index.php"}
	got, _ := l.list(srv.run)
	if l.method != methodListA || names(got) != ".htaccess,index.php" {
		t.Errorf("method %v, entries %s", l.method, names(got))
	}
}

func TestListerEmptyFolderStaysUndecidedWithoutDotDirs(t *testing.T) {
	srv := fakeFTP{listA: "path"}
	l := lister{}
	if got, err := l.list(srv.run); err != nil || len(got) != 0 {
		t.Fatalf("%v %v", got, err)
	}
	if l.method != methodUnknown {
		t.Errorf("an empty folder proves nothing, got %v", l.method)
	}
}

func TestParseListingFormats(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	unix := []string{
		"total 12",
		"drwxr-xr-x   2 hoist    hoist        4096 Dec 10 11:45 sub dir",
		"-rw-r--r--   1 hoist    hoist           7 Dec 10 11:45 ümlaut file.txt",
		"-rw-r-----   1 hoist    hoist         120 Mar  2  2024 .htaccess",
		"lrwxrwxrwx   1 hoist    hoist          10 Dec 10 11:45 current -> releases/1",
	}
	es := parseListing("LIST", unix, now)
	if len(es) != 4 {
		t.Fatalf("entries %+v", es)
	}
	if !es[0].IsDir || es[0].Name != "sub dir" || es[1].Name != "ümlaut file.txt" || es[1].Size != 7 || es[1].Mode != 0o644 {
		t.Errorf("unix: %+v %+v", es[0], es[1])
	}
	if es[2].Mode != fs.FileMode(0o640) || es[2].ModTime.Year() != 2024 || !es[3].IsLink || es[3].Name != "current" {
		t.Errorf("unix: %+v %+v", es[2], es[3])
	}
	dos := []string{
		"12-10-26  09:30AM       <DIR>          my folder",
		"12-10-26  09:31AM                 1234 web.config",
		"12-10-2026  14:05                   12 .htaccess",
	}
	es = parseListing("LIST", dos, now)
	if len(es) != 3 || !es[0].IsDir || es[0].Name != "my folder" || es[1].Size != 1234 || es[2].Name != ".htaccess" || es[2].ModTime.Hour() != 14 {
		t.Errorf("dos: %+v", es)
	}
	mlsd := []string{
		"modify=20261210114511;perm=flcdmpe;type=cdir;UNIX.mode=0755; .",
		"modify=20261210114511;perm=adfrw;size=1;type=file;UNIX.mode=0600; a b.txt",
	}
	es = parseListing("MLSD", mlsd, now)
	if len(es) != 2 || es[1].Name != "a b.txt" || es[1].Mode != 0o600 || es[1].ModTime.Second() != 11 {
		t.Errorf("mlsd: %+v", es)
	}
}

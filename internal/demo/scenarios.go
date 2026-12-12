package demo

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/rasalas/hoist/internal/app"
	"github.com/rasalas/hoist/internal/meta"
)

// Scenario is one sample project: what it shows and how to set it up.
type Scenario struct {
	Name    string
	Summary string
	// Steps are the commands with something to show in this project, in the
	// order to run them.
	Steps []Step
	// Fail is a task command (substring) that fails once.
	Fail  string
	setup func(b *builder)
}

// Step is one hoist command to try.
type Step struct {
	Title string // what a person gets, in plain words
	Args  []string
	// Tip says what to look for on the command's screens.
	Tip string
	// Group is the heading of the step in the menu of hoist demo; "" leaves
	// it to the menu after a command and to hoist demo <command>.
	Group string
	// Needs: the command cannot run without these arguments, so the bare
	// command gets them.
	Needs bool
	// First: it has something to show only until another command changed the
	// project or the server.
	First bool
}

// Line is the step as a person would type it.
func (s Step) Line() string { return "hoist " + strings.Join(s.Args, " ") }

// Short is Line without the flags when it is long.
func (s Step) Short() string {
	if l := s.Line(); len(l) <= 30 {
		return l
	}
	for i, a := range s.Args {
		if strings.HasPrefix(a, "-") {
			return "hoist " + strings.Join(s.Args[:i], " ")
		}
	}
	return s.Line()
}

// The headings of the menu, in order.
const (
	groupDeploy  = "Deploy"
	groupLook    = "Look and undo"
	groupServer  = "Someone else changed the server"
	groupGuard   = "Guard rails"
	groupRelease = "Releases over SSH"
	groupSetup   = "Setup"
)

var groups = []string{groupDeploy, groupLook, groupServer, groupGuard, groupRelease, groupSetup}

// ShellScenario is the project of hoist demo shell.
const ShellScenario = "shop"

// Entry is a step in the menu of hoist demo.
type Entry struct {
	Step
	Scenario string
}

// Entries are the steps of the menu, by group.
func Entries() []Entry {
	var out []Entry
	for _, g := range groups {
		for _, sc := range Scenarios() {
			for _, st := range sc.Steps {
				if st.Group == g {
					out = append(out, Entry{Step: st, Scenario: sc.Name})
				}
			}
		}
	}
	return out
}

// For picks the project in which a command has something to show: the first
// with a step for it, and before that one whose step's flags were all given.
// flags are the names of the flags given.
func For(command string, flags []string) (Scenario, Step, bool) {
	best, sc, step := 0, Scenario{}, Step{}
	for _, s := range Scenarios() {
		for _, st := range s.Steps {
			if st.Args[0] != command {
				continue
			}
			score := 1
			for _, a := range st.Args[1:] {
				if name, ok := strings.CutPrefix(a, "--"); ok {
					if !slices.Contains(flags, name) {
						score = 1
						break
					}
					score += 2
				}
			}
			if len(st.Args) == 1 {
				score++ // the plain command before one with other flags
			}
			if score > best {
				best, sc, step = score, s, st
			}
		}
	}
	return sc, step, best > 0
}

func args(line string) []string { return strings.Fields(line) }

// Scenarios lists every sample project.
func Scenarios() []Scenario {
	return []Scenario{
		{Name: "push", Summary: "A normal push: changed and new files, new folders, an updated vendor/ package, a delete",
			Steps: []Step{
				{Title: "Push a few changes", Args: args("push"), Group: groupDeploy, Tip: "up goes into the files, enter shows a diff, d arms the delete"},
				{Title: "See what is not deployed yet", Args: args("status"), Group: groupLook, Tip: "compares git with the commit on the server"}},
			setup: func(b *builder) {
				shopV1(b)
				b.push(app.PushOptions{Range: app.Range{All: true}})
				shopV2(b)
			}},
		{Name: "long", Summary: "Plans with folders: 270 new files, and docs/, docker/ and scripts/ that once went to the server",
			Steps: []Step{
				{Title: "Push 270 files in folders", Args: args("push"), Group: groupDeploy, Tip: "up goes into the list, enter opens a folder, space leaves it out"},
				{Title: "Remove ignored files from the server", Args: args("clean --ignored"), Group: groupDeploy, Tip: "docs/, docker/ and scripts/ went up before they were ignored"}},
			setup: func(b *builder) {
				shopV1(b)
				devFiles(b)
				b.push(app.PushOptions{Range: app.Range{All: true}})
				b.write(".hoist/config.toml", filephaseConfig+ignoreDev)
				b.remove("docs/todo/060-giftcards.md") // a copy git no longer has
				longPlan(b)
			}},
		{Name: "rollback", Summary: "Undo the last push from its backup",
			Steps: []Step{
				{Title: "Undo the last push", Args: args("rollback"), Group: groupLook, Tip: "puts the files back from the backup the push made"},
				{Title: "List the pushes you can undo", Args: args("rollback --list")}},
			setup: func(b *builder) {
				shopV1(b)
				b.push(app.PushOptions{Range: app.Range{All: true}})
				shopV2(b)
				b.push(app.PushOptions{Delete: true})
			}},
		{Name: "browse", Summary: "Navigate the server: g downloads, e edits, n creates a folder",
			Steps: []Step{
				{Title: "Look around on the server", Args: args("browse"), Group: groupLook, Tip: "g downloads, e edits a file, n creates a folder, q leaves"},
				{Title: "Download photos that are not in git", Args: args("get media/2026"), Needs: true},
				{Title: "Edit one file on the server", Args: args("edit .htaccess"), Needs: true, Tip: "opens your editor, then shows the diff before it uploads"},
				{Title: "List a folder", Args: args("ls media/2026/12")},
				{Title: "Copy the whole site to this computer", Args: args("backup")}},
			setup: browse},
		{Name: "drift", Summary: "Someone edited the footer on the server; p in the review merges it cleanly",
			Steps: []Step{
				{Title: "Keep a fix made on the server", Args: args("push"), Group: groupServer, Tip: "up to the footer, p merges the server's change, then upload"},
				{Title: "Merge the server's change into your file", Args: args("pull"), First: true}},
			setup: func(b *builder) { drift(b, "2026") }},
		{Name: "drift-conflict", Summary: "The server and your commit changed the same line; merging ends in a conflict",
			Steps: []Step{
				{Title: "Both changed the same line", Args: args("pull"), Group: groupServer, Tip: "the file gets conflict markers, as in git"},
				{Title: "Push over a change on the server", Args: args("push"), First: true, Tip: "the push stops; p on the footer tries the merge"}},
			setup: func(b *builder) { drift(b, "") }},
		{Name: "overlay", Summary: "An earlier push uploaded uncommitted files; the next push puts git's version back",
			Steps: []Step{
				{Title: "Clear up after an uncommitted upload", Args: args("push"), Group: groupServer, Tip: "a debug.php that is in no commit goes, the header becomes git's again"}},
			setup: overlay},
		{Name: "edited", Summary: "Someone edited, deleted and uploaded files by hand; git and a snapshot know the real ones",
			Steps: []Step{
				{Title: "Compare every file on the server", Args: args("verify --extra"), Group: groupServer, Tip: "one file edited, one deleted, one that is not in git"},
				{Title: "Put the site back from a snapshot", Args: args("restore"), Tip: "the snapshot hoist backup made before the edits"}},
			setup: edited},
		{Name: "risky", Summary: "A database dump, an .env file, phpinfo.php and tests/ on LIVE: left out until r",
			Steps: []Step{
				{Title: "Keep a database dump off the site", Args: args("push"), Group: groupGuard, Tip: "a dump, .env.production, phpinfo.php and tests/ are left out until r"}},
			setup: risky},
		{Name: "mass-delete", Summary: "A commit removed the old blog: 84 deletes need m in the review",
			Steps: []Step{
				{Title: "Delete 84 files at once", Args: args("push --delete"), Group: groupGuard, Tip: "unusually many deletes wait until m confirms them"}},
			setup: massDelete},
		{Name: "locked", Summary: "A colleague's push died and left its lock and two temp files",
			Steps: []Step{
				{Title: "Push while a colleague is deploying", Args: args("push"), Group: groupGuard, Tip: "the deploy lock lets only one person push at a time"},
				{Title: "Remove the lock of a push that died", Args: args("unlock")}},
			setup: func(b *builder) {
				interrupted(b)
				now := b.now().UTC().Truncate(time.Second)
				l := meta.Lock{Schema: 1, Token: "5f1c0de2a7b94e36", Operation: "push", Target: TargetName, HoistVersion: b.rt.Version,
					Owner: meta.LockOwner{User: "alex", Host: "alex-laptop", PID: 4242}, AcquiredAt: now.Add(-time.Minute), ExpiresAt: now.Add(meta.LockTTL)}
				b.server(meta.LockPath("/var/www/acme-shop"), string(l.Encode()))
			}},
		{Name: "leftovers", Summary: "A push that died left temp files on the server",
			Steps: []Step{{Title: "Remove temp files of a push that died", Args: args("clean")}},
			setup: interrupted},
		{Name: "exposed", Summary: "The web server hands out a database dump to anyone",
			Steps: []Step{
				{Title: "Find files anyone can download", Args: args("doctor"), Group: groupSetup, Tip: "asks the website for every risky file on the server"}},
			setup: exposed},
		{Name: "release", Summary: "A Laravel release target: build, upload, migrate, switch, optimize",
			Steps: []Step{
				{Title: "Deploy a Laravel release", Args: args("push"), Group: groupRelease, Tip: "build, upload, migrate, then one switch to the new release"},
				{Title: "Run one task on the server", Args: args("task run laravel:migrate"), Needs: true}},
			setup: release},
		{Name: "release-fail-before", Summary: "The migration fails before the switch: the release is removed, the site unchanged (exit 1)",
			Steps: []Step{
				{Title: "A migration fails before the switch", Args: args("push"), Group: groupRelease, Tip: "the site stays on the old release; the second try passes"}},
			Fail: "artisan migrate", setup: release},
		{Name: "release-fail-after", Summary: "queue:restart fails after the switch: the new release stays live (exit 4)",
			Steps: []Step{
				{Title: "A task fails after the switch", Args: args("push"), Group: groupRelease, Tip: "the new release is live, hoist says what is left to do"}},
			Fail: "artisan queue:restart", setup: release},
		{Name: "docroot", Summary: "A fixed web folder on shared hosting that should show the live release",
			Steps: []Step{{Title: "Point the web folder at the release", Args: args("docroot"), Tip: "the old folder is kept next to the link"}},
			setup: docroot},
		{Name: "init", Summary: "A project without config: hoist init asks for the server and lets you pick the folder",
			Steps: []Step{
				{Title: "Connect a project to its server", Args: args("init --host demo.invalid --user demo --name demo"), Needs: true, Group: groupSetup,
					Tip: "go down to acme-shop/, space chooses it"}},
			setup: initScenario},
		{Name: "mark", Summary: "A site someone uploaded by hand; hoist checks it and records the commit",
			Steps: []Step{
				{Title: "Take over a site uploaded by hand", Args: args("mark"), Tip: "compares every file with git, then records the commit"}},
			setup: func(b *builder) {
				shopV1(b)
				shopV2(b)
				b.upload()
			}},
		{Name: ShellScenario, Summary: "A bit of everything, for the usual commands one after another",
			Steps: []Step{
				{Title: "See what is not deployed yet", Args: args("status")},
				{Title: "Push it", Args: args("push")},
				{Title: "Push the edit that is in no commit yet", Args: args("push --uncommitted")},
				{Title: "Get the footer someone edited on the server", Args: args("pull")},
				{Title: "Remove ignored files from the server", Args: args("clean --ignored")},
				{Title: "Compare every file on the server", Args: args("verify --extra")},
				{Title: "Undo the last push", Args: args("rollback")},
				{Title: "Look around on the server", Args: args("browse")}},
			setup: shop},
	}
}

// Find returns the scenario with that name.
func Find(name string) (Scenario, bool) {
	for _, s := range Scenarios() {
		if s.Name == name {
			return s, true
		}
	}
	return Scenario{}, false
}

// Setup creates a session for sc in a new folder below parent ("" is the
// system temp folder). Nothing is written outside that folder.
func Setup(ctx context.Context, rt *app.Runtime, parent string, sc Scenario, fast bool) (s *Session, err error) {
	dir, err := os.MkdirTemp(parent, dirPrefix)
	if err != nil {
		return nil, err
	}
	s = &Session{Dir: dir, state: state{Hoist: "1", Scenario: sc.Name, Fast: fast}}
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("set up the %s demo: %v", sc.Name, r)
		}
		if err != nil {
			os.RemoveAll(dir)
			s = nil
		}
	}()
	for _, d := range []string{"server", "cache", "tmp", projectDir} {
		must(os.MkdirAll(filepath.Join(dir, d), 0o755))
	}
	must(s.save())
	b := newBuilder(ctx, s, rt)
	sc.setup(b)
	s.state.Fail = sc.Fail
	return s, s.save()
}

func longPlan(b *builder) {
	icons := []string{"arrow", "bag", "bell", "box", "calendar", "card", "cart", "check", "clock", "cloud", "coffee", "cup",
		"download", "edit", "eye", "filter", "gift", "heart", "home", "info", "leaf", "lock", "mail", "map", "menu",
		"minus", "moon", "phone", "pin", "plus", "search", "settings", "share", "star", "sun", "tag", "trash", "truck", "user", "x"}
	for _, style := range []string{"outline", "solid", "duotone"} {
		for _, icon := range icons {
			for _, size := range []int{16, 24} {
				b.write(fmt.Sprintf("assets/icons/%s/%s-%d.svg", style, icon, size),
					fmt.Sprintf("<svg xmlns=\"http://www.w3.org/2000/svg\" width=\"%d\" height=\"%d\" viewBox=\"0 0 24 24\"><title>%s</title><path d=\"M4 4h16v16H4z\"/></svg>\n", size, size, icon))
			}
		}
	}
	for _, lang := range []string{"de", "fr", "nl"} {
		for _, f := range []string{"cart", "checkout", "errors", "mail", "products", "account", "shipping", "legal", "search", "nav"} {
			b.write("lang/"+lang+"/"+f+".php", "<?php\n\nreturn [\n    'title' => '"+strings.ToUpper(lang)+" "+f+"',\n    'back' => '…',\n];\n")
		}
	}
	b.write("templates/header.php", header("Shop", "Coffee", "About", "Contact"))
	b.commit("Icon set and translations")
}

// devFiles are 33 files that do not belong on a web server.
func devFiles(b *builder) {
	b.write("Dockerfile", "FROM php:8.3-apache\nRUN docker-php-ext-install pdo_mysql\nCOPY . /var/www/html\n")
	for _, f := range []string{"app.yml", "cache.yml", "mail.yml", "db/init.sql", "db/seed.sql", "db/grants.sql", "web/nginx.conf", "web/php.ini"} {
		b.write("docker/"+f, "# "+f+" for the local environment\n")
	}
	for i, f := range []string{"coupons", "faq", "orders", "release", "roles", "setup", "shipping", "hosting/backup", "hosting/dns", "hosting/server",
		"invoices/layout", "todo/010-cart", "todo/020-coupons", "todo/030-invoices", "todo/040-mail", "todo/050-search", "todo/060-giftcards"} {
		b.write("docs/"+f+".md", "# "+f+"\n"+strings.Repeat("\nNotes about "+f+".\n", 3+i*2))
	}
	for _, f := range []string{"import_products", "resize_images", "test_coupons", "test_mail", "test_invoices", "warm_cache", "export_orders"} {
		b.write("scripts/"+f+".php", "<?php\n\n// "+f+": run by hand on the command line\nrequire __DIR__ . '/../vendor/autoload.php';\n")
	}
	b.commit("Docs, local environment and helper scripts")
}

// drift deploys the shop, edits the footer on the server and changes it in
// a commit: on different lines (serverYear set) or on the same one.
func drift(b *builder, serverYear string) {
	shopV1(b)
	b.push(app.PushOptions{Range: app.Range{All: true}})
	b.at(20 * time.Hour)
	if serverYear != "" {
		b.server("/var/www/acme-shop/templates/footer.php", footer(serverYear, "+49 30 1234567"))
		b.write("templates/footer.php", strings.Replace(footer("2025", "+49 30 1234567"), "9–17", "9–18", 1))
	} else {
		b.server("/var/www/acme-shop/templates/footer.php", footer("2025", "+49 30 5550100"))
		b.write("templates/footer.php", footer("2025", "+49 30 7654321"))
	}
	b.write("src/Cart.php", cartV2)
	b.write("about.php", page("About us", "<h1>About us</h1>\n<p>We roast small batches every Tuesday and Friday,\nand ship within two days.</p>"))
	b.commit("Footer, cart checks, about page")
}

func risky(b *builder) {
	shopV1(b)
	b.push(app.PushOptions{Range: app.Range{All: true}})
	shopV2(b)
	b.write("backup-2026-12-01.sql", "-- MySQL dump 10.13\nCREATE TABLE `orders` (`id` int NOT NULL);\nINSERT INTO `orders` VALUES (1),(2),(3);\n")
	b.write(".env.production", "DB_PASSWORD=not-a-real-password\nMAIL_PASSWORD=not-real-either\n")
	b.write("phpinfo.php", "<?php phpinfo();\n")
	b.write("tests/CartTest.php", "<?php\n\nuse Acme\\Cart;\nuse PHPUnit\\Framework\\TestCase;\n\nfinal class CartTest extends TestCase\n{\n    public function testCount(): void\n    {\n        $cart = new Cart();\n        $cart->add('ESP-250', 2);\n        self::assertSame(2, $cart->count());\n    }\n}\n")
	b.commit("Tests, and some files that should not go live")
}

func massDelete(b *builder) {
	shopV1(b)
	for y, n := range map[int]int{2023: 30, 2024: 32, 2025: 22} {
		for i := 1; i <= n; i++ {
			b.write(fmt.Sprintf("blog/%d/post-%02d.php", y, i), page(fmt.Sprintf("Blog %d/%d", y, i), fmt.Sprintf("<h1>Roast notes #%d</h1>\n<p>This week's beans …</p>", i)))
		}
	}
	b.commit("Blog")
	b.push(app.PushOptions{Range: app.Range{All: true}})
	b.remove("blog")
	b.write("templates/header.php", header("Shop", "About", "Contact"))
	b.commit("Remove the old blog")
}

func overlay(b *builder) {
	shopV1(b)
	b.push(app.PushOptions{Range: app.Range{All: true}})
	b.at(3 * time.Hour)
	b.write("templates/header.php", header("Shop", "About", "Contact", "Debug"))
	b.write("debug.php", "<?php\n// Quick check on the server, remove again!\nvar_dump($_SERVER['HTTP_HOST'], ini_get('memory_limit'));\n")
	b.push(app.PushOptions{Paths: []string{"templates/header.php", "debug.php"}})
	b.remove("debug.php")
	b.git("checkout", "--", "templates/header.php")
	b.write("about.php", page("About us", "<h1>About us</h1>\n<p>We roast small batches every Tuesday and Friday.</p>\n<p>Visit us at Kastanienallee 12.</p>"))
	b.commit("About: address")
}

func release(b *builder) {
	laravelV1(b)
	b.push(app.PushOptions{})
	laravelV2(b)
}

func initScenario(b *builder) {
	shopFiles(b, false)
	for p, c := range map[string]string{
		"/public_html/index.html":                 "<!doctype html><title>Coming soon</title>\n",
		"/public_html/cgi-bin/.keep":              "",
		"/logs/access.log":                        "203.0.113.7 - - [09/Dec/2026:10:00:00 +0000] \"GET / HTTP/1.1\" 200 512\n",
		"/logs/error.log":                         "",
		"/subdomains/staging/httpdocs/index.html": "<!doctype html><title>Staging</title>\n",
		"/tmp/.keep":                              "",
		"/.bash_logout":                           "",
	} {
		b.server(p, c)
	}
	must(os.MkdirAll(filepath.Join(b.s.Dir, "server", "acme-shop"), 0o755))
	// The picker shows folder times: the scenario's clock, not the moment of setup.
	must(filepath.WalkDir(filepath.Join(b.s.Dir, "server"), func(p string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		return os.Chtimes(p, b.clock, b.clock)
	}))
}

func browse(b *builder) {
	shopV1(b)
	b.push(app.PushOptions{Range: app.Range{All: true}})
	for _, m := range []string{"11/espresso.jpg", "11/filter.jpg", "12/advent-blend.jpg", "12/gift-box.jpg", "12/roastery.jpg"} {
		b.server("/var/www/acme-shop/media/2026/"+m, "\xff\xd8\xff\xe0 JFIF demo image\n")
	}
	b.server("/var/www/acme-shop/media/2025/12/advent-blend.jpg", "\xff\xd8\xff\xe0 JFIF demo image\n")
	b.server("/var/www/acme-shop/logs/php-error.log", "[09-Dec-2026 10:12:03 UTC] PHP Warning:  Undefined array key \"sku\" in /var/www/acme-shop/cart.php on line 14\n")
	b.server("/var/www/acme-shop/.user.ini", "memory_limit = 256M\nupload_max_filesize = 32M\n")
}

// ignoreDev keeps the files of devFiles off the server from now on.
const ignoreDev = "ignore = [\"/docs/\", \"/docker/\", \"/scripts/\", \"/Dockerfile\"]\nmax_deletes_percent = 0\n"

// shop is the project of the demo shell: commits to push, an edit in no
// commit, a push to undo, an edit and ignored files on the server.
func shop(b *builder) {
	shopV1(b)
	devFiles(b)
	b.push(app.PushOptions{Range: app.Range{All: true}})
	b.write(".hoist/config.toml", filephaseConfig+ignoreDev)
	b.write("about.php", page("About us", "<h1>About us</h1>\n<p>We roast small batches every Tuesday and Friday.</p>\n<p>Visit us at Kastanienallee 12.</p>"))
	b.commit("About: address")
	b.push(app.PushOptions{})
	b.at(3 * time.Hour)
	b.server("/var/www/acme-shop/templates/footer.php", footer("2026", "+49 30 1234567"))
	b.server("/var/www/acme-shop/media/2026/12/advent-blend.jpg", "\xff\xd8\xff\xe0 JFIF demo image\n")
	shopV2(b)
	b.write("contact.php", page("Contact", "<h1>Contact</h1>\n<p>Phone: +49 30 1234567, Monday to Friday</p>\n<p>Mail: hello@example.invalid</p>"))
}

// edited is a deployed site that someone changed by hand after a snapshot.
func edited(b *builder) {
	shopV1(b)
	b.push(app.PushOptions{Range: app.Range{All: true}})
	b.deploy(func(a *app.App) error { return a.Backup(b.ctx, app.BackupOptions{Jobs: 4}) })
	b.at(20 * time.Hour)
	b.server("/var/www/acme-shop/templates/footer.php", footer("2026", "+49 30 1234567"))
	b.server("/var/www/acme-shop/index-old.php", "<?php\n// copy of index.php before the relaunch\n")
	must(b.srv.Remove(b.ctx, "/var/www/acme-shop/templates/product-card.php"))
}

// interrupted is a push that died after it uploaded two temp files.
func interrupted(b *builder) {
	shopV1(b)
	b.push(app.PushOptions{Range: app.Range{All: true}})
	b.at(2 * time.Hour)
	for p, c := range map[string]string{"assets/css/site.css": css("#0369a1", ""), "src/Cart.php": cartV2} {
		b.server(meta.TempName("/var/www/acme-shop/"+p, "ab12cd34ef567890"), c)
	}
	shopV2(b)
}

// exposed has a dump in the web root that the demo's website serves.
func exposed(b *builder) {
	shopV1(b)
	b.push(app.PushOptions{Range: app.Range{All: true}})
	b.server("/var/www/acme-shop/backup-2025-11-30.sql", "-- MySQL dump 10.13\nCREATE TABLE `orders` (`id` int NOT NULL);\nINSERT INTO `orders` VALUES (1),(2),(3);\n")
	b.server("/var/www/acme-shop/.env", "DB_PASSWORD=not-a-real-password\n")
}

// docroot is a release target on hosting that serves a fixed folder.
func docroot(b *builder) {
	laravelV1(b)
	b.write(".hoist/config.toml", strings.Replace(releaseConfig, "public_dir = \"public\"\n", "public_dir = \"public\"\ndocroot = \"/home/demo/public_html\"\n", 1))
	b.commit("Serve the live release from public_html")
	b.push(app.PushOptions{})
	b.server("/home/demo/public_html/index.html", "<!doctype html><title>Coming soon</title>\n")
	b.server("/home/demo/public_html/.well-known/security.txt", "Contact: mailto:hello@example.invalid\n")
}

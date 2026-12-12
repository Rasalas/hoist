package demo

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/rasalas/hoist/internal/app"
)

// Scenario is one demo: what it shows and how to set it up.
type Scenario struct {
	Name    string
	Summary string
	// Try lists the first commands to run; Then what to try afterwards.
	Try, Then []string
	// Fail is a task command (substring) that fails once.
	Fail  string
	setup func(b *builder)
}

// Scenarios lists every scenario in the order hoist demo shows them.
func Scenarios() []Scenario {
	return []Scenario{
		{Name: "push", Summary: "A normal push: changed and new files, new folders, an updated vendor/ package, a delete",
			Try: []string{"hoist push"}, Then: []string{"hoist status", "hoist rollback", "hoist browse"},
			setup: func(b *builder) {
				shopV1(b)
				b.push(app.PushOptions{Range: app.Range{All: true}})
				shopV2(b)
			}},
		{Name: "long", Summary: "Plans with folders: 270 new files, and docs/, docker/ and scripts/ that once went to the server",
			Try: []string{"hoist push"}, Then: []string{"hoist clean --ignored", "hoist status"},
			setup: func(b *builder) {
				shopV1(b)
				devFiles(b)
				b.push(app.PushOptions{Range: app.Range{All: true}})
				b.write(".hoist/config.toml", filephaseConfig+"ignore = [\"/docs/\", \"/docker/\", \"/scripts/\", \"/Dockerfile\"]\nmax_deletes_percent = 0\n")
				b.remove("docs/todo/060-giftcards.md") // a copy git no longer has
				longPlan(b)
			}},
		{Name: "drift", Summary: "Someone edited the footer on the server; p in the review merges it cleanly",
			Try: []string{"hoist push", "(↑ to the drifted file, p to merge, then enter)"}, Then: []string{"git diff", "hoist push"},
			setup: func(b *builder) { drift(b, "2026") }},
		{Name: "drift-conflict", Summary: "The server and your commit changed the same line; p ends in a conflict",
			Try: []string{"hoist push", "(↑ to the drifted file, p to merge)"}, Then: []string{"hoist pull", "git diff"},
			setup: func(b *builder) { drift(b, "") }},
		{Name: "risky", Summary: "A database dump, an .env file, phpinfo.php and tests/ on LIVE: left out until r",
			Try: []string{"hoist push"}, Then: []string{"hoist doctor"},
			setup: risky},
		{Name: "mass-delete", Summary: "A commit removed the old blog: 84 deletes need m in the review (ADR 047)",
			Try: []string{"hoist push --delete"}, Then: []string{"hoist push --delete --yes"},
			setup: massDelete},
		{Name: "overlay", Summary: "An earlier push uploaded uncommitted files; the next push puts git's version back",
			Try: []string{"hoist status", "hoist push"}, Then: []string{"hoist verify"},
			setup: overlay},
		{Name: "release", Summary: "A Laravel release target: build, upload, migrate, switch, optimize",
			Try: []string{"hoist push"}, Then: []string{"hoist status", "hoist rollback", "hoist browse"},
			setup: release},
		{Name: "release-fail-before", Summary: "The migration fails before the switch: the release is removed, the site unchanged (exit 1)",
			Try: []string{"hoist push"}, Then: []string{"hoist push (the migration passes the second time)"},
			Fail: "artisan migrate", setup: release},
		{Name: "release-fail-after", Summary: "queue:restart fails after the switch: the new release stays live (exit 4)",
			Try: []string{"hoist push"}, Then: []string{"hoist status", "hoist rollback"},
			Fail: "artisan queue:restart", setup: release},
		{Name: "rollback", Summary: "Undo the last push from its backup",
			Try: []string{"hoist rollback"}, Then: []string{"hoist rollback --list", "hoist status"},
			setup: func(b *builder) {
				shopV1(b)
				b.push(app.PushOptions{Range: app.Range{All: true}})
				shopV2(b)
				b.push(app.PushOptions{Delete: true})
			}},
		{Name: "init", Summary: "A project without config: hoist init asks for the server and lets you pick the folder",
			Try:   []string{"hoist init --host demo.invalid --user demo --name demo", "(enter opens acme-shop/, space chooses the folder you are in)"},
			Then:  []string{"hoist push --all"},
			setup: initScenario},
		{Name: "browse", Summary: "Navigate the server: g downloads, e edits, n creates a folder",
			Try: []string{"hoist browse"}, Then: []string{"hoist ls media/2026", "hoist edit .htaccess"},
			setup: browse},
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

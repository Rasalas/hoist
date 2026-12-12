package tui

import (
	"flag"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/bubbles/cursor"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/muesli/termenv"
	"github.com/rasalas/hoist/internal/deploy"
	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/ui/format"
	"github.com/rasalas/hoist/internal/ui/theme"
	"github.com/rasalas/hoist/internal/ui/view"
)

// go test ./internal/ui/tui -run Golden -update rewrites testdata/golden;
// scripts/gallery.sh renders the files to PNGs for review.
var update = flag.Bool("update", false, "rewrite the golden screen files")

type variant struct {
	name    string
	opts    theme.Options
	profile termenv.Profile
}

var variants = []variant{
	{"light", theme.Options{Scheme: theme.SchemeLight, Fixed: true}, termenv.TrueColor},
	{"dark", theme.Options{Scheme: theme.SchemeDark, Fixed: true}, termenv.TrueColor},
	{"nocolor", theme.Options{Scheme: theme.SchemeDark, NoColor: true, Fixed: true}, termenv.TrueColor},
	{"plain", theme.Options{Plain: true, Fixed: true}, termenv.Ascii},
}

// page collects what a command prints, in order.
type page struct {
	th    theme.Theme
	w     int
	lines []string
}

func (p *page) add(s string) { p.lines = append(p.lines, strings.Split(s, "\n")...) }

// block is screen.print: the block and a blank line.
func (p *page) block(s string) { p.add(s); p.lines = append(p.lines, "") }

func (p *page) header(command, meta string) {
	p.block(view.Header(p.th, command, meta, p.w))
}

func (p *page) model(m tea.Model) { p.add(strings.TrimRight(m.View(), "\n")) }

// record is what a decided review leaves behind.
func (p *page) record(m *reviewModel) { p.block(m.result().Record) }

func (p *page) message(ok bool, title string, parts ...view.Part) {
	st, ts := p.th.Styles.CardOK, p.th.Styles.Title
	if !ok {
		st, ts = p.th.Styles.CardFail, p.th.Styles.Fail.Bold(true)
	}
	p.block(view.Message(p.th, st, ts.Render(title), parts, p.w))
}

func (p *page) notice(title string, parts ...view.Part) {
	p.block(view.Message(p.th, p.th.Styles.CardWarn, p.th.Styles.Title.Render(title), parts, p.w))
}

func (p *page) sep() string { return " " + p.th.Glyphs.Sep + " " }

// Example data only: reserved .invalid hosts and documentation addresses.
func liveTarget(p *page) view.Target {
	return view.Target{Live: true, Env: "LIVE", Name: "production", URL: "ftps://deploy@acme-shop.invalid:21/httpdocs", Source: ".hoist/config.toml",
		Status: []view.Part{view.OK(p.th, "signed in with Keychain"), view.Muted("FTPS"),
			view.Muted("deployed 3f9c2a1" + p.sep() + "2026-12-08 09:14 UTC by alex from main")}}
}

func stagingTarget(p *page) view.Target {
	return view.Target{Env: "STAGING", Name: "staging", URL: "sftp://deploy@192.0.2.20:22/var/www/staging", Source: ".vscode/sftp.json",
		Status: []view.Part{view.OK(p.th, "signed in with env $DEPLOY_PW"), view.Muted("SFTP"), view.Muted("no deploy marker yet")}}
}

func smallPlan(p *page) view.Plan {
	files := []view.File{
		{Path: "app/Http/Controllers/CheckoutController.php", Sym: view.Modified, Add: 12, Del: 3, Lines: true, Size: 6120},
		{Path: "app/Services/Payment/InvoiceExport.php", Sym: view.Added, Add: 184, Lines: true, Size: 7420},
		{Path: "public/css/app.css", Sym: view.Modified, Add: 27, Del: 2, Lines: true, Size: 18400},
		{Path: "resources/views/checkout/summary.blade.php", Sym: view.Modified, Add: 4, Del: 4, Lines: true, Size: 2210},
		{Path: "routes/web.php", Sym: view.Modified, Add: 1, Lines: true, Size: 1904},
		{Path: "vendor/acme/pay/src/Client.php", Sym: view.Added, Size: 18230, Include: true},
	}
	return view.Plan{Title: "Plan", Meta: []string{"3f9c2a1..8e41b07", "4 commits", view.Summary(p.th, files)}, Files: files,
		Deletes:    []view.File{{Path: "public/js/legacy-checkout.js", Sym: view.Removed, Del: 40, Lines: true, Off: true}},
		DeleteNote: "stays on the server unless deletes are armed (d, or --delete)"}
}

func bigPlan(p *page) view.Plan {
	var files []view.File
	for i := 0; i < 8; i++ {
		files = append(files, view.File{Path: fmt.Sprintf("app/Models/Model%02d.php", i), Sym: view.Modified, Add: i + 1, Del: i % 3, Lines: true, Size: 2000})
	}
	for i := 0; i < 14; i++ {
		files = append(files, view.File{Path: fmt.Sprintf("resources/views/shop/partials/card%02d.blade.php", i), Sym: view.Modified, Add: 2, Del: 1, Lines: true, Size: 900})
	}
	for i := 0; i < 40; i++ {
		files = append(files, view.File{Path: fmt.Sprintf("vendor/acme/pay/src/Gateway/G%02d.php", i), Sym: view.Added, Size: 4096, Include: true})
	}
	files = append(files, view.File{Path: "composer.lock", Sym: view.Modified, Add: 120, Del: 64, Lines: true, Size: 210000})
	return view.Plan{Title: "Plan", Meta: []string{"3f9c2a1..8e41b07", "12 commits", view.Summary(p.th, files)}, Files: files}
}

// largePlan is bigPlan with deletes that wait for d.
func largePlan(p *page) view.Plan {
	pl := bigPlan(p)
	for i := range 12 {
		pl.Deletes = append(pl.Deletes, view.File{Path: fmt.Sprintf("app/Legacy/Voucher%02d.php", i), Sym: view.Removed, Del: 30 + i, Lines: true, Off: true})
	}
	pl.Deletes = append(pl.Deletes, view.File{Path: "public/js/legacy-checkout.js", Sym: view.Removed, Del: 40, Lines: true, Off: true})
	pl.DeleteNote = "stays on the server unless deletes are armed (d, or --delete)"
	pl.Notes = []view.Part{view.Muted("38 include files unchanged since hoist uploaded them")}
	return pl
}

// editInput is the review of hoist edit: nothing to select, a diff to read.
func editInput(pl view.Plan) ReviewInput {
	return ReviewInput{Plan: pl, Verb: "Upload", Target: "production", Env: "LIVE", Whole: true, Extra: 1, Alt: "Edit again", AltKey: "e",
		Ask: func(int, int, int64) string { return "Upload CheckoutController.php to production?" }}
}

func longEdit(p *page) view.Plan {
	var d strings.Builder
	d.WriteString("--- app/Http/Controllers/CheckoutController.php (server)\n+++ app/Http/Controllers/CheckoutController.php (edited)\n@@ -41,2 +41,32 @@\n     {\n")
	for i := range 30 {
		fmt.Fprintf(&d, "+        $rules['line%02d'] = ['required', 'string'];\n", i)
	}
	d.WriteString("     }")
	return view.Plan{Title: "Edit", Meta: []string{"app/Http/Controllers/CheckoutController.php", "+30 −0"}, Body: view.DiffLines(p.th, d.String(), p.w-4, 0)}
}

const checkoutDiff = `--- app/Http/Controllers/CheckoutController.php (server)
+++ app/Http/Controllers/CheckoutController.php (local)
@@ -41,9 +41,18 @@ class CheckoutController extends Controller
     public function store(Request $request)
     {
-        $order = Order::create($request->all());
+        $data = $request->validate([
+            'coupon' => ['nullable', new CouponCode],
+            'email' => ['required', 'email'],
+        ]);
+        $order = Order::create($data);
         event(new OrderPlaced($order));
         return redirect()->route('checkout.done', $order);
     }`

// counted is the plan with the meta line of a selection, as app builds it.
func counted(p *page, pl view.Plan) func(files, deletes []bool, _ bool) view.Plan {
	return func(on, delOn []bool, _ bool) view.Plan {
		rows, sel := pl.Files, on
		if len(rows) == 0 {
			rows, sel = pl.Deletes, delOn
		}
		n, size := 0, int64(0)
		for i, f := range rows {
			if sel[i] {
				n, size = n+1, size+f.Size
			}
		}
		c := pl
		if len(rows) > 0 {
			c.Meta = append(pl.Meta[:len(pl.Meta)-1:len(pl.Meta)-1], view.Of(n, len(rows), "file")+p.sep()+format.Size(size))
		}
		return c
	}
}

func review(p *page, in ReviewInput, keys ...string) *reviewModel {
	return reviewAt(p, p.w, 30, in, keys...)
}

// reviewAt is a review in a terminal of w by h cells.
func reviewAt(p *page, w, h int, in ReviewInput, keys ...string) *reviewModel {
	in.Theme = p.th
	if in.Card == nil && !in.Whole {
		in.Card = counted(p, in.Plan)
	}
	if in.Verb == "" {
		in.Verb, in.Target, in.Env = "Upload", "production", "LIVE"
	}
	if in.Diff == nil {
		in.Diff = func(bool, int) string { return checkoutDiff }
	}
	m := newReview(in, w, h)
	m.filter.Cursor.SetMode(cursor.CursorStatic) // a blinking cursor would make drive wait
	m.Update(readyMsg{})
	press(m, keys...)
	return m
}

func entries(dir string, names ...string) []remote.Entry {
	at := time.Date(2026, 12, 8, 9, 14, 0, 0, time.UTC)
	var out []remote.Entry
	for i, n := range names {
		e := remote.Entry{Name: strings.TrimSuffix(n, "/"), ModTime: at.Add(time.Duration(i) * time.Hour)}
		e.Path = path.Join(dir, e.Name)
		e.IsDir = strings.HasSuffix(n, "/")
		if !e.IsDir {
			e.Size = int64(900 + 1300*i)
		}
		out = append(out, e)
	}
	return out
}

func fakeTree(dir string) ([]remote.Entry, error) {
	switch dir {
	case "/":
		return entries(dir, "home/", "srv/", "var/"), nil
	case "/var":
		return entries(dir, "backups/", "log/", "www/"), nil
	case "/var/www":
		return entries(dir, "acme-shop/", "html/", "staging/"), nil
	case "/var/www/acme-shop":
		return entries(dir, "app/", "public/", "resources/", ".env", ".htaccess", "composer.json", "index.php"), nil
	case "/srv/shop":
		// A release target: current links to the live release.
		es := entries(dir, "releases/", "shared/")
		return append(es, remote.Entry{Name: "current", Path: dir + "/current", IsDir: true, IsLink: true, LinkTarget: "releases/20261210T091500Z-8e41b07"}), nil
	}
	return nil, nil
}

func picker(p *page, in PickerInput, keys ...string) *pickerModel {
	in.Theme, in.List, in.Target, in.Live = p.th, fakeTree, "production", true
	m := newPicker(in, p.w, 30)
	m.filter.Cursor.SetMode(cursor.CursorStatic)
	m.input.Cursor.SetMode(cursor.CursorStatic)
	drive(m, m.Init())
	press(m, keys...)
	return m
}

func progressFrame(p *page, stage deploy.Stage, index int) []string {
	items := []deploy.Item{}
	for _, f := range smallPlan(p).Files {
		items = append(items, deploy.Item{Op: deploy.Upload, Rel: f.Path, Size: f.Size})
	}
	pr := &Progress{th: p.th, width: p.w, temp: true, n: len(items), done: map[int]int64{}, stage: stage}
	for _, it := range items {
		pr.total += it.Size
	}
	for i := 0; i < index; i++ {
		pr.done[i] = items[i].Size
		pr.sent += items[i].Size
	}
	pr.index, pr.current = index, items[index].Rel
	return pr.render(p.th.Styles.Spinner.Render("⠹"))
}

// Example data only: reserved .invalid hosts.
func releaseTop(p *page) {
	p.header("push", "acme-shop"+p.sep()+"production")
	t := liveTarget(p)
	t.URL = "ssh://deploy@acme-shop.invalid:22/var/www/shop"
	t.Status = []view.Part{view.OK(p.th, "signed in with agent key"), view.Muted("SSH"), view.Muted("live release 20261208T091400Z-3f9c2a1")}
	p.block(view.TargetCard(p.th, t, p.w))
}

func releasePlan(p *page) view.Plan {
	files := smallPlan(p).Files[:5]
	return view.Plan{Title: "Release", Meta: []string{"20261210T091500Z-8e41b07", view.Summary(p.th, files)},
		Files: files, Deletes: []view.File{{Path: "public/js/legacy-checkout.js", Sym: view.Removed, Del: 40, Lines: true}},
		Steps: []view.Step{
			{Label: "Shared", Items: []view.StepItem{{Name: ".env"}, {Name: "storage/"}}},
			{Label: "Build", Items: []view.StepItem{{Name: "composer:install"}, {Name: "assets"}}},
			{Label: "Before", Items: []view.StepItem{{Name: "laravel:migrate", Destructive: true}}},
			{Label: "After", Items: []view.StepItem{{Name: "laravel:optimize"}, {Name: "opcache:reset"}}},
		},
		Notes: []view.Part{view.Muted("412 files unchanged from release 20261208T091400Z-3f9c2a1")}}
}

func pushTop(p *page) {
	p.header("push", "acme-shop"+p.sep()+"production")
	p.block(view.TargetCard(p.th, liveTarget(p), p.w))
}

// ignoredPlan is hoist clean --ignored: 33 deletes in three folders and one
// file, one of them only by hand.
func ignoredPlan() view.Plan {
	var dels []view.File
	add := func(dir string, names ...string) {
		for i, n := range names {
			dels = append(dels, view.File{Path: dir + n, Sym: view.Removed, Del: 7 + 4*i, Lines: true, Size: int64(120 + 40*i)})
		}
	}
	add("", "Dockerfile")
	add("docker/", "compose.yml", "mariadb.cnf", "nginx.conf", "php.ini", "php-fpm.conf", "redis.conf", "supervisord.conf", "worker.sh")
	add("docs/", "coupons.md", "faq.md")
	add("docs/hosting/", "backup.md", "cron.md", "ssl.md")
	add("docs/invoices/", "layout.md")
	add("docs/", "orders.md", "release.md", "roles.md", "setup.md", "shipping.md")
	add("docs/todo/", "010-search.md", "020-mails.md", "030-export.md", "040-taxes.md", "050-returns.md", "060-giftcards.md")
	dels[len(dels)-1].Gone, dels[len(dels)-1].Off = true, true
	add("scripts/", "export_orders.php", "import_products.php", "resize_images.php", "test_coupons.php", "test_invoices.php", "test_mail.php", "warm_cache.php")
	return view.Plan{Title: "Ignored files", Meta: []string{"in git, ignored by production", ""}, Deletes: dels}
}

func cleanIgnored(p *page, keys ...string) *reviewModel {
	p.header("clean", "acme-shop"+p.sep()+"production"+p.sep()+"ignored files")
	p.block(view.TargetCard(p.th, liveTarget(p), p.w))
	pl := ignoredPlan()
	pl.Notes = []view.Part{view.Warn(p.th, "1 file is no longer in git: removed only if selected on its own row")}
	return review(p, ReviewInput{Plan: pl, Verb: "Remove", Target: "production", Env: "LIVE", Armed: true,
		Ask: func(_, d int, _ int64) string { return fmt.Sprintf("Remove %d ignored files on production?", d) }}, keys...)
}

var screens = []struct {
	name   string
	render func(p *page)
}{
	{"push-confirm", func(p *page) {
		pushTop(p)
		p.model(review(p, ReviewInput{Plan: smallPlan(p)}))
	}},
	{"push-list-diff", func(p *page) {
		pushTop(p)
		p.model(review(p, ReviewInput{Plan: smallPlan(p)}, "up", "home", "enter"))
	}},
	{"push-filter", func(p *page) {
		pushTop(p)
		p.model(review(p, ReviewInput{Plan: smallPlan(p)}, "up", "/", "c", "h", "e"))
	}},
	{"push-deletes-armed", func(p *page) {
		pushTop(p)
		p.model(review(p, ReviewInput{Plan: smallPlan(p)}, "d"))
	}},
	{"push-case-rename", func(p *page) {
		p.header("push", "acme-shop"+p.sep()+"production")
		p.block(view.TargetCard(p.th, liveTarget(p), p.w))
		files := []view.File{
			{Path: "app/Models/invoiceLine.php", OldPath: "app/Models/InvoiceLine.php", Sym: view.Renamed, Add: 2, Del: 1, Lines: true, Size: 1880},
			{Path: "routes/web.php", Sym: view.Modified, Add: 1, Lines: true, Size: 1904},
		}
		pl := view.Plan{Title: "Plan", Meta: []string{"3f9c2a1..8e41b07", "2 commits", view.Summary(p.th, files)}, Files: files,
			Deletes: []view.File{
				{Path: "app/Models/InvoiceLine.php", Sym: view.Removed, Del: 61, Lines: true, CaseOf: "app/Models/invoiceLine.php"},
				{Path: "public/js/legacy-checkout.js", Sym: view.Removed, Del: 40, Lines: true, Off: true},
			},
			DeleteNote: "stays on the server unless deletes are armed (d, or --delete)"}
		p.model(review(p, ReviewInput{Plan: pl}))
	}},
	{"push-risky", func(p *page) {
		p.header("push", "acme-shop"+p.sep()+"production")
		p.block(view.TargetCard(p.th, liveTarget(p), p.w))
		files := []view.File{
			{Path: "app/Http/Controllers/CheckoutController.php", Sym: view.Modified, Add: 12, Del: 3, Lines: true, Size: 6120},
			{Path: "database/dumps/shop-2026-12-09.sql", Sym: view.Added, Size: 2480000, Risky: "*.sql", Off: true},
			{Path: "public/phpinfo.php", Sym: view.Added, Add: 1, Lines: true, Size: 18, Risky: "phpinfo.php", Off: true},
		}
		pl := view.Plan{Title: "Plan", Meta: []string{"3f9c2a1..8e41b07", "3 commits", view.Summary(p.th, files)}, Files: files,
			Notes: []view.Part{view.Warn(p.th, "2 risky files left out on LIVE: they rarely belong on a web server; r in the review or --allow-risky selects them")}}
		p.model(review(p, ReviewInput{Plan: pl}))
	}},
	{"push-mass-delete", func(p *page) { massReview(p) }},
	{"push-mass-delete-confirmed", func(p *page) { massReview(p, "m") }},
	{"push-include-deletes", func(p *page) {
		p.header("push", "acme-shop"+p.sep()+"production")
		p.block(view.TargetCard(p.th, liveTarget(p), p.w))
		files := []view.File{{Path: "composer.lock", Sym: view.Modified, Add: 4, Del: 31, Lines: true, Size: 48210}}
		dels := []view.File{
			{Path: "vendor/acme/legacy-pay/src/Client.php", Sym: view.Removed, Size: 18230, Include: true},
			{Path: "vendor/acme/legacy-pay/src/Gateway.php", Sym: view.Removed, Size: 7310, Include: true},
			{Path: "vendor/acme/legacy-pay/composer.json", Sym: view.Removed, Size: 912, Include: true},
		}
		pl := view.Plan{Title: "Plan", Meta: []string{"3f9c2a1..8e41b07", "1 commit", view.Summary(p.th, files)}, Files: files, Deletes: dels,
			Notes: []view.Part{view.Muted("3 include files that hoist uploaded are gone locally"),
				view.Muted("the deletes leave 2 folders empty, removed with them: vendor/acme/legacy-pay/src/, vendor/acme/legacy-pay/")}}
		p.record(review(p, ReviewInput{Plan: pl, Armed: true}, "enter"))
		p.message(true, "Done"+p.sep()+"1 uploaded (47.1 KB)"+p.sep()+"3 deleted"+p.sep()+"2 empty folders removed in 1.2s", view.OK(p.th, "deploy marker updated"),
			view.Muted("backup 20261210T091500Z-production"+p.sep()+"undo with hoist rollback 20261210T091500Z-production"))
	}},
	{"push-overlay", func(p *page) {
		p.header("push", "acme-shop"+p.sep()+"production")
		t := liveTarget(p)
		t.Status = []view.Part{view.OK(p.th, "signed in with Keychain"), view.Muted("FTPS"),
			view.Warn(p.th, "deployed 3f9c2a1 + 2 uncommitted files: config/payment.php, public/probe.php"), view.Muted("2026-12-08 09:14 UTC by alex from main")}
		p.block(view.TargetCard(p.th, t, p.w))
		files := []view.File{
			{Path: "app/Http/Controllers/CheckoutController.php", Sym: view.Modified, Add: 12, Del: 3, Lines: true, Size: 6120},
			{Path: "config/payment.php", Sym: view.Modified, Add: 1, Del: 3, Lines: true, Size: 1210, Overlay: true},
		}
		pl := view.Plan{Title: "Plan", Meta: []string{"3f9c2a1..8e41b07", "2 commits", view.Summary(p.th, files)}, Files: files,
			Deletes: []view.File{{Path: "public/probe.php", Sym: view.Removed, Del: 14, Lines: true, Off: true, Overlay: true}},
			Notes: []view.Part{view.Note(p.th, "1 file was uploaded uncommitted before: the committed version goes back"),
				view.Warn(p.th, "1 file was uploaded uncommitted and is not in git: deleted only if selected; left unselected, it stays on the server and is no longer offered")}}
		p.model(review(p, ReviewInput{Plan: pl, Extra: 1}, "up", "end"))
	}},
	{"push-drift-blocked", func(p *page) {
		p.header("push", "acme-shop"+p.sep()+"production")
		p.block(view.TargetCard(p.th, liveTarget(p), p.w))
		pl := smallPlan(p)
		pl.Files[2].Drift = "changed on the server since 3f9c2a1"
		p.model(review(p, ReviewInput{Plan: pl, Pull: func(int) PullResult { return PullResult{} }}))
	}},
	{"push-conflict", func(p *page) { // the merge of hoist pull still has markers (ADR 058)
		p.header("push", "acme-shop"+p.sep()+"production")
		p.block(view.TargetCard(p.th, liveTarget(p), p.w))
		pl := smallPlan(p)
		pl.Files[2].Pulled, pl.Files[2].Conflict = true, 214
		p.model(review(p, ReviewInput{Plan: pl}))
	}},
	{"push-drift-pulled", func(p *page) {
		p.header("push", "acme-shop"+p.sep()+"production")
		p.block(view.TargetCard(p.th, liveTarget(p), p.w))
		pl := smallPlan(p)
		pl.Files[2].Drift = "changed on the server since 3f9c2a1"
		pull := func(i int) PullResult {
			f := pl.Files[i]
			f.Drift, f.Pulled, f.Add, f.Del = "", true, 27, 2
			return PullResult{File: f}
		}
		diff := func(bool, int) string {
			return "--- public/css/app.css (local)\n+++ public/css/app.css (merged)\n@@ -212,3 +212,3 @@ .checkout-summary {\n   padding: 1rem;\n-  color: #333;\n+  color: #1f2937;\n }"
		}
		p.model(review(p, ReviewInput{Plan: pl, Pull: pull, Diff: diff}, "up", "/", "a", "p", "p", ".", "c", "s", "s", "enter", "p", "enter"))
	}},
	{"push-grouped", func(p *page) {
		p.header("push", "acme-shop"+p.sep()+"production")
		p.block(view.TargetCard(p.th, liveTarget(p), p.w))
		p.model(review(p, ReviewInput{Plan: bigPlan(p)}))
	}},
	{"push-large", func(p *page) {
		pushTop(p)
		p.model(review(p, ReviewInput{Plan: largePlan(p)}))
	}},
	{"push-large-open", func(p *page) { // deletes armed, a folder opened and partly deselected
		pushTop(p)
		p.model(review(p, ReviewInput{Plan: largePlan(p), Armed: true}, "home", "left", "down", "enter", "down", "down", "space"))
	}},
	{"push-short", func(p *page) {
		p.model(reviewAt(p, p.w, 14, ReviewInput{Plan: largePlan(p)}, "home", "down", "down", "down", "down", "down", "down", "down"))
	}},
	{"push-narrow", func(p *page) {
		p.model(reviewAt(p, 44, 24, ReviewInput{Plan: largePlan(p)}, "home", "enter", "down"))
	}},
	{"push-progress", func(p *page) {
		pushTop(p)
		p.record(review(p, ReviewInput{Plan: smallPlan(p)}, "enter"))
		p.add(strings.Join(progressFrame(p, deploy.StageUpload, 2), "\n"))
	}},
	{"push-done", func(p *page) {
		pushTop(p)
		p.record(review(p, ReviewInput{Plan: smallPlan(p)}, "enter"))
		p.message(true, "Done"+p.sep()+"6 uploaded (53.0 KB) in 2.4s", view.OK(p.th, "deploy marker updated"),
			view.Muted("backup 20261210T091500Z-production"+p.sep()+"undo with hoist rollback 20261210T091500Z-production"),
			view.Muted("OPcache may run the old PHP code for a while (revalidate_freq)"))
	}},
	{"push-cancelled", func(p *page) {
		pushTop(p)
		p.record(review(p, ReviewInput{Plan: smallPlan(p)}, "esc"))
		p.add("Aborted; nothing changed.")
	}},
	{"push-failed", func(p *page) {
		p.message(false, "Failed: upload public/css/app.css: 553 Could not create file",
			view.Muted("nothing on the server was changed; temp files were removed"))
		p.message(false, "Failed during the swap: rename routes/web.php: connection reset",
			view.Muted("the 3 files already swapped were restored from the backup; the server is as before"))
		p.message(false, "Server in a mixed state: rename routes/web.php: connection reset",
			view.Bad(p.th, "restore app/Http/Controllers/CheckoutController.php: connection reset"),
			view.Text("the originals are in .hoist/backups/20261210T091500Z-production; fix the cause and run hoist rollback 20261210T091500Z-production"))
	}},
	{"push-drift-refused", func(p *page) {
		p.message(false, "1 file changed on the server",
			view.Bad(p.th, "public/css/app.css  changed on the server since 3f9c2a1"),
			view.Muted("nothing was changed; --show-diff shows the differences, --force overrides"))
		p.add(strings.Join(view.DiffLines(p.th, checkoutDiff, p.w, 0), "\n"))
	}},
	{"push-plan-saved", func(p *page) {
		pushTop(p)
		p.block(view.PlanCard(p.th, smallPlan(p), p.w))
		p.block(view.Message(p.th, p.th.Styles.CardPlan, p.th.Styles.Title.Render("Plan saved"+p.sep()+"3f9c2a1b"),
			[]view.Part{view.Text("hoist push --apply 3f9c2a1b"),
				view.Muted("runs exactly this plan until 2026-12-11 09:15; it refuses if the files or the server change")}, p.w))
	}},
	{"release-confirm", func(p *page) {
		releaseTop(p)
		p.model(review(p, ReviewInput{Plan: releasePlan(p), Verb: "Deploy", Target: "production", Env: "LIVE", Whole: true,
			Ask: func(int, int, int64) string { return "Deploy release 20261210T091500Z-8e41b07 to production?" }}))
	}},
	{"release-tasks", func(p *page) {
		releaseTop(p)
		p.record(review(p, ReviewInput{Plan: releasePlan(p), Verb: "Deploy", Target: "production", Env: "LIVE", Whole: true,
			Ask: func(int, int, int64) string { return "Deploy release 20261210T091500Z-8e41b07 to production?" }}, "enter"))
		p.add(view.TaskLine(p.th, view.TaskDone, "composer:install", "", 4600*time.Millisecond))
		p.add(view.TaskLine(p.th, view.TaskDone, "assets", "", 11200*time.Millisecond))
		p.add(strings.Join(view.TaskRunning(p.th, p.th.Styles.Spinner.Render("⠹"), view.TaskHead(p.th, 0, 1, "laravel:migrate"), 3*time.Second,
			[]string{"INFO  Running migrations.", "2026_12_01_000000_add_coupon_code_to_orders .... 31ms DONE"}, p.w), "\n"))
	}},
	{"release-done", func(p *page) {
		p.add(view.TaskLine(p.th, view.TaskDone, "composer:install", "", 4600*time.Millisecond))
		p.add(view.StepLine(p.th, "Uploaded 6 changed files (53.0 KB), copied 406 from the live release", 1200*time.Millisecond))
		p.add(view.StepLine(p.th, "Linked shared .env "+p.th.Glyphs.Sep+" storage/", 100*time.Millisecond))
		p.add(view.TaskLine(p.th, view.TaskDone, "laravel:migrate", "", 1300*time.Millisecond))
		p.add(view.StepLine(p.th, "Switched current to 20261210T091500Z-8e41b07", 100*time.Millisecond))
		p.add(view.TaskLine(p.th, view.TaskDone, "laravel:optimize", "", 900*time.Millisecond))
		p.add(view.TaskLine(p.th, view.TaskDone, "opcache:reset", "", 200*time.Millisecond))
		p.add(view.StepLine(p.th, "Removed 1 old release: 20261201T080000Z-1a2b3c4", 300*time.Millisecond))
		p.lines = append(p.lines, "")
		p.message(true, "Release 20261210T091500Z-8e41b07 is live in 24.1s",
			view.Muted("undo with hoist rollback 20261208T091400Z-3f9c2a1"))
	}},
	{"release-task-failed", func(p *page) {
		p.add(view.TaskLine(p.th, view.TaskDone, "laravel:migrate", "", 1300*time.Millisecond))
		p.add(view.TaskLine(p.th, view.TaskFailed, "laravel:optimize", "exit status 1", 2100*time.Millisecond))
		p.add(strings.Join(view.TaskTail(p.th, []string{"In Container.php line 1019:", "  Target class [payment.gateway] does not exist."}, p.w), "\n"))
		p.add(view.TaskLine(p.th, view.TaskSkipped, "opcache:reset", "", 0))
		p.lines = append(p.lines, "")
		p.message(false, "Release 20261210T091500Z-8e41b07 is live, but laravel:optimize failed",
			view.Bad(p.th, "laravel:optimize failed: exit status 1"), view.Muted("opcache:reset skipped"),
			view.Text("fix the cause and push again, or hoist rollback 20261208T091400Z-3f9c2a1 switches back"))
	}},
	{"release-progress", func(p *page) {
		pr := &Progress{th: p.th, width: p.w, done: map[int]int64{}, stage: deploy.StageRelease, release: true, detail: "20261210T091500Z-8e41b07", released: 3_400_000}
		p.add(strings.Join(pr.render(p.th.Styles.Spinner.Render("⠹")), "\n"))
	}},
	{"edit-confirm", func(p *page) {
		p.header("edit", "acme-shop"+p.sep()+"production")
		p.block(view.TargetCard(p.th, liveTarget(p), p.w))
		pl := view.Plan{Title: "Edit", Meta: []string{"app/Http/Controllers/CheckoutController.php", "+5 −1"},
			Body: view.DiffLines(p.th, checkoutDiff, p.w-4, 0)}
		p.model(review(p, editInput(pl)))
	}},
	{"edit-short", func(p *page) { // a long change in a terminal of 18 rows, scrolled
		p.model(reviewAt(p, p.w, 18, editInput(longEdit(p)), "pgdown"))
	}},
	{"rollback-confirm", func(p *page) {
		p.header("rollback", "acme-shop"+p.sep()+"production")
		p.block(view.TargetCard(p.th, liveTarget(p), p.w))
		files := []view.File{{Path: "app/Http/Controllers/CheckoutController.php", Sym: view.Modified, Add: 3, Del: 12, Lines: true, Size: 5810},
			{Path: "public/css/app.css", Sym: view.Modified, Add: 2, Del: 27, Lines: true, Size: 17950}}
		dels := []view.File{{Path: "app/Services/Payment/InvoiceExport.php", Sym: view.Removed, Del: 184, Lines: true}}
		pl := view.Plan{Title: "Rollback", Meta: []string{"undo 20261210T091500Z-production", view.Summary(p.th, files)}, Files: files, Deletes: dels,
			Notes: []view.Part{view.Muted("the deploy marker goes back to commit 3f9c2a1")}}
		p.model(review(p, ReviewInput{Plan: pl, Verb: "Roll back", Target: "production", Env: "LIVE", Armed: true,
			Ask: func(n, d int, _ int64) string {
				return fmt.Sprintf("Roll back %d files and delete %d on production?", n, d)
			}}))
	}},
	{"restore-confirm", func(p *page) {
		p.header("restore", "acme-shop"+p.sep()+"production")
		p.block(view.TargetCard(p.th, liveTarget(p), p.w))
		files := []view.File{{Path: "public/css/app.css", Sym: view.Modified, Add: 1, Del: 3, Lines: true, Size: 18100}}
		pl := view.Plan{Title: "Restore", Meta: []string{"snapshot 20261209T220000Z-production", view.Summary(p.th, files)}, Files: files,
			Notes: []view.Part{view.Muted("the deploy marker goes back to commit 3f9c2a1 (as in the snapshot)")}}
		p.model(review(p, ReviewInput{Plan: pl, Verb: "Restore", Target: "production", Env: "LIVE",
			Ask: func(n, _ int, _ int64) string { return fmt.Sprintf("Restore %d file on production?", n) }}))
	}},
	{"verify", func(p *page) {
		p.header("verify", "acme-shop"+p.sep()+"production")
		p.block(view.TargetCard(p.th, liveTarget(p), p.w))
		p.message(false, "3 of 412 files do not match"+p.sep()+"1 extra on the server",
			view.Muted("compared with HEAD"+p.sep()+"8e41b07 2026-12-10 Validate coupon codes at checkout"),
			view.Bad(p.th, "missing on the server  app/Services/Payment/InvoiceExport.php"),
			view.Bad(p.th, "different  public/css/app.css  (local 18.0 KB, server 17.6 KB)"),
			view.Warn(p.th, "deleted locally, still on the server  public/js/legacy-checkout.js"),
			view.Warn(p.th, "only on the server  public/phpinfo.php  (20 B)"))
		p.message(true, "All 412 files match", view.Muted("compared with HEAD"+p.sep()+"8e41b07 2026-12-10 Validate coupon codes at checkout"))
	}},
	{"status", func(p *page) {
		p.header("status", "acme-shop"+p.sep()+"staging")
		p.block(view.TargetCard(p.th, stagingTarget(p), p.w))
		p.block(view.PlanCard(p.th, smallPlan(p), p.w))
	}},
	{"backup", func(p *page) {
		p.header("backup", "acme-shop"+p.sep()+"production")
		p.block(view.TargetCard(p.th, liveTarget(p), p.w))
		p.add(p.th.Styles.Spinner.Render("⠹") + " " + p.th.Styles.Title.Render("Copying") + "  " +
			p.th.Styles.Muted.Render("214 of 412"+p.sep()+"public/img/products/sku-1042.jpg"))
		p.add("  " + view.ProgressBar(p.th, 0.52, 40) + "  " + p.th.Styles.Muted.Render("38.1 MB of 73.4 MB"))
		p.lines = append(p.lines, "")
		p.block(view.Message(p.th, p.th.Styles.CardOK, p.th.Styles.Title.Render("Snapshot 20261210T091500Z-production"+p.sep()+"412 files"+p.sep()+"73.4 MB"),
			[]view.Part{view.Muted("398 unchanged and linked from the previous snapshot" + p.sep() + "took 4.1s"),
				view.Muted("stored in .hoist/snapshots/20261210T091500Z-production")}, p.w))
	}},
	{"clean", func(p *page) {
		p.header("clean", "acme-shop"+p.sep()+"production")
		p.block(view.TargetCard(p.th, liveTarget(p), p.w))
		pl := view.Plan{Title: "Leftovers", Meta: []string{"below httpdocs", "2 files"}, Flat: true,
			Deletes: []view.File{{Path: "public/css/.app.css.hoist-ab12cd34.tmp", Sym: view.Removed, Size: 18400},
				{Path: "routes/.web.php.hoist-ab12cd34.tmp.bak", Sym: view.Removed, Size: 1904}}}
		p.model(review(p, ReviewInput{Plan: pl, Verb: "Remove", Target: "production", Env: "LIVE", Armed: true,
			Ask: func(_, d int, _ int64) string { return fmt.Sprintf("Remove %d leftover files on production?", d) }}))
	}},
	{"clean-ignored", func(p *page) { p.model(cleanIgnored(p)) }},
	{"clean-ignored-list", func(p *page) { p.model(cleanIgnored(p, "home", "down")) }},
	{"clean-ignored-open", func(p *page) { p.model(cleanIgnored(p, "home", "down", "enter")) }},
	{"clean-ignored-nested", func(p *page) {
		p.model(cleanIgnored(p, "home", "down", "enter", "down", "enter", "down", "down", "space"))
	}},
	{"clean-ignored-done", func(p *page) {
		p.record(cleanIgnored(p, "home", "down", "enter", "down", "enter", "down", "down", "space", "left", "left", "left", "left", "esc", "enter"))
		p.message(true, "Done"+p.sep()+"31 deleted in 0.9s", view.Muted("backup 20261210T091500Z-production"+p.sep()+"undo with hoist rollback 20261210T091500Z-production"))
	}},
	{"mark", func(p *page) {
		p.header("mark", "acme-shop"+p.sep()+"production")
		p.block(view.TargetCard(p.th, liveTarget(p), p.w))
		p.message(true, "All 412 files match", view.Muted("compared with HEAD"+p.sep()+"8e41b07 2026-12-10 Validate coupon codes at checkout"))
		pl := view.Plan{Title: "Mark", Meta: []string{"8e41b07 2026-12-10 Validate coupon codes at checkout"},
			Notes: []view.Part{view.Muted("the deploy marker goes from commit 3f9c2a1 to commit 8e41b07")}}
		p.model(review(p, ReviewInput{Plan: pl, Verb: "Mark", Target: "production", Env: "LIVE", Extra: 1,
			Ask: func(int, int, int64) string { return "Record 8e41b07 as deployed on production?" }}))
	}},
	{"init-picker", func(p *page) {
		p.header("init", "acme-shop")
		p.block(view.TargetCard(p.th, liveTarget(p), p.w))
		p.model(picker(p, PickerInput{Mode: PickDir, Title: "Choose the remote folder that matches this project", Start: "/var/www"}, "down"))
	}},
	{"init-picker-new-folder", func(p *page) {
		p.header("init", "acme-shop")
		p.block(view.TargetCard(p.th, liveTarget(p), p.w))
		in := PickerInput{Mode: PickDir, Title: "Choose the remote folder that matches this project", Start: "/var/www",
			Mkdir: func(string) (string, error) { return "", nil }}
		p.model(picker(p, in, "n", "s", "h", "o", "p", "enter"))
	}},
	{"init-picker-done", func(p *page) {
		p.header("init", "acme-shop")
		p.block(view.TargetCard(p.th, liveTarget(p), p.w))
		in := PickerInput{Mode: PickDir, Title: "Choose the remote folder that matches this project", Start: "/var/www",
			Mkdir: func(d string) (string, error) {
				return "Created " + d + " · hoist rollback 20261210T091500Z-production removes it while empty", nil
			}}
		m := picker(p, in, "n", "s", "h", "o", "p", "enter", "enter")
		m.picked, m.done = "/var/www/shop", true
		p.model(m)
		p.add(p.th.Styles.OK.Render(p.th.Glyphs.OK) + " Wrote .hoist/config.toml with 1 target")
	}},
	{"edit-picker-filter", func(p *page) {
		p.header("edit", "acme-shop"+p.sep()+"production")
		p.block(view.TargetCard(p.th, liveTarget(p), p.w))
		p.model(picker(p, PickerInput{Mode: PickFile, Title: "Choose the file to edit", Start: "/var/www/acme-shop"}, "/", "h", "t"))
	}},
	{"browse", func(p *page) {
		p.header("browse", "acme-shop"+p.sep()+"production")
		p.block(view.TargetCard(p.th, liveTarget(p), p.w))
		in := PickerInput{Mode: Browse, Start: "/var/www/acme-shop", Mkdir: func(string) (string, error) { return "", nil },
			Download: func(remote.Entry, string) (string, error) { return "", nil }, Edit: func(string) (string, error) { return "", nil }}
		p.model(picker(p, in, "G", "space"))
	}},
	{"demo-menu", func(p *page) { p.model(menuAt(p, demoMenu(), p.w, 40, "down", "down")) }},
	{"demo-menu-30-rows", func(p *page) { p.model(menuAt(p, demoMenu(), p.w, 30)) }},
	{"demo-menu-20-rows", func(p *page) { p.model(menuAt(p, demoMenu(), p.w, 20, "pgdown")) }},
	{"demo-menu-narrow", func(p *page) { p.model(menuAt(p, demoMenu(), 50, 24, "down")) }},
	{"demo-next", func(p *page) { p.model(menuAt(p, demoNext(), p.w, 30, "down")) }},
	{"browse-release", func(p *page) {
		p.header("browse", "acme-shop"+p.sep()+"production")
		p.block(view.TargetCard(p.th, liveTarget(p), p.w))
		in := PickerInput{Mode: Browse, Start: "/srv/shop", Mkdir: func(string) (string, error) { return "", nil },
			Download: func(remote.Entry, string) (string, error) { return "", nil }, Edit: func(string) (string, error) { return "", nil }}
		p.model(picker(p, in))
	}},
}

// menuAt is a menu in a terminal of w by h cells.
func menuAt(p *page, in MenuInput, w, h int, keys ...string) *menuModel {
	in.Theme = p.th
	return menu(in, w, h, keys...)
}

func TestGoldenScreens(t *testing.T) {
	oldLocal, oldSince := time.Local, since
	time.Local = time.UTC
	since = func(time.Time) time.Duration { return 3 * time.Second }
	t.Cleanup(func() {
		time.Local, since = oldLocal, oldSince
	})
	dir := filepath.Join("testdata", "golden")
	want := map[string]bool{}
	for _, v := range variants {
		for _, w := range []int{80, 120} {
			for _, s := range screens {
				opts := v.opts
				opts.Profile = &v.profile
				p := &page{th: theme.New(opts), w: w}
				s.render(p)
				name := fmt.Sprintf("%s.%s.%d.ansi", s.name, v.name, w)
				want[name] = true
				for i, l := range p.lines {
					if lw := ansi.StringWidth(l); lw > w {
						t.Errorf("%s line %d is %d cells wide:\n%s", name, i+1, lw, ansi.Strip(l))
					}
					if v.name == "plain" && strings.Contains(l, "\x1b") {
						t.Errorf("%s line %d has escape codes", name, i+1)
					}
				}
				got := strings.Join(p.lines, "\n") + "\n"
				file := filepath.Join(dir, name)
				if *update {
					if err := os.MkdirAll(dir, 0o755); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(file, []byte(got), 0o644); err != nil {
						t.Fatal(err)
					}
					continue
				}
				b, err := os.ReadFile(file)
				if err != nil {
					t.Errorf("%s: %v (run with -update)", name, err)
					continue
				}
				if string(b) != got {
					t.Errorf("%s differs from the golden file (run with -update and review the gallery):\n%s", name, ansi.Strip(got))
				}
			}
		}
	}
	if *update {
		old, _ := filepath.Glob(filepath.Join(dir, "*.ansi"))
		sort.Strings(old)
		for _, f := range old {
			if !want[filepath.Base(f)] {
				_ = os.Remove(f)
			}
		}
	}
}

// massReview is a push with --delete whose base sits on the wrong branch:
// 63 of 204 files go (ADR 047).
func massReview(p *page, keys ...string) {
	p.header("push", "acme-shop"+p.sep()+"production")
	p.block(view.TargetCard(p.th, liveTarget(p), p.w))
	files := []view.File{{Path: "routes/web.php", Sym: view.Modified, Add: 1, Lines: true, Size: 1904}}
	var dels []view.File
	for i := range 41 {
		dels = append(dels, view.File{Path: fmt.Sprintf("app/Billing/Invoice%02d.php", i), Sym: view.Removed, Del: 40, Lines: true})
	}
	for i := range 22 {
		dels = append(dels, view.File{Path: fmt.Sprintf("resources/views/billing/part%02d.blade.php", i), Sym: view.Removed, Del: 12, Lines: true})
	}
	pl := view.Plan{Title: "Plan", Meta: []string{"3f9c2a1..8e41b07", "1 commit", view.Summary(p.th, files)}, Files: files, Deletes: dels,
		Notes: []view.Part{view.Warn(p.th, "63 deletes: 30 % of the 204 files, unusually many"+p.sep()+"app/ 41, resources/ 22"),
			view.Muted("is the base on the wrong branch or commit? confirm them in the review, or with --allow-mass-delete")}}
	mass := func(sel []bool) string {
		n := 0
		for _, on := range sel {
			if on {
				n++
			}
		}
		if n > 50 {
			return fmt.Sprintf("%d deletes: %d %% of the 204 files, unusually many", n, n*100/204)
		}
		return ""
	}
	p.model(review(p, ReviewInput{Plan: pl, Armed: true, MassDelete: mass}, keys...))
}

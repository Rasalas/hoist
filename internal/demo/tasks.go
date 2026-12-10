package demo

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/rasalas/hoist/internal/task"
)

// taskSim prints what a task would print on a real server or in a build;
// nothing runs. A scenario can make one command fail, once per session.
type taskSim struct {
	pace pace
	fail string // substring of the command that fails
	done string // file that records the failure happened
}

type taskLine struct {
	text  string
	delay time.Duration
}

func (t *taskSim) run(ctx context.Context, cmd string, out io.Writer) (int, error) {
	lines, code := taskOutput(cmd)
	if t.fail != "" && strings.Contains(cmd, t.fail) {
		if _, err := os.Stat(t.done); err != nil {
			lines, code = failOutput(cmd)
			os.WriteFile(t.done, []byte(cmd+"\n"), 0o600)
		}
	}
	for _, l := range lines {
		if err := t.pace.step(ctx, l.delay); err != nil {
			return -1, err
		}
		fmt.Fprintln(out, l.text)
	}
	return code, nil
}

// local answers build tasks (app.Runtime.RunLocal) without running them.
func (t *taskSim) local(ctx context.Context, c task.LocalCommand) (int, error) {
	return t.run(ctx, c.Command, c.Out)
}

func ms(n int) time.Duration { return time.Duration(n) * time.Millisecond }

func taskOutput(cmd string) ([]taskLine, int) {
	switch {
	case strings.Contains(cmd, "composer install"):
		return []taskLine{
			{"Installing dependencies from lock file", ms(250)},
			{"Verifying lock file contents can be installed on current platform.", ms(150)},
			{"Package operations: 0 installs, 3 updates, 0 removals", ms(300)},
			{"  - Upgrading laravel/framework (v11.31.0 => v11.34.2): Extracting archive", ms(350)},
			{"  - Upgrading symfony/mailer (v7.1.6 => v7.2.0): Extracting archive", ms(200)},
			{"  - Upgrading nesbot/carbon (3.8.0 => 3.8.2): Extracting archive", ms(200)},
			{"Generating optimized autoload files", ms(400)},
			{"> Illuminate\\Foundation\\ComposerScripts::postAutoloadDump", ms(150)},
			{"> @php artisan package:discover --ansi", ms(200)},
			{"   INFO  Discovering packages.", ms(150)},
			{"  laravel/tinker ........................................ DONE", ms(100)},
			{"  nesbot/carbon ......................................... DONE", ms(100)},
			{"64 packages you are using are looking for funding.", ms(150)},
		}, 0
	case strings.Contains(cmd, "artisan migrate"):
		return []taskLine{
			{"   INFO  Running migrations.", ms(400)},
			{"  2026_12_09_101500_add_gift_voucher_to_orders ......... 38.21ms DONE", ms(600)},
			{"  2026_12_09_141200_create_invoice_exports_table ....... 21.67ms DONE", ms(400)},
		}, 0
	case strings.Contains(cmd, "artisan optimize:clear"):
		return []taskLine{
			{"   INFO  Clearing cached bootstrap files.", ms(300)},
			{"  cache ........................................ 4.12ms DONE", ms(150)},
			{"  compiled ..................................... 1.03ms DONE", ms(150)},
			{"  config ....................................... 0.88ms DONE", ms(150)},
			{"  views ........................................ 9.41ms DONE", ms(200)},
		}, 0
	case strings.Contains(cmd, "artisan optimize"):
		return []taskLine{
			{"   INFO  Caching framework bootstrap, configuration, and metadata.", ms(300)},
			{"  config ....................................... 22.10ms DONE", ms(250)},
			{"  events ........................................ 1.92ms DONE", ms(150)},
			{"  routes ....................................... 31.40ms DONE", ms(250)},
			{"  views ....................................... 118.77ms DONE", ms(450)},
		}, 0
	case strings.Contains(cmd, "artisan queue:restart"):
		return []taskLine{{"   INFO  Broadcasting queue restart signal.", ms(500)}}, 0
	case strings.Contains(cmd, "artisan storage:link"):
		return []taskLine{{"   INFO  The [public/storage] link has been connected to [storage/app/public].", ms(300)}}, 0
	case strings.Contains(cmd, "npm ci"), strings.Contains(cmd, "npm run build"):
		return []taskLine{
			{"added 214 packages, and audited 215 packages in 3s", ms(700)},
			{"> build", ms(150)},
			{"> vite build", ms(150)},
			{"vite v6.0.3 building for production...", ms(300)},
			{"✓ 48 modules transformed.", ms(500)},
			{"public/build/manifest.json             0.27 kB │ gzip:  0.15 kB", ms(100)},
			{"public/build/assets/app-4ed993c7.css  31.84 kB │ gzip:  6.12 kB", ms(100)},
			{"public/build/assets/app-9b8f1a2d.js   86.07 kB │ gzip: 31.40 kB", ms(100)},
			{"✓ built in 1.42s", ms(150)},
		}, 0
	}
	return []taskLine{{"(demo) " + cmd, ms(300)}, {"done", ms(400)}}, 0
}

func failOutput(cmd string) ([]taskLine, int) {
	switch {
	case strings.Contains(cmd, "artisan migrate"):
		return []taskLine{
			{"   INFO  Running migrations.", ms(400)},
			{"  2026_12_09_101500_add_gift_voucher_to_orders ......... 12.04ms FAIL", ms(600)},
			{"", 0},
			{"   Illuminate\\Database\\QueryException", ms(100)},
			{"", 0},
			{"  SQLSTATE[42S21]: Column already exists: 1060 Duplicate column name 'gift_voucher_id'", 0},
			{"  (Connection: mysql, SQL: alter table `orders` add `gift_voucher_id` varchar(255) null)", 0},
		}, 1
	case strings.Contains(cmd, "artisan queue:restart"):
		return []taskLine{
			{"", ms(500)},
			{"In PhpRedisConnector.php line 159:", ms(100)},
			{"", 0},
			{"  Connection refused [tcp://127.0.0.1:6379]", 0},
		}, 1
	}
	return []taskLine{{"(demo) " + cmd, ms(300)}, {"error: simulated failure", ms(300)}}, 1
}

package demo

const releaseConfig = `# The demo target: a simulated server on this machine (hoist demo).
[targets.demo]
protocol = "ssh"
host = "demo.invalid"
user = "demo"
remote_root = "/home/demo/acme-shop"
shared = [".env", "storage/"]
public_dir = "public"
url = "https://demo.invalid"

[targets.demo.build]
tasks = ["composer:install"]

[targets.demo.tasks]
before_switch = ["laravel:migrate"]
after_switch = ["laravel:optimize", "laravel:queue:restart"]
`

const laravelGitignore = `/vendor/
/node_modules/
/public/build/
/.env
/storage/*.key

# hoist: personal overrides, deploy backups, snapshots and saved plans
/.hoist/config.local.toml
/.hoist/backups/
/.hoist/snapshots/
/.hoist/plans/
/.hoist/cache/
/.hoist/pulls/
`

const checkoutControllerV1 = `<?php

namespace App\Http\Controllers;

use App\Models\Order;
use Illuminate\Http\Request;

class CheckoutController extends Controller
{
    public function summary(Request $request)
    {
        $order = Order::current($request->user());

        return view('checkout.summary', ['order' => $order]);
    }

    public function place(Request $request)
    {
        $order = Order::current($request->user());
        $order->place($request->validate(['payment' => 'required|in:card,invoice']));

        return redirect()->route('checkout.done', $order);
    }
}
`

const checkoutControllerV2 = `<?php

namespace App\Http\Controllers;

use App\Models\Order;
use App\Services\Payment\GiftVoucher;
use Illuminate\Http\Request;

class CheckoutController extends Controller
{
    public function summary(Request $request)
    {
        $order = Order::current($request->user());

        return view('checkout.summary', ['order' => $order, 'gift' => GiftVoucher::availableFor($order)]);
    }

    public function place(Request $request)
    {
        $order = Order::current($request->user());
        $data = $request->validate([
            'payment' => 'required|in:card,invoice,gift',
            'iban' => 'required_if:payment,gift|nullable|iban',
        ]);
        $order->place($data);

        return redirect()->route('checkout.done', $order);
    }
}
`

const giftVoucher = `<?php

namespace App\Services\Payment;

use App\Models\Order;
use Illuminate\Support\Str;

final class GiftVoucher
{
    public static function availableFor(Order $order): bool
    {
        return $order->country === 'DE' && $order->total < 100_000;
    }

    public static function reference(Order $order): string
    {
        return 'ACME-' . $order->id . '-' . Str::upper(Str::random(6));
    }
}
`

const migrationOrders = `<?php

use Illuminate\Database\Migrations\Migration;
use Illuminate\Database\Schema\Blueprint;
use Illuminate\Support\Facades\Schema;

return new class extends Migration
{
    public function up(): void
    {
        Schema::create('orders', function (Blueprint $table) {
            $table->id();
            $table->foreignId('user_id')->constrained();
            $table->string('country', 2);
            $table->unsignedInteger('total');
            $table->timestamps();
        });
    }
};
`

const migrationGift = `<?php

use Illuminate\Database\Migrations\Migration;
use Illuminate\Database\Schema\Blueprint;
use Illuminate\Support\Facades\Schema;

return new class extends Migration
{
    public function up(): void
    {
        Schema::table('orders', function (Blueprint $table) {
            $table->string('gift_voucher_id')->nullable();
        });
    }
};
`

func summaryView(gift bool) string {
	s := `@extends('layouts.app')

@section('content')
  <h1>Your order</h1>
  @include('checkout.partials.items', ['items' => $order->items])
  <form method="post" action="{{ route('checkout.place') }}">
    @csrf
    <label><input type="radio" name="payment" value="card" checked> Card</label>
    <label><input type="radio" name="payment" value="invoice"> Invoice</label>
`
	if gift {
		s += `    @if ($gift)
      <label><input type="radio" name="payment" value="gift"> Gift voucher (code)</label>
      <input name="iban" placeholder="IBAN" autocomplete="off">
    @endif
`
	}
	return s + `    <button class="button">Place order</button>
  </form>
@endsection
`
}

// laravelV1 writes the shop as a Laravel app and deploys its first release.
func laravelV1(b *builder) {
	b.write(".gitignore", laravelGitignore)
	b.write(".hoist/config.toml", releaseConfig)
	b.write(".env.example", "APP_NAME=\"Acme Shop\"\nAPP_ENV=production\nAPP_KEY=\nDB_CONNECTION=mysql\nQUEUE_CONNECTION=redis\n")
	b.write("artisan", "#!/usr/bin/env php\n<?php\n\ndefine('LARAVEL_START', microtime(true));\n\n$status = (require_once __DIR__.'/bootstrap/app.php')->handleCommand(new Symfony\\Component\\Console\\Input\\ArgvInput);\n\nexit($status);\n")
	b.write("bootstrap/app.php", "<?php\n\nuse Illuminate\\Foundation\\Application;\n\nreturn Application::configure(basePath: dirname(__DIR__))\n    ->withRouting(web: __DIR__.'/../routes/web.php')\n    ->create();\n")
	b.write("composer.json", "{\n    \"name\": \"acme/shop\",\n    \"require\": {\n        \"php\": \"^8.2\",\n        \"laravel/framework\": \"^11.31\"\n    }\n}\n")
	b.write("composer.lock", "{\n    \"content-hash\": \"5c1a7f0e2b9d4c3a8e6f1d0b7a9c2e4f\",\n    \"packages\": []\n}\n")
	b.write("app/Http/Controllers/Controller.php", "<?php\n\nnamespace App\\Http\\Controllers;\n\nabstract class Controller\n{\n}\n")
	b.write("app/Http/Controllers/CheckoutController.php", checkoutControllerV1)
	b.write("app/Models/Order.php", "<?php\n\nnamespace App\\Models;\n\nuse Illuminate\\Database\\Eloquent\\Model;\n\nclass Order extends Model\n{\n    protected $fillable = ['country', 'total'];\n}\n")
	b.write("routes/web.php", "<?php\n\nuse App\\Http\\Controllers\\CheckoutController;\nuse Illuminate\\Support\\Facades\\Route;\n\nRoute::view('/', 'home');\nRoute::get('/checkout', [CheckoutController::class, 'summary'])->name('checkout.summary');\nRoute::post('/checkout', [CheckoutController::class, 'place'])->name('checkout.place');\n")
	b.write("resources/views/layouts/app.blade.php", "<!doctype html>\n<html lang=\"en\">\n<head>\n  <meta charset=\"utf-8\">\n  <title>Acme Shop</title>\n  <link rel=\"stylesheet\" href=\"/css/app.css\">\n</head>\n<body>\n  @yield('content')\n</body>\n</html>\n")
	b.write("resources/views/home.blade.php", "@extends('layouts.app')\n\n@section('content')\n  <h1>Fresh coffee, roasted in Berlin</h1>\n@endsection\n")
	b.write("resources/views/checkout/summary.blade.php", summaryView(false))
	b.write("database/migrations/2026_11_02_090000_create_orders_table.php", migrationOrders)
	b.write("public/index.php", "<?php\n\nuse Illuminate\\Http\\Request;\n\ndefine('LARAVEL_START', microtime(true));\n\nrequire __DIR__.'/../vendor/autoload.php';\n\n(require_once __DIR__.'/../bootstrap/app.php')->handleRequest(Request::capture());\n")
	b.write("public/.htaccess", "<IfModule mod_rewrite.c>\n    RewriteEngine On\n    RewriteCond %{REQUEST_FILENAME} !-f\n    RewriteRule ^ index.php [L]\n</IfModule>\n")
	b.write("public/css/app.css", css("#b45309", ""))
	b.write("storage/app/.gitignore", "*\n!.gitignore\n")
	b.write("storage/logs/.gitignore", "*\n!.gitignore\n")
	b.git("init", "-q", "-b", "main")
	b.commit("Acme Shop on Laravel")
	b.server("/home/demo/acme-shop/shared/.env", "APP_NAME=\"Acme Shop\"\nAPP_ENV=production\nAPP_KEY=base64:c2VjcmV0LWRlbW8ta2V5LW5vdC1yZWFs\nDB_CONNECTION=mysql\nQUEUE_CONNECTION=redis\n")
}

// laravelV2 adds gift vouchers with a migration.
func laravelV2(b *builder) {
	b.write("app/Http/Controllers/CheckoutController.php", checkoutControllerV2)
	b.write("app/Services/Payment/GiftVoucher.php", giftVoucher)
	b.write("database/migrations/2026_12_09_101500_add_gift_voucher_to_orders.php", migrationGift)
	b.write("resources/views/checkout/summary.blade.php", summaryView(true))
	b.write("public/css/app.css", css("#0369a1", ""))
	b.commit("Checkout: pay with a gift voucher")
}

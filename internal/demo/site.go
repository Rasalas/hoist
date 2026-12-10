package demo

import (
	"fmt"
	"strings"
)

// The sample project: a small PHP shop, and a Laravel version of it for
// release targets. Contents only need to look plausible in plans and diffs.

const gitignore = `/vendor/
/node_modules/
.DS_Store

# hoist: personal overrides, deploy backups, snapshots and saved plans
/.hoist/config.local.toml
/.hoist/backups/
/.hoist/snapshots/
/.hoist/plans/
/.hoist/cache/
/.hoist/pulls/
`

const filephaseConfig = `# The demo target: a simulated server on this machine (hoist demo).
[targets.demo]
protocol = "sftp"
host = "demo.invalid"
user = "demo"
remote_root = "/var/www/acme-shop"
include = ["/vendor/"]
url = "https://demo.invalid"
`

func header(nav ...string) string {
	var b strings.Builder
	b.WriteString(`<?php /** @var string $title */ ?>
<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <title><?= htmlspecialchars($title) ?> · Acme Shop</title>
  <link rel="stylesheet" href="/assets/css/site.css">
  <script src="/assets/js/app.js" defer></script>
</head>
<body>
<header class="site-header">
  <a class="logo" href="/"><img src="/assets/img/logo.svg" alt="Acme Shop"></a>
  <nav>
`)
	for _, n := range nav {
		fmt.Fprintf(&b, "    <a href=\"/%s.php\">%s</a>\n", strings.ToLower(n), n)
	}
	b.WriteString("  </nav>\n</header>\n<main>\n")
	return b.String()
}

func footer(year, phone string) string {
	return `</main>
<footer class="site-footer">
  <section class="contact">
    <h2>Questions?</h2>
    <p>Call us on ` + phone + `, Monday to Friday, 9–17.</p>
    <p><a href="/contact.php">Write to us</a></p>
  </section>
  <section class="legal">
    <a href="/imprint.php">Imprint</a>
    <a href="/privacy.php">Privacy</a>
    <a href="/terms.php">Terms</a>
  </section>
  <p class="copyright">© ` + year + ` Acme Shop GmbH</p>
</footer>
</body>
</html>
`
}

func page(title, body string) string {
	return `<?php
require __DIR__ . '/vendor/autoload.php';

$title = '` + title + `';
require __DIR__ . '/templates/header.php';
?>
` + body + `
<?php require __DIR__ . '/templates/footer.php';
`
}

func css(accent string, extra string) string {
	return `:root {
  --accent: ` + accent + `;
  --text: #1f2933;
  --muted: #616e7c;
  --radius: 6px;
}

body {
  margin: 0;
  font: 16px/1.5 system-ui, sans-serif;
  color: var(--text);
}

.site-header {
  display: flex;
  align-items: center;
  justify-content: space-between;
  padding: 1rem 2rem;
  border-bottom: 1px solid #e4e7eb;
}

.site-header nav a {
  margin-left: 1.5rem;
  color: var(--text);
  text-decoration: none;
}

.product-card {
  border: 1px solid #e4e7eb;
  border-radius: var(--radius);
  padding: 1rem;
}

.button {
  background: var(--accent);
  color: #fff;
  border-radius: var(--radius);
  padding: .5rem 1rem;
}
` + extra
}

const cartV1 = `<?php

namespace Acme;

final class Cart
{
    /** @var array<string, int> */
    private array $items = [];

    public function add(string $sku, int $quantity = 1): void
    {
        $this->items[$sku] = ($this->items[$sku] ?? 0) + $quantity;
    }

    public function remove(string $sku): void
    {
        unset($this->items[$sku]);
    }

    public function count(): int
    {
        return array_sum($this->items);
    }

    /** @return array<string, int> */
    public function items(): array
    {
        return $this->items;
    }
}
`

const cartV2 = `<?php

namespace Acme;

final class Cart
{
    /** @var array<string, int> */
    private array $items = [];

    public function add(string $sku, int $quantity = 1): void
    {
        if ($quantity < 1) {
            throw new \InvalidArgumentException('quantity must be positive');
        }
        $this->items[$sku] = ($this->items[$sku] ?? 0) + $quantity;
    }

    public function remove(string $sku): void
    {
        unset($this->items[$sku]);
    }

    public function count(): int
    {
        return array_sum($this->items);
    }

    public function isEmpty(): bool
    {
        return $this->items === [];
    }

    /** @return array<string, int> */
    public function items(): array
    {
        return $this->items;
    }
}
`

const invoiceCsv = `<?php

namespace Acme\Payment;

use Acme\Cart;

/** Writes the day's invoices as a CSV file for the accounting software. */
final class InvoiceCsv
{
    public function __construct(private string $creditorId, private string $iban)
    {
    }

    /** @param list<array{name: string, iban: string, amount: int, mandate: string}> $debits */
    public function render(array $debits, \DateTimeImmutable $due): string
    {
        $xml = new \XMLWriter();
        $xml->openMemory();
        $xml->startDocument('1.0', 'UTF-8');
        $xml->startElement('Document');
        $xml->writeAttribute('xmlns', 'urn:iso:std:iso:20022:tech:xsd:pain.008.001.02');
        foreach ($debits as $debit) {
            $xml->startElement('DrctDbtTxInf');
            $xml->writeElement('InstdAmt', number_format($debit['amount'] / 100, 2, '.', ''));
            $xml->writeElement('MndtId', $debit['mandate']);
            $xml->writeElement('Nm', $debit['name']);
            $xml->writeElement('IBAN', $debit['iban']);
            $xml->endElement();
        }
        $xml->endElement();
        return $xml->outputMemory();
    }
}
`

const mailer = `<?php

namespace Acme;

final class Mailer
{
    public function __construct(private string $from = 'shop@example.invalid')
    {
    }

    public function send(string $to, string $subject, string $body): bool
    {
        $headers = 'From: ' . $this->from . "\r\nContent-Type: text/plain; charset=utf-8";
        return mail($to, $subject, $body, $headers);
    }
}
`

const productCard = `<?php /** @var array{name: string, price: int, image: string, sku: string} $product */ ?>
<article class="product-card">
  <img src="<?= htmlspecialchars($product['image']) ?>" alt="">
  <h3><?= htmlspecialchars($product['name']) ?></h3>
  <p class="price"><?= number_format($product['price'] / 100, 2, ',', '.') ?> €</p>
  <form method="post" action="/cart.php">
    <input type="hidden" name="sku" value="<?= htmlspecialchars($product['sku']) ?>">
    <button class="button">Add to cart</button>
  </form>
</article>
`

const cartBadge = `<?php /** @var Acme\Cart $cart */ ?>
<a class="cart-badge" href="/cart.php" aria-label="Cart">
  <svg width="20" height="20" viewBox="0 0 24 24"><path d="M7 4h-2l-1 2h2l3.6 7.6-1.4 2.4h12v-2h-10.4l1-2h7.4l3-6h-14.2z"/></svg>
  <?php if (!$cart->isEmpty()): ?>
    <span class="count"><?= $cart->count() ?></span>
  <?php endif ?>
</a>
`

const appJS = `document.addEventListener('DOMContentLoaded', () => {
  document.querySelectorAll('form[action="/cart.php"]').forEach((form) => {
    form.addEventListener('submit', async (event) => {
      event.preventDefault();
      const response = await fetch(form.action, { method: 'POST', body: new FormData(form) });
      if (response.ok) {
        document.dispatchEvent(new CustomEvent('cart:changed'));
      }
    });
  });
});
`

const legacyCheckout = `// Old checkout, replaced by the server-side summary in 2026.
function validateCheckout(form) {
  var ok = true;
  ['name', 'street', 'zip', 'city'].forEach(function (field) {
    if (!form[field].value) {
      form[field].classList.add('error');
      ok = false;
    }
  });
  return ok;
}
`

const logo = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 120 32"><text x="0" y="24" font-family="system-ui" font-weight="700" font-size="24">acme</text></svg>
`

const htaccess = `RewriteEngine On
RewriteCond %{HTTPS} off
RewriteRule ^ https://%{HTTP_HOST}%{REQUEST_URI} [L,R=301]

<FilesMatch "\.(sql|log|env)$">
  Require all denied
</FilesMatch>
`

func vendorAutoload(version string) string {
	return `<?php
// Composer autoloader (generated, ` + version + `)
spl_autoload_register(function (string $class): void {
    foreach (['Acme\\' => __DIR__ . '/../src/', 'Acme\\Pay\\' => __DIR__ . '/acme/pay/src/'] as $prefix => $dir) {
        if (str_starts_with($class, $prefix)) {
            require $dir . str_replace('\\', '/', substr($class, strlen($prefix))) . '.php';
        }
    }
});
`
}

func vendorClient(timeout string) string {
	return `<?php

namespace Acme\Pay;

final class Client
{
    public function __construct(private string $apiKey, private float $timeout = ` + timeout + `)
    {
    }

    public function charge(int $amount, string $currency, string $token): array
    {
        $ch = curl_init('https://pay.example.invalid/v1/charges');
        curl_setopt_array($ch, [
            CURLOPT_POST => true,
            CURLOPT_RETURNTRANSFER => true,
            CURLOPT_TIMEOUT => $this->timeout,
            CURLOPT_HTTPHEADER => ['Authorization: Bearer ' . $this->apiKey],
            CURLOPT_POSTFIELDS => http_build_query(compact('amount', 'currency', 'token')),
        ]);
        return json_decode((string) curl_exec($ch), true) ?? [];
    }
}
`
}

// shopV1 writes the first version of the PHP shop.
func shopV1(b *builder) { shopFiles(b, true) }

// shopFiles writes the shop's first version, with or without hoist's config.
func shopFiles(b *builder, configured bool) {
	if configured {
		b.write(".gitignore", gitignore)
		b.write(".hoist/config.toml", filephaseConfig)
	} else {
		b.write(".gitignore", "/vendor/\n/node_modules/\n.DS_Store\n")
	}
	b.write(".htaccess", htaccess)
	b.write("composer.json", "{\n    \"name\": \"acme/shop\",\n    \"require\": {\n        \"php\": \">=8.2\",\n        \"acme/pay\": \"^2.1\"\n    }\n}\n")
	b.write("index.php", page("Home", "<h1>Fresh coffee, roasted in Berlin</h1>\n<?php foreach (require __DIR__ . '/data/products.php' as $product) {\n    require __DIR__ . '/templates/product-card.php';\n} ?>"))
	b.write("about.php", page("About us", "<h1>About us</h1>\n<p>We roast small batches every Tuesday and Friday.</p>"))
	b.write("contact.php", page("Contact", "<h1>Contact</h1>\n<p>Phone: +49 30 1234567</p>\n<p>Mail: hello@example.invalid</p>"))
	b.write("data/products.php", "<?php\n\nreturn [\n    ['sku' => 'ESP-250', 'name' => 'Espresso Roma', 'price' => 1190, 'image' => '/assets/img/espresso.jpg'],\n    ['sku' => 'FIL-500', 'name' => 'Filter Blend', 'price' => 1690, 'image' => '/assets/img/filter.jpg'],\n];\n")
	b.write("templates/header.php", header("Shop", "About", "Contact"))
	b.write("templates/footer.php", footer("2025", "+49 30 1234567"))
	b.write("templates/product-card.php", productCard)
	b.write("assets/css/site.css", css("#b45309", ""))
	b.write("assets/js/app.js", appJS)
	b.write("assets/js/legacy-checkout.js", legacyCheckout)
	b.write("assets/img/logo.svg", logo)
	b.write("src/Cart.php", cartV1)
	b.write("src/Mailer.php", mailer)
	b.write("vendor/autoload.php", vendorAutoload("2.1.0"))
	b.write("vendor/acme/pay/src/Client.php", vendorClient("10.0"))
	b.git("init", "-q", "-b", "main")
	b.commit("Acme Shop: first version")
}

// shopV2 is the next feature: CSV invoice, a cart badge, an update of acme/pay.
func shopV2(b *builder) {
	b.write("src/Cart.php", cartV2)
	b.write("src/Payment/InvoiceCsv.php", invoiceCsv)
	b.write("templates/partials/cart-badge.php", cartBadge)
	b.write("templates/header.php", header("Shop", "Coffee", "About", "Contact"))
	b.write("assets/css/site.css", css("#0369a1", "\n.cart-badge .count {\n  background: var(--accent);\n  color: #fff;\n  border-radius: 999px;\n  padding: 0 .4rem;\n}\n"))
	b.remove("assets/js/legacy-checkout.js")
	b.write("vendor/acme/pay/src/Client.php", vendorClient("20.0"))
	b.write("vendor/autoload.php", vendorAutoload("2.2.0"))
	b.commit("Checkout: CSV invoice and a cart badge")
}

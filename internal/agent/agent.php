<?php
// hoist agent (ADR 052), generated for one run of hoist. It answers only
// signed requests, performs only the actions listed in its configuration and
// removes itself; anything else gets a bare 404. Needs PHP 7.4.
HoistAgent::main(json_decode(base64_decode('@@CONFIG@@'), true));

final class HoistAgent
{
    const MAX_BODY = 65536;
    const TAIL = 40;

    private static $cfg;
    private static $key = '';
    private static $seq = 0;
    private static $meta;
    private static $live;
    private static $buf = '';
    private static $tail = array();
    private static $lines = 0;
    private static $written = 0.0;
    private static $running = false;
    private static $finished = false;
    private static $env = array();

    public static function main($cfg)
    {
        if (!is_array($cfg) || !isset($cfg['id'], $cfg['files'], $cfg['actions'])) {
            self::notFound();
        }
        self::$cfg = $cfg;
        self::$meta = __DIR__ . str_repeat('/..', (int) $cfg['up_meta']) . '/.hoist';
        self::$live = __DIR__ . str_repeat('/..', (int) $cfg['up_live']);
        if (self::expired()) {
            self::removeAll();
            self::notFound();
        }
        if (!isset($_SERVER['REQUEST_METHOD']) || $_SERVER['REQUEST_METHOD'] !== 'POST') {
            self::notFound();
        }
        $seq = self::header('SEQ');
        $nonce = self::header('NONCE');
        $sig = self::header('SIGNATURE');
        if (!preg_match('/^[1-9][0-9]{0,15}$/', $seq) || !preg_match('/^[0-9a-f]{32}$/', $nonce) || !preg_match('/^[0-9a-f]{64}$/', $sig)) {
            self::notFound();
        }
        if (isset($_SERVER['CONTENT_LENGTH']) && (int) $_SERVER['CONTENT_LENGTH'] > self::MAX_BODY) {
            self::notFound();
        }
        $body = file_get_contents('php://input', false, null, 0, self::MAX_BODY + 1);
        if (!is_string($body) || strlen($body) > self::MAX_BODY) {
            self::notFound();
        }
        $key = self::key();
        if ($key === '') {
            self::notFound();
        }
        $want = hash_hmac('sha256', "POST\n" . basename(__FILE__) . "\n" . $seq . "\n" . $nonce . "\n" . hash('sha256', $body), $key);
        if (!hash_equals($want, $sig)) {
            self::notFound();
        }
        $req = json_decode($body, true);
        if (!is_array($req) || !isset($req['action'], $req['lock']) || !is_string($req['action']) || !is_string($req['lock'])) {
            self::notFound();
        }
        // The run that uploaded the agent must still hold the deploy lock.
        if (!hash_equals((string) $cfg['lock'], $req['lock']) || !self::lockHeld()) {
            self::notFound();
        }
        $action = $req['action'];
        $index = -1;
        if ($action === 'task') {
            $index = isset($req['task']) && is_int($req['task']) ? $req['task'] : -1;
            if ($index < 0 || $index >= count($cfg['actions'])) {
                self::notFound();
            }
        } elseif ($action !== 'probe' && $action !== 'shutdown') {
            self::notFound();
        }
        $env = isset($req['env']) && is_array($req['env']) ? $req['env'] : array();
        self::$key = $key;
        $ok = self::advance((int) $seq);
        if ($ok === 0) {
            self::notFound(); // a replayed or reordered request
        }
        self::$seq = (int) $seq;
        self::stream();
        if ($ok < 0) {
            self::finish(1, 'PHP cannot write ' . self::file('seq') . ': the web server needs write access to .hoist/ (does PHP run as the FTP user?)', array());
            return;
        }
        if ($action === 'probe') {
            self::probe();
        } elseif ($action === 'shutdown') {
            self::removeAll();
            self::finish(0, '', array());
        } else {
            self::task($cfg['actions'][$index], $env);
        }
    }

    private static function notFound()
    {
        http_response_code(404);
        header('Content-Type: text/plain');
        header('Cache-Control: no-store');
        exit;
    }

    private static function header($name)
    {
        $k = 'HTTP_X_HOIST_' . $name;
        return isset($_SERVER[$k]) && is_string($_SERVER[$k]) ? $_SERVER[$k] : '';
    }

    private static function file($kind)
    {
        return self::$meta . '/' . self::$cfg['files'][$kind];
    }

    private static function expired()
    {
        clearstatcache();
        $last = max((int) @filemtime(__FILE__), (int) @filemtime(self::file('seq')));
        return $last <= 0 || time() - $last > (int) self::$cfg['ttl'];
    }

    private static function removeAll()
    {
        foreach (array('key', 'seq', 'status', 'tmp') as $k) {
            @unlink(self::file($k));
        }
        @unlink(__FILE__);
    }

    private static function key()
    {
        $hex = (string) self::$cfg['key'];
        if ($hex === '') {
            $hex = trim((string) @file_get_contents(self::file('key'), false, null, 0, 200));
        }
        return preg_match('/^[0-9a-f]{64}$/', $hex) ? hex2bin($hex) : '';
    }

    private static function lockHeld()
    {
        for ($i = 0; $i < 5; $i++) {
            $raw = @file_get_contents(self::$meta . '/' . self::$cfg['files']['lock'], false, null, 0, 65536);
            if (is_string($raw) && $raw !== '') {
                $l = json_decode($raw, true);
                return is_array($l) && isset($l['token']) && is_string($l['token']) && hash_equals((string) self::$cfg['lock'], $l['token']);
            }
            usleep(100000); // hoist renews the lock through a temp name and a rename
        }
        return false;
    }

    // advance stores seq if it is newer than the last one: 1 stored, 0 not
    // newer, -1 the file cannot be written.
    private static function advance($seq)
    {
        $fp = @fopen(self::file('seq'), 'c+');
        if ($fp === false) {
            return -1;
        }
        @chmod(self::file('seq'), 0600);
        if (!flock($fp, LOCK_EX)) {
            fclose($fp);
            return -1;
        }
        $last = (int) trim((string) stream_get_contents($fp));
        $res = 0;
        if ($seq > $last) {
            $res = -1;
            if (ftruncate($fp, 0) && rewind($fp) && fwrite($fp, (string) $seq) !== false && fflush($fp)) {
                $res = 1;
            }
        }
        flock($fp, LOCK_UN);
        fclose($fp);
        return $res;
    }

    private static function stream()
    {
        @ini_set('zlib.output_compression', '0');
        @ini_set('implicit_flush', '1');
        if (function_exists('apache_setenv')) {
            @apache_setenv('no-gzip', '1');
        }
        header('Content-Type: application/x-ndjson');
        header('Cache-Control: no-store');
        header('X-Accel-Buffering: no');
        while (ob_get_level() > 0) {
            @ob_end_flush();
        }
        ob_implicit_flush(true);
        ignore_user_abort(true);
        if (function_exists('set_time_limit')) {
            @set_time_limit(0);
        }
    }

    private static function json($v)
    {
        $s = json_encode($v, JSON_UNESCAPED_SLASHES | JSON_UNESCAPED_UNICODE | JSON_INVALID_UTF8_SUBSTITUTE);
        return $s === false ? '{}' : $s;
    }

    private static function emit($v)
    {
        echo self::json($v), "\n";
        @flush();
    }

    // finish signs the result, records it in the status file and sends it.
    private static function finish($code, $error, $extra)
    {
        if (self::$finished) {
            return;
        }
        self::$finished = true;
        $body = self::json(array('seq' => self::$seq, 'code' => (int) $code, 'error' => (string) $error) + $extra);
        $done = array('body' => $body, 'mac' => hash_hmac('sha256', "done\n" . $body, self::$key));
        if (self::$running) {
            self::status('done', $done);
        }
        if (is_file(self::file('seq'))) {
            @touch(self::file('seq')); // the next request counts its 15 minutes from here
        }
        self::emit(array('t' => 'done') + $done);
    }

    private static function status($state, $done)
    {
        $doc = array('seq' => self::$seq, 'state' => $state, 'lines' => self::$lines, 'tail' => self::$tail);
        if ($done !== null) {
            $doc += $done;
        }
        $tmp = self::file('tmp');
        if (@file_put_contents($tmp, self::json($doc)) !== false) {
            @chmod($tmp, 0600);
            @rename($tmp, self::file('status'));
        }
        self::$written = microtime(true);
    }

    private static function probe()
    {
        @chmod(self::file('key'), 0600);
        $live = self::$live;
        $info = array(
            'php' => PHP_VERSION,
            'sapi' => PHP_SAPI,
            'disable_functions' => (string) ini_get('disable_functions'),
            'max_execution_time' => (int) ini_get('max_execution_time'),
            'open_basedir' => (string) ini_get('open_basedir'),
            'opcache' => function_exists('opcache_reset') ? (ini_get('opcache.enable') ? 'on' : 'off') : 'missing',
            'artisan' => is_file($live . '/artisan'),
            'laravel' => is_file($live . '/bootstrap/app.php') && is_file($live . '/vendor/autoload.php'),
            'symlink' => function_exists('symlink'),
            'set_time_limit' => function_exists('set_time_limit'),
            'root' => (string) realpath($live),
        );
        $err = '';
        if (PHP_VERSION_ID < 70400) {
            $err = 'PHP ' . PHP_VERSION . ' is too old: the agent needs PHP 7.4 or later';
        }
        self::finish($err === '' ? 0 : 1, $err, array('info' => $info));
    }

    private static function task($a, $env)
    {
        self::$running = true;
        register_shutdown_function(array('HoistAgent', 'shutdown'));
        self::status('running', null);
        $argv = array('artisan');
        if ($a['kind'] === 'artisan') {
            $argv = array_merge($argv, $a['argv'], array('--no-interaction'));
        } elseif ($a['kind'] === 'php') {
            $argv = array($a['file']);
        }
        self::clearRequest($env, $argv, $a['kind'] === 'artisan');
        @chdir(self::$live);
        $level = ob_get_level();
        ob_start(array('HoistAgent', 'capture'), 1);
        $extra = array();
        $err = '';
        try {
            $code = self::act($a, $extra);
        } catch (\Throwable $e) {
            $code = 1;
            $err = get_class($e) . ': ' . $e->getMessage();
        }
        while (ob_get_level() > $level) {
            @ob_end_flush();
        }
        if (is_string($code)) {
            $err = $code;
            $code = 1;
        }
        self::finish($code, $err, $extra);
    }

    // act performs one action; a string is a failure before it started.
    private static function act($a, &$extra)
    {
        $live = self::$live;
        switch ($a['kind']) {
            case 'opcache':
                if (!function_exists('opcache_reset')) {
                    $extra['opcache'] = 'missing';
                } elseif (!ini_get('opcache.enable')) {
                    $extra['opcache'] = 'off';
                } else {
                    $extra['opcache'] = @opcache_reset() ? 'ok' : 'denied';
                }
                return 0;
            case 'php':
                $file = $live . '/' . $a['file'];
                if (!is_file($file)) {
                    return $a['file'] . ' is not on the server';
                }
                $f = (static function ($p) {
                    return require $p;
                })($file);
                if (!is_callable($f)) {
                    return $a['file'] . ' must return a function (callable(array $ctx): int)';
                }
                $r = $f(array('root' => (string) realpath($live), 'env' => self::$env));
                return is_int($r) ? $r : ($r === false ? 1 : 0);
            case 'artisan':
                if (!is_file($live . '/bootstrap/app.php') || !is_file($live . '/vendor/autoload.php')) {
                    return 'no Laravel app on the server: bootstrap/app.php and vendor/autoload.php are missing';
                }
                if (!empty($a['symlink']) && !function_exists('symlink')) {
                    return 'symlink() is disabled on this host (disable_functions); create the link once by hand';
                }
                if (!defined('LARAVEL_START')) {
                    define('LARAVEL_START', microtime(true));
                }
                require $live . '/vendor/autoload.php';
                $app = require $live . '/bootstrap/app.php';
                $kernel = $app->make('Illuminate\Contracts\Console\Kernel');
                $input = new \Symfony\Component\Console\Input\ArgvInput($_SERVER['argv']);
                $output = new class extends \Symfony\Component\Console\Output\Output {
                    protected function doWrite($message, $newline): void
                    {
                        echo $message, $newline ? "\n" : '';
                    }
                };
                $status = $kernel->handle($input, $output);
                $kernel->terminate($input, $status);
                return (int) $status;
        }
        return 'unknown action ' . $a['kind'];
    }

    // clearRequest removes the request's data before a task runs, so the
    // app does not treat the agent's request as its own.
    private static function clearRequest($env, $argv, $console)
    {
        $_GET = $_POST = $_COOKIE = $_FILES = $_REQUEST = array();
        $drop = array('REQUEST_METHOD', 'REQUEST_URI', 'QUERY_STRING', 'CONTENT_TYPE', 'CONTENT_LENGTH', 'PATH_INFO',
            'ORIG_PATH_INFO', 'PATH_TRANSLATED', 'REDIRECT_URL', 'REDIRECT_QUERY_STRING', 'REDIRECT_STATUS', 'SCRIPT_URL',
            'SCRIPT_URI', 'REMOTE_ADDR', 'REMOTE_PORT', 'PHP_AUTH_USER', 'PHP_AUTH_PW', 'AUTH_TYPE', 'REQUEST_TIME', 'REQUEST_TIME_FLOAT');
        foreach (array_keys($_SERVER) as $k) {
            if (strncmp((string) $k, 'HTTP_', 5) === 0 || in_array($k, $drop, true)) {
                unset($_SERVER[$k]);
            }
        }
        if ($console) {
            $env['APP_RUNNING_IN_CONSOLE'] = 'true';
        }
        foreach ($env as $k => $v) {
            if (!is_string($k) || !is_string($v) || !preg_match('/^[A-Z_][A-Z0-9_]*$/', $k)) {
                continue;
            }
            $_SERVER[$k] = $_ENV[$k] = $v;
            if (function_exists('putenv')) {
                @putenv($k . '=' . $v);
            }
            self::$env[$k] = $v;
        }
        $_SERVER['argv'] = $argv;
        $_SERVER['argc'] = count($argv);
    }

    // capture turns the task's output into line events and keeps the tail.
    public static function capture($chunk, $phase)
    {
        self::$buf .= $chunk;
        $out = '';
        while (($i = strcspn(self::$buf, "\r\n")) < strlen(self::$buf)) {
            $out .= self::line(substr(self::$buf, 0, $i));
            self::$buf = (string) substr(self::$buf, $i + 1);
        }
        while (strlen(self::$buf) > 4096) {
            $out .= self::line(substr(self::$buf, 0, 4096));
            self::$buf = (string) substr(self::$buf, 4096);
        }
        if (($phase & PHP_OUTPUT_HANDLER_FINAL) && self::$buf !== '') {
            $out .= self::line(self::$buf);
            self::$buf = '';
        }
        if (self::$running && !self::$finished && microtime(true) - self::$written >= 1.0) {
            self::status('running', null);
        }
        return $out;
    }

    private static function line($s)
    {
        $s = rtrim($s);
        if ($s === '') {
            return '';
        }
        self::$lines++;
        self::$tail[] = $s;
        if (count(self::$tail) > self::TAIL) {
            array_shift(self::$tail);
        }
        return self::json(array('t' => 'line', 's' => $s)) . "\n";
    }

    // shutdown reports a task that PHP stopped (a fatal error, max_execution_time).
    public static function shutdown()
    {
        if (self::$finished || !self::$running) {
            return;
        }
        $e = error_get_last();
        while (ob_get_level() > 0) {
            @ob_end_flush();
        }
        $msg = 'the task ended without a result';
        if (is_array($e)) {
            $msg = 'PHP stopped the task: ' . $e['message'] . ' in ' . basename((string) $e['file']) . ':' . $e['line'];
        }
        self::finish(255, $msg, array());
    }
}

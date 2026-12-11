<?php
// A stub of the classes the agent uses from Laravel and Symfony, for unit
// tests without a real Laravel app (the integration tests use one).
namespace Symfony\Component\Console\Output {
    abstract class Output
    {
        public function __construct($verbosity = 32, $decorated = false, $formatter = null)
        {
        }

        public function writeln($messages)
        {
            foreach ((array) $messages as $m) {
                $this->doWrite($m, true);
            }
        }

        abstract protected function doWrite(string $message, bool $newline);
    }
}

namespace Symfony\Component\Console\Input {
    class ArgvInput
    {
        private $tokens;

        public function __construct(array $argv = null)
        {
            $argv = $argv ?? $_SERVER['argv'] ?? array();
            array_shift($argv);
            $this->tokens = $argv;
        }

        public function getTokens()
        {
            return $this->tokens;
        }
    }
}

namespace Illuminate\Contracts\Console {
    interface Kernel
    {
    }
}

namespace StubApp {
    class Kernel implements \Illuminate\Contracts\Console\Kernel
    {
        public function handle($input, $output)
        {
            $args = $input->getTokens();
            $env = getenv('APP_RUNNING_IN_CONSOLE');
            $output->writeln('console=' . ($env === false ? '' : $env) . ' commit=' . ($_SERVER['HOIST_COMMIT'] ?? ''));
            $output->writeln('request=' . count($_GET) . count($_POST) . (isset($_SERVER['REQUEST_METHOD']) ? 'm' : '') . (isset($_SERVER['HTTP_X_HOIST_SIGNATURE']) ? 's' : ''));
            switch ($args[0]) {
                case 'migrate':
                    file_put_contents(dirname(__DIR__) . '/migrated.txt', implode(' ', $args));
                    $output->writeln('Migrated: 2026_12_01_000000_create_coupons_table');
                    return 0;
                case 'throw':
                    throw new \RuntimeException('no database');
            }
            $output->writeln('unknown command ' . $args[0]);
            return 3;
        }

        public function terminate($input, $status)
        {
        }
    }

    class App
    {
        public function make($abstract)
        {
            return new Kernel();
        }
    }
}

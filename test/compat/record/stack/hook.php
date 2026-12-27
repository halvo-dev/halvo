<?php
// Runs inside a panel container (php -S) for one recording. It prepares what
// no API client can: seed rows, keys, server states, the maintenance mode.
// The request is a JSON list of operations; the answer lists their results.
//
//   {"sql": "insert ...", "params": [...]}   select returns rows, insert the ID
//   {"artisan": "down", "args": {...}}       returns the output
//   {"env": "NAME", "value": "1"}            without a value: remove it
//
// A parameter {"encrypt": v}, {"encryptString": v} or {"json": v} is
// converted first.
use Illuminate\Contracts\Console\Kernel;
use Illuminate\Support\Facades\Artisan;
use Illuminate\Support\Facades\Crypt;
use Illuminate\Support\Facades\DB;

require getcwd() . '/vendor/autoload.php';
$app = require getcwd() . '/bootstrap/app.php';
$app->make(Kernel::class)->bootstrap();

header('Content-Type: application/json');
if (!hash_equals((string) getenv('HOOK_TOKEN'), $_SERVER['HTTP_X_HOOK_TOKEN'] ?? '')) {
    http_response_code(403);
    exit('{}');
}

$value = function ($p) {
    if (!is_array($p)) {
        return $p;
    }
    [$kind, $v] = [array_key_first($p), reset($p)];
    return match ($kind) {
        'encrypt' => encrypt($v),
        'encryptString' => Crypt::encryptString($v),
        'json' => json_encode($v, JSON_THROW_ON_ERROR),
    };
};

try {
    $out = [];
    foreach (json_decode(file_get_contents('php://input'), true, 32, JSON_THROW_ON_ERROR) as $op) {
        if (isset($op['artisan'])) {
            $code = Artisan::call($op['artisan'], $op['args'] ?? []);
            $out[] = ['code' => $code, 'output' => Artisan::output()];
            continue;
        }
        if (isset($op['env'])) {
            // The settings of Pelican live in its .env file.
            $file = base_path('.env');
            $lines = preg_grep('/^' . preg_quote($op['env'], '/') . '=/', file($file, FILE_IGNORE_NEW_LINES), PREG_GREP_INVERT);
            if (isset($op['value'])) {
                $lines[] = $op['env'] . '=' . $op['value'];
            }
            file_put_contents($file, implode("\n", $lines) . "\n");
            $out[] = null;
            continue;
        }
        $params = array_map($value, $op['params'] ?? []);
        if (stripos($op['sql'], 'select') === 0) {
            $out[] = DB::select($op['sql'], $params);
        } else {
            DB::statement($op['sql'], $params);
            $out[] = (int) DB::getPdo()->lastInsertId();
        }
    }
    echo json_encode($out, JSON_THROW_ON_ERROR);
} catch (Throwable $e) {
    http_response_code(500);
    echo json_encode(['error' => $e->getMessage()]);
}

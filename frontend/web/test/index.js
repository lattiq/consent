// Node 24 treats `node --test <dir>` as a file path, not a directory. This entry point makes that command
// work: it runs every *.test.mjs here with `node --test`, one process per file, so each file gets its own
// globals (the XSS tests install a DOM) and module cache.
import { spawnSync } from 'node:child_process';
import { readdirSync } from 'node:fs';
import { fileURLToPath } from 'node:url';

const here = fileURLToPath(new URL('.', import.meta.url));
const files = readdirSync(here)
  .filter(name => name.endsWith('.test.mjs'))
  .map(name => here + name);
const run = spawnSync(process.execPath, ['--test', ...files], {
  stdio: 'inherit',
  // Inside a test process the runner refuses to start a nested run.
  env: { ...process.env, NODE_TEST_CONTEXT: undefined },
});
process.exitCode = run.status ?? 1;

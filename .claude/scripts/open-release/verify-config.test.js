// Regression tests for verify-config.js config restore (#987).
// Run: node --test .claude/scripts/open-release/verify-config.test.js
const { test, afterEach } = require('node:test');
const assert = require('node:assert');
const fs = require('fs');
const os = require('os');
const path = require('path');
const { execFileSync, spawnSync } = require('child_process');

const SCRIPT = path.join(__dirname, 'verify-config.js');
const COMMITTED = '{"version":1}\n';
const MODIFIED = '{"version":2}\n';

const fixtures = [];
afterEach(() => {
    while (fixtures.length) {
        fs.rmSync(fixtures.pop(), { recursive: true, force: true });
    }
});

// A git repo with .gh-pmu.json (and optionally .gh-pmu.yml) committed,
// then .gh-pmu.json modified in the working tree.
function makeFixture({ trackYml }) {
    const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'verify-config-987-'));
    fixtures.push(dir);
    const git = (...args) => execFileSync('git', args, { cwd: dir, stdio: 'ignore' });
    git('init', '-q');
    git('config', 'user.email', 'test@example.com');
    git('config', 'user.name', 'test');
    git('config', 'core.autocrlf', 'false');
    fs.writeFileSync(path.join(dir, '.gh-pmu.json'), COMMITTED);
    const files = ['.gh-pmu.json'];
    if (trackYml) {
        fs.writeFileSync(path.join(dir, '.gh-pmu.yml'), 'version: 1\n');
        files.push('.gh-pmu.yml');
    }
    git('add', ...files);
    git('commit', '-q', '-m', 'init');
    fs.writeFileSync(path.join(dir, '.gh-pmu.json'), MODIFIED);
    return dir;
}

const readJson = (dir) => fs.readFileSync(path.join(dir, '.gh-pmu.json'), 'utf8');

function runScript(dir) {
    const r = spawnSync(process.execPath, [SCRIPT], { cwd: dir, encoding: 'utf8' });
    return { status: r.status, result: JSON.parse(r.stdout.trim()) };
}

test('restores a modified .gh-pmu.json when .gh-pmu.yml is tracked', () => {
    const dir = makeFixture({ trackYml: true });
    const { status, result } = runScript(dir);
    assert.strictEqual(readJson(dir), COMMITTED);
    assert.deepStrictEqual({ status, success: result.success }, { status: 0, success: true });
});

test('restores a modified .gh-pmu.json when .gh-pmu.yml is not tracked', () => {
    const dir = makeFixture({ trackYml: false });
    const { status, result } = runScript(dir);
    assert.strictEqual(readJson(dir), COMMITTED);
    assert.deepStrictEqual({ status, success: result.success }, { status: 0, success: true });
});

// Premise of the per-file restore: one checkout naming an unknown pathspec
// fails and restores none of the paths it names.
test('git checkout naming an untracked .gh-pmu.yml restores nothing', () => {
    const dir = makeFixture({ trackYml: false });
    const r = spawnSync('git', ['checkout', '--', '.gh-pmu.json', '.gh-pmu.yml'], {
        cwd: dir, encoding: 'utf8'
    });
    assert.notStrictEqual(r.status, 0, 'git checkout should fail on the unknown pathspec');
    assert.strictEqual(readJson(dir), MODIFIED);
});

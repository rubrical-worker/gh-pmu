// Regression tests for verify-config.js config restore (#987).
// Run: node --test .claude/scripts/open-release/verify-config.test.js
// @subject .github/workflows/ci.yml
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

// Registration (#1014): this file runs only if a gate suite and CI invoke it.
const REPO_ROOT = path.resolve(__dirname, '..', '..', '..');
const THIS_FILE = '.claude/scripts/open-release/verify-config.test.js';
const RUN_COMMAND = `node --test ${THIS_FILE}`;

// Minimal glob matcher for suite `match` patterns: `**/` spans any number of
// directories, `**` anything, `*` anything but `/`. Vendored rather than
// path.matchesGlob, which CI's Node may predate.
function globToRegex(glob) {
    let re = '';
    for (let i = 0; i < glob.length; i++) {
        const c = glob[i];
        if (c === '*' && glob[i + 1] === '*') {
            if (glob[i + 2] === '/') { re += '(?:.*/)?'; i += 2; } else { re += '.*'; i += 1; }
        } else if (c === '*') {
            re += '[^/]*';
        } else {
            re += c.replace(/[.+?^${}()|[\]\\]/g, '\\$&');
        }
    }
    return new RegExp(`^${re}$`);
}

test('a gate suite in framework-config.json matches this file and runs it with node --test', () => {
    const config = JSON.parse(fs.readFileSync(path.join(REPO_ROOT, 'framework-config.json'), 'utf8'));
    const suites = (config.testing && config.testing.suites) || [];
    const registered = suites.filter((s) =>
        s.execution === 'gate'
        && (s.match || []).some((g) => globToRegex(g).test(THIS_FILE))
        && s.full === RUN_COMMAND);
    assert.strictEqual(registered.length, 1,
        `expected one gate suite matching ${THIS_FILE} with full "${RUN_COMMAND}"; found ${registered.length}`);
});

// The `test` job's steps, each as its raw text, read without a YAML parser:
// the job runs from its `  test:` line to the next two-space-indented key.
function ciTestJobSteps() {
    const ci = fs.readFileSync(path.join(REPO_ROOT, '.github', 'workflows', 'ci.yml'), 'utf8');
    const lines = ci.split(/\r?\n/);
    const start = lines.findIndex((l) => l === '  test:');
    assert.notStrictEqual(start, -1, 'ci.yml has no top-level `test` job');
    let end = lines.findIndex((l, i) => i > start && /^ {2}[A-Za-z0-9_-]+:/.test(l));
    if (end === -1) end = lines.length;
    const job = lines.slice(start, end).join('\n');
    return { job, steps: job.split(/\n(?= {6}- )/) };
}

test('the CI test job runs this file with node --test on every matrix OS', () => {
    const { job, steps } = ciTestJobSteps();
    assert.match(job, /os: \[ubuntu-latest, macos-latest, windows-latest\]/,
        'the test job matrix should cover ubuntu, macOS and Windows');
    const step = steps.find((s) => s.split('\n').some((l) => l.trim() === `run: ${RUN_COMMAND}`));
    assert.ok(step, `no step in ci.yml's test job runs "${RUN_COMMAND}"`);
    assert.doesNotMatch(step, /^\s+if:/m, 'the step must not be limited to some OSes by an `if:`');
});

// Token permissions (#1045): read-only at workflow level; only the release
// job, which publishes the GitHub release through GoReleaser, may write.
// A `permissions:` block as { scope: value }, read from the lines indented
// `indent` spaces below the `permissions:` key at lines[at]. An inline value
// (`permissions: write-all`) is returned as { '*': value }. Comment and blank
// lines are skipped, never read as the end of a block.
const isCommentOrBlank = (line) => /^\s*(#|$)/.test(line);

function permissionsBlock(lines, at, indent) {
    const inline = lines[at].split('permissions:')[1].trim();
    if (inline) return { '*': inline };
    const block = {};
    const entry = new RegExp(`^ {${indent}}([A-Za-z-]+):\\s*(\\S+)`);
    for (let i = at + 1; i < lines.length; i++) {
        if (isCommentOrBlank(lines[i])) continue;
        const m = lines[i].match(entry);
        if (!m) break;
        block[m[1]] = m[2];
    }
    return block;
}

function ciPermissions() {
    return parsePermissions(fs.readFileSync(path.join(REPO_ROOT, '.github', 'workflows', 'ci.yml'), 'utf8'));
}

// { workflow, jobs } from a workflow's text: the workflow-level block (null
// when absent) and each job's block (null when the job declares none).
function parsePermissions(text) {
    // Trailing comments (` # ...`) are dropped first, so a commented job key
    // or permissions key reads the same as a bare one.
    const lines = text.split(/\r?\n/).map((l) => l.replace(/\s+#.*$/, ''));
    const top = lines.findIndex((l) => /^permissions:/.test(l));
    const workflow = top === -1 ? null : permissionsBlock(lines, top, 2);
    const jobsAt = lines.findIndex((l) => l === 'jobs:');
    assert.notStrictEqual(jobsAt, -1, 'ci.yml has no `jobs:` key');
    const jobs = {};
    let current = null;
    for (let i = jobsAt + 1; i < lines.length; i++) {
        if (isCommentOrBlank(lines[i])) continue;
        const job = lines[i].match(/^ {2}([A-Za-z0-9_-]+):\s*$/);
        if (job) { current = job[1]; jobs[current] = null; continue; }
        if (/^\S/.test(lines[i])) break;
        if (current && /^ {4}permissions:/.test(lines[i])) jobs[current] = permissionsBlock(lines, i, 6);
    }
    return { workflow, jobs };
}

test('ci.yml grants the workflow token contents: read and nothing else', () => {
    assert.deepStrictEqual(ciPermissions().workflow, { contents: 'read' });
});

test('only the release job grants write access, and it grants contents: write', () => {
    const { jobs } = ciPermissions();
    const writers = Object.keys(jobs).filter((name) =>
        jobs[name] && Object.values(jobs[name]).some((v) => /write/.test(v)));
    assert.deepStrictEqual(writers, ['release']);
    assert.strictEqual(jobs.release.contents, 'write');
});

test('a comment or blank line inside a permissions block does not hide a later write grant', () => {
    const { workflow, jobs } = parsePermissions([
        '# top-level comment',
        'permissions:',
        '  # read-only by default',
        '',
        '  contents: read',
        'jobs:',
        '# a column-0 comment inside jobs',
        '  lint:',
        '    permissions:',
        '      # needed for annotations',
        '',
        '      contents: write',
        '    runs-on: ubuntu-latest',
        '  build:',
        '    runs-on: ubuntu-latest',
    ].join('\n'));
    assert.deepStrictEqual({ workflow, jobs }, {
        workflow: { contents: 'read' },
        jobs: { lint: { contents: 'write' }, build: null },
    });
});

test('a trailing comment on a job key or permissions key does not misattribute a grant', () => {
    const { jobs } = parsePermissions([
        'jobs:',
        '  release:',
        '    permissions:',
        '      contents: write',
        '  deploy: # publishes docs',
        '    permissions: # needed to push the docs branch',
        '      contents: write # push',
    ].join('\n'));
    assert.deepStrictEqual(jobs, {
        release: { contents: 'write' },
        deploy: { contents: 'write' },
    });
});

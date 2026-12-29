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
    // macOS is out of the matrix for now: GitHub cannot provide macOS runners.
    assert.match(job, /os: \[ubuntu-latest, windows-latest\]/,
        'the test job matrix should cover ubuntu and Windows');
    const step = steps.find((s) => s.split('\n').some((l) => l.trim() === `run: ${RUN_COMMAND}`));
    assert.ok(step, `no step in ci.yml's test job runs "${RUN_COMMAND}"`);
    assert.doesNotMatch(step, /^\s+if:/m, 'the step must not be limited to some OSes by an `if:`');
});

// Token permissions (#1045): read-only at workflow level; only the release
// job, which publishes the GitHub release through GoReleaser, may write.
// A `permissions:` block as { scope: value }, read from the lines below the
// `permissions:` key at lines[at], at the indent of the first of them (any
// indent deeper than the key's, as YAML allows). An inline value
// (`permissions: write-all`) is returned as { '*': value }. Comment and blank
// lines are skipped, never read as the end of a block. Keys and values may be
// single- or double-quoted (#1069).
const isCommentOrBlank = (line) => /^\s*(#|$)/.test(line);
const indentOf = (line) => line.match(/^ */)[0].length;
const unquote = (s) => s.replace(/^(["'])(.*)\1$/, '$2');
// `<indent><key>:<rest>` with the key bare or quoted; `key` is unquoted.
const keyLine = (line) => {
    const m = line.match(/^( *)("[^"]*"|'[^']*'|<<|[A-Za-z0-9_-]+):(?:\s+(.*))?$/);
    return m && { indent: m[1].length, key: unquote(m[2]), rest: (m[3] || '').trim() };
};
// A node's anchor (`&a`) or tag (`!t`, `!!t`) names it without changing it,
// so it is dropped before the value is read (#1069).
const stripProps = (s) => s.replace(/^(?:[&!]\S*\s*)+/, '').trim();
// What this reader cannot see through fails the check rather than hiding a
// grant: an alias (`*a`), a merge key (`<<`), a flow mapping spanning lines.
const unsupported = (what, line) => assert.fail(
    `ci.yml: ${what} is not supported by this check (at "${line.trim()}"); write the permissions as a plain block`);
const isAlias = (v) => v.startsWith('*');
// A block scalar (`|`, `>`) carries its value on the lines below.
const isBlockScalar = (v) => /^[|>]/.test(v);

// The top-level { key: value } pairs of a one-line flow mapping `{ ... }`;
// nested braces, brackets and quoted text are kept whole within a value.
function flowPairs(text, line) {
    let depth = 0, quote = null, start = 1, end = -1;
    const parts = [];
    for (let i = 0; i < text.length; i++) {
        const c = text[i];
        if (quote) { if (c === quote) quote = null; continue; }
        if (c === '"' || c === "'") quote = c;
        else if (c === '{' || c === '[') depth++;
        else if (c === '}' || c === ']') { if (--depth === 0) { end = i; break; } }
        else if (c === ',' && depth === 1) { parts.push(text.slice(start, i)); start = i + 1; }
    }
    if (end === -1) unsupported('a flow mapping spanning several lines', line);
    parts.push(text.slice(start, end));
    const pairs = {};
    for (const part of parts) {
        const m = part.trim().match(/^("[^"]*"|'[^']*'|[^:\s]+)\s*:\s*(.*)$/);
        if (!m) continue;
        const key = unquote(m[1]);
        if (key === '<<') unsupported('a merge key', line);
        pairs[key] = m[2].trim();
    }
    return pairs;
}

// One scope's value: anchors and tags dropped, quotes removed; an alias fails.
function scopeValue(raw, line) {
    const v = stripProps(raw);
    if (isAlias(v)) unsupported('an alias', line);
    if (isBlockScalar(v)) unsupported('a block scalar', line);
    return unquote(v);
}

// A `permissions:` value written on its key's line: a flow mapping of scopes,
// or a single value (`write-all`) returned as { '*': value }.
function inlinePermissions(raw, line) {
    const v = stripProps(raw);
    if (isAlias(v)) unsupported('an alias', line);
    if (isBlockScalar(v)) unsupported('a block scalar', line);
    if (!v.startsWith('{')) return { '*': unquote(v) };
    const block = {};
    for (const [scope, value] of Object.entries(flowPairs(v, line))) block[scope] = scopeValue(value, line);
    return block;
}
// The index of the first line after `at` that is neither comment nor blank.
const nextContent = (lines, at) => {
    let i = at + 1;
    while (i < lines.length && isCommentOrBlank(lines[i])) i++;
    return i;
};

function permissionsBlock(lines, at) {
    const head = keyLine(lines[at]);
    if (stripProps(head.rest)) return inlinePermissions(head.rest, lines[at]);
    const block = {};
    const first = nextContent(lines, at);
    if (first >= lines.length || indentOf(lines[first]) <= head.indent) return block;
    const indent = indentOf(lines[first]);
    // The block ends at the first line indented less than its entries. Every
    // line at or below the entries' indent must be one `scope: value` entry:
    // a value continued or written on the next line fails the check (#1069).
    for (let i = first; i < lines.length; i++) {
        if (isCommentOrBlank(lines[i])) continue;
        if (indentOf(lines[i]) < indent) break;
        const m = keyLine(lines[i]);
        if (!m || m.indent !== indent) unsupported('a value continued on the next line', lines[i]);
        if (m.key === '<<') unsupported('a merge key', lines[i]);
        if (!stripProps(m.rest)) unsupported('a value written on the next line', lines[i]);
        block[m.key] = scopeValue(m.rest, lines[i]);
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
    // Job keys, and the keys of each job's body, are found at the indent of
    // the first line below them rather than a fixed 2 / 4 spaces (#1069).
    const lines = text.split(/\r?\n/).map((l) => l.replace(/\s+#.*$/, ''));
    const topLevel = (key) => lines.findIndex((l) => {
        const k = keyLine(l);
        return k && k.indent === 0 && k.key === key;
    });
    const top = topLevel('permissions');
    const workflow = top === -1 ? null : permissionsBlock(lines, top);
    const jobsAt = topLevel('jobs');
    assert.notStrictEqual(jobsAt, -1, 'ci.yml has no `jobs:` key');
    const jobs = {};
    let jobIndent = null;
    let current = null;
    let bodyIndent = null;
    for (let i = jobsAt + 1; i < lines.length; i++) {
        if (isCommentOrBlank(lines[i])) continue;
        const indent = indentOf(lines[i]);
        if (indent === 0) break;
        if (jobIndent === null) jobIndent = indent;
        const k = keyLine(lines[i]);
        if (indent === jobIndent) {
            current = null;
            bodyIndent = null;
            if (!k) continue;
            const rest = stripProps(k.rest);
            if (isAlias(rest)) unsupported('an alias', lines[i]);
            if (rest.startsWith('{')) {
                // A one-line flow-mapping job is judged by its permissions
                // value alone, not by the text of its other values.
                const pairs = flowPairs(rest, lines[i]);
                jobs[k.key] = 'permissions' in pairs ? inlinePermissions(pairs.permissions, lines[i]) : null;
                continue;
            }
            if (rest) unsupported('a job that is not a mapping', lines[i]);
            jobs[k.key] = null;
            current = k.key;
            continue;
        }
        if (!current || indent < jobIndent) continue;
        if (bodyIndent === null) bodyIndent = indent;
        if (indent !== bodyIndent || !k) continue;
        if (k.key === '<<') unsupported('a merge key', lines[i]);
        if (k.key === 'permissions') jobs[current] = permissionsBlock(lines, i);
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

// #1069 review: an anchor or tag names a node without changing it, so a job or
// permissions key carrying one must still have its write grant read.
test('an anchor or tag on a job, permissions or scope key does not hide a write grant', () => {
    const { workflow, jobs } = parsePermissions([
        'permissions: &ro',
        '  contents: read',
        'jobs:',
        '  deploy: &d',
        '    permissions: !!map',
        '      contents: !!str write',
        '  pages:',
        '    permissions: &w write-all',
    ].join('\n'));
    assert.deepStrictEqual({ workflow, jobs }, {
        workflow: { contents: 'read' },
        jobs: { deploy: { contents: 'write' }, pages: { '*': 'write-all' } },
    });
});

// What the reader cannot see through fails the check, never passes it: an
// alias, a merge key, or a flow mapping spanning lines could each carry a grant.
test('an alias, a merge key or a multi-line flow mapping fails the check rather than hiding a grant', () => {
    const cases = {
        'alias as a permissions value': ['jobs:', '  deploy:', '    permissions: *w'],
        'alias as a scope value': ['jobs:', '  deploy:', '    permissions:', '      contents: *w'],
        'alias as a job': ['jobs:', '  deploy: *d'],
        'merge key in a job body': ['jobs:', '  deploy:', '    <<: *defaults'],
        'multi-line flow mapping': ['jobs:', '  deploy: {', '    runs-on: x,', '    permissions: write-all', '  }'],
        'folded scalar as a scope value': ['jobs:', '  deploy:', '    permissions:', '      contents: >-', '        write', '      pages: write'],
        'scope value on the next line': ['jobs:', '  deploy:', '    permissions:', '      actions:', '        write', '      pages: write'],
        'literal scalar as a permissions value': ['jobs:', '  deploy:', '    permissions: |', '      write-all'],
        'permissions value on the next line': ['jobs:', '  deploy:', '    permissions:', '      write-all'],
    };
    for (const [name, lines] of Object.entries(cases)) {
        assert.throws(() => parsePermissions(lines.join('\n')), /not supported by this check/, name);
    }
});

test('a one-line flow-mapping job is judged by its permissions value alone', () => {
    const { jobs } = parsePermissions([
        'jobs:',
        '  docs: { name: overwrite-docs, permissions: read-all }',
        '  deploy: { runs-on: ubuntu-latest, permissions: { contents: write, pages: "read" } }',
    ].join('\n'));
    assert.deepStrictEqual(jobs, {
        docs: { '*': 'read-all' },
        deploy: { contents: 'write', pages: 'read' },
    });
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

// #1069: GitHub Actions accepts any consistent indent and quoted keys, so a
// job written that way must not have its write grant silently skipped.
test('a write grant is read whatever the indent of the jobs, job body and permissions entries', () => {
    const { workflow, jobs } = parsePermissions([
        'permissions:',
        '    contents: read',
        'jobs:',
        '    release:',
        '        permissions:',
        '            contents: write',
        '    deploy:',
        '      runs-on: ubuntu-latest',
        '      permissions:',
        '         pages: write',
    ].join('\n'));
    assert.deepStrictEqual({ workflow, jobs }, {
        workflow: { contents: 'read' },
        jobs: { release: { contents: 'write' }, deploy: { pages: 'write' } },
    });
});

test('a quoted job key, permissions key or scope key does not hide a write grant', () => {
    const { workflow, jobs } = parsePermissions([
        '"permissions":',
        '  \'contents\': read',
        'jobs:',
        '  "deploy":',
        '    "permissions":',
        '      "contents": "write"',
        '  lint:',
        '    \'permissions\': write-all',
    ].join('\n'));
    assert.deepStrictEqual({ workflow, jobs }, {
        workflow: { contents: 'read' },
        jobs: { deploy: { contents: 'write' }, lint: { '*': 'write-all' } },
    });
});

test('a job written as a flow mapping keeps its inline permissions value', () => {
    const { jobs } = parsePermissions([
        'jobs:',
        '  deploy: { runs-on: ubuntu-latest, permissions: write-all }',
        '  lint: { runs-on: ubuntu-latest }',
    ].join('\n'));
    assert.deepStrictEqual(jobs, {
        deploy: { '*': 'write-all' },
        lint: null,
    });
});

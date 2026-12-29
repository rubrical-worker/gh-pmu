/**
 * Tests for analyze-e2e-impact.js command-to-E2E-test mapping (#986).
 *
 * Run via: node --test .claude/scripts/e2e/analyze-e2e-impact.test.js
 */

const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');
const os = require('node:os');
const { spawnSync } = require('node:child_process');

// Requiring the analyzer must not run git: main() runs only as the entry point.
const { E2E_COVERAGE_MAP, SHARED_CMD_SOURCES, selectImpactedTests, findNewCommandsWithoutTests, generateRecommendation } = require('./analyze-e2e-impact');

const REPO_ROOT = path.resolve(__dirname, '..', '..', '..');
const E2E_DIR = path.join(REPO_ROOT, 'test', 'e2e');

// Shared harness files in test/e2e/: they test no command of their own.
const INFRASTRUCTURE_TESTS = ['e2e_test.go', 'helpers_test.go', 'fixture_test.go', 'cleanup_test.go', 'fixture_literals_test.go'];

const mappedTestFiles = () => new Set(Object.values(E2E_COVERAGE_MAP).flat());

test('a changed cmd/board.go selects test/e2e/board_test.go (#986)', () => {
    const { impactedTests } = selectImpactedTests(['cmd/board.go']);
    assert.ok(impactedTests.includes('test/e2e/board_test.go'),
        `cmd/board.go selected ${JSON.stringify(impactedTests)}`);
});

test('a changed cmd/<name>_<part>.go selects the command\'s E2E tests (#986)', () => {
    const { impactedTests, changedCommands } = selectImpactedTests(['cmd/init_atomic.go']);
    assert.ok(impactedTests.includes('test/e2e/init_test.go'), JSON.stringify(impactedTests));
    assert.deepStrictEqual(changedCommands, ['init']);
});

test('a file whose name only starts with a command name is not that command (#986)', () => {
    // fieldnames.go is not field.go or field_*.go
    const { changedCommands } = selectImpactedTests(['cmd/fieldnames.go']);
    assert.ok(!changedCommands.includes('field'), JSON.stringify(changedCommands));
});

test('a changed shared cmd source selects every mapped E2E test file and is not a command without coverage (#1015)', () => {
    const { impactedTests, changedCommands } = selectImpactedTests(['cmd/root.go']);
    assert.deepStrictEqual([...impactedTests].sort(), [...mappedTestFiles()].sort());
    assert.deepStrictEqual(changedCommands, []);
    assert.deepStrictEqual(findNewCommandsWithoutTests(['cmd/root.go', 'cmd/validation.go', 'cmd/assignee.go']), []);
});

test('a changed shared cmd source is reported as a shared source, and the recommendation names it (#1015)', () => {
    const { impactedTests, changedCommands, changedSharedSources } = selectImpactedTests(['cmd/root.go', 'cmd/root.go']);
    assert.deepStrictEqual(changedSharedSources, ['root']);
    const recommendation = generateRecommendation(impactedTests.length, 0, changedCommands, changedSharedSources);
    assert.match(recommendation, /shared cmd source\(s\): root/);
    assert.doesNotMatch(recommendation, /Changed commands: \./);
});

test('a changed command source with no E2E coverage is still reported (#1015)', () => {
    assert.deepStrictEqual(findNewCommandsWithoutTests(['cmd/filter.go', 'cmd/root.go']), ['filter']);
});

// The shared set is derived from disk the way the coverage map is: a cmd/
// source is a command's when its stem, or its <stem>_ prefix, names a command
// root.go registers with AddCommand(new<Name>Command()); every other is shared.
function deriveSharedCmdSources(cmdDir) {
    const root = fs.readFileSync(path.join(cmdDir, 'root.go'), 'utf8');
    const commands = [...root.matchAll(/\.AddCommand\(new(\w+)Command\(\)\)/g)].map(m => m[1].toLowerCase());
    return fs.readdirSync(cmdDir)
        .filter(f => f.endsWith('.go') && !f.endsWith('_test.go'))
        .map(f => f.slice(0, -3))
        .filter(stem => !commands.some(c => stem === c || stem.startsWith(c + '_')))
        .sort();
}

test('SHARED_CMD_SOURCES matches the cmd/ sources root.go registers no command for (#1015)', () => {
    assert.deepStrictEqual([...SHARED_CMD_SOURCES].sort(), deriveSharedCmdSources(path.join(REPO_ROOT, 'cmd')));
});

test('the coverage map names only E2E test files that exist (#986)', () => {
    const missing = [...mappedTestFiles()].filter(f => !fs.existsSync(path.join(REPO_ROOT, f)));
    assert.deepStrictEqual(missing, [], 'mapped test files not found under the repository');
});

test('every command E2E test file in test/e2e/ is mapped (#986)', () => {
    const mapped = mappedTestFiles();
    const unmapped = fs.readdirSync(E2E_DIR)
        .filter(f => f.endsWith('_test.go') && !INFRASTRUCTURE_TESTS.includes(f))
        .map(f => `test/e2e/${f}`)
        .filter(f => !mapped.has(f));
    assert.deepStrictEqual(unmapped, [], 'E2E test files no command maps to');
});

// #986 fix cycle: the map is compared with the mapping derived from the
// runPMU calls in test/e2e/, so it cannot drift from what the tests run.

/**
 * The gh-pmu commands a stretch of Go source runs directly: the first literal
 * argument of runPMU(t, dir, "<cmd>", ...), of a waitForProjectSync args
 * slice ([]string{"<cmd>", ...}), and of an args := []string{"<cmd>"} slice
 * passed on as runPMU(t, dir, args...).
 */
function directCommands(source) {
    const found = new Set();
    for (const m of source.matchAll(/runPMU\(\s*t\s*,\s*[\w.]+\s*,\s*"([a-z][\w-]*)"/g)) found.add(m[1]);
    for (const m of source.matchAll(/waitForProjectSync\([^)]*?\[\]string\{\s*"([a-z][\w-]*)"/gs)) found.add(m[1]);
    if (/runPMU\(\s*t\s*,\s*[\w.]+\s*,\s*args\.\.\.\)/.test(source)) {
        for (const m of source.matchAll(/args\s*:?=\s*\[\]string\{\s*"([a-z][\w-]*)"/g)) found.add(m[1]);
    }
    return found;
}

/** Each top-level Go function in source: { name, body }. */
function goFunctions(source) {
    return source.split(/^(?=func )/m)
        .map(chunk => ({ name: (chunk.match(/^func\s+(?:\([^)]*\)\s*)?(\w+)\s*\(/) || [])[1], body: chunk }))
        .filter(f => f.name);
}

/**
 * command -> sorted E2E test files that run it, from every command test file
 * in e2eDir: the commands it runs directly, plus those run by any helper it
 * calls (followed through helpers that call helpers).
 */
function deriveCommandMap(e2eDir) {
    const files = fs.readdirSync(e2eDir).filter(f => f.endsWith('_test.go'));
    const sources = Object.fromEntries(files.map(f => [f, fs.readFileSync(path.join(e2eDir, f), 'utf8')]));

    const helpers = {};
    for (const source of Object.values(sources)) {
        for (const fn of goFunctions(source)) helpers[fn.name] = fn.body;
    }
    const memo = {};
    const helperCommands = (name, seen = new Set()) => {
        if (memo[name]) return memo[name];
        if (seen.has(name)) return new Set();
        seen.add(name);
        const body = helpers[name];
        const cmds = directCommands(body);
        for (const other of Object.keys(helpers)) {
            if (other !== name && new RegExp(`\\b${other}\\(`).test(body)) {
                helperCommands(other, seen).forEach(c => cmds.add(c));
            }
        }
        return (memo[name] = cmds);
    };

    const map = {};
    for (const file of files.filter(f => !INFRASTRUCTURE_TESTS.includes(f))) {
        const cmds = new Set();
        for (const fn of goFunctions(sources[file])) helperCommands(fn.name).forEach(c => cmds.add(c));
        for (const cmd of cmds) (map[cmd] = map[cmd] || []).push(`test/e2e/${file}`);
    }
    for (const cmd of Object.keys(map)) map[cmd].sort();
    return map;
}

const sortedMap = (map) => Object.fromEntries(Object.keys(map).sort().map(k => [k, [...map[k]].sort()]));

test('the coverage map matches the commands each E2E test file runs through runPMU, helpers included (#986)', () => {
    assert.deepStrictEqual(sortedMap(E2E_COVERAGE_MAP), sortedMap(deriveCommandMap(E2E_DIR)));
});

test('deriveCommandMap follows waitForProjectSync slices and cross-file helpers (#986)', () => {
    const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'e2e-map-'));
    try {
        fs.writeFileSync(path.join(dir, 'helpers_test.go'), [
            'func makeIssue(t *testing.T, cfg *TestConfig) int {',
            '\tresult := runPMU(t, cfg.Dir, "create", "--title", "x")',
            '\treturn 1',
            '}',
            '',
        ].join('\n'));
        fs.writeFileSync(path.join(dir, 'thing_test.go'), [
            'func TestThing(t *testing.T) {',
            '\tmakeIssue(t, cfg)',
            '\tresult := waitForProjectSync(t, cfg, 5,',
            '\t\t[]string{"list", "--branch", "current"},',
            '\t\t"x")',
            '}',
            '',
        ].join('\n'));
        assert.deepStrictEqual(sortedMap(deriveCommandMap(dir)), {
            create: ['test/e2e/thing_test.go'],
            list: ['test/e2e/thing_test.go'],
        });
    } finally {
        fs.rmSync(dir, { recursive: true, force: true });
    }
});

// The node-test-e2e-scripts suite in framework-config.json runs this file and
// run-e2e-gate.test.js. Its command passes node --test a quoted glob, which
// node itself expands; the suite's note states the Node version that needs.
const SUITE_ID = 'node-test-e2e-scripts';
const SELFTEST_GUARD = 'E2E_SCRIPTS_SUITE_SELFTEST';
const e2eScriptsSuite = () => JSON.parse(fs.readFileSync(path.join(REPO_ROOT, 'framework-config.json'), 'utf8'))
    .testing.suites.find(s => s.id === SUITE_ID);

test('the node-test-e2e-scripts command, run as declared, discovers and passes both E2E script test files (#986)', (t) => {
    if (process.env[SELFTEST_GUARD]) {
        t.skip('running inside the suite self-test; not recursing');
        return;
    }
    const suite = e2eScriptsSuite();
    assert.ok(suite, `${SUITE_ID} is not declared in framework-config.json`);
    const required = /requires Node (\d+)\+/.exec(suite.note || '');
    assert.ok(required, `${SUITE_ID} note states no "requires Node N+"`);
    const major = Number(process.versions.node.split('.')[0]);
    assert.ok(major >= Number(required[1]), `Node ${process.versions.node} is below the stated Node ${required[1]}+`);

    const env = { ...process.env, [SELFTEST_GUARD]: '1' };
    delete env.NODE_TEST_CONTEXT; // a top-level run, not a child of this runner
    const run = spawnSync(suite.full, { shell: true, cwd: REPO_ROOT, env, encoding: 'utf8' });
    const out = `${run.stdout}${run.stderr}`;
    assert.strictEqual(run.status, 0, out);
    assert.match(out, /a changed cmd\/board\.go selects test\/e2e\/board_test\.go/, 'analyze-e2e-impact.test.js was not run');
    assert.match(out, /never go tool cover -merge/, 'run-e2e-gate.test.js was not run');
});

test('the node-test-e2e-scripts suite matches the test/e2e/ Go files the map drift check reads (#986)', () => {
    const { match } = e2eScriptsSuite();
    assert.ok(match.includes('test/e2e/*_test.go'), JSON.stringify(match));
    assert.ok(match.includes('.claude/scripts/e2e/**/*.js'), JSON.stringify(match));
});

test('findNewCommandsWithoutTests names changed cmd sources no mapped command covers (#986)', () => {
    assert.deepStrictEqual(
        findNewCommandsWithoutTests(['cmd/accept.go', 'cmd/board.go', 'cmd/accept_test.go', 'cmd/init_atomic.go', 'README.md', 'cmd/accept.go']),
        ['accept']);
});


// Regression tests for coverage.js (#904, #1017): both coverage thresholds —
// the release gate and ci.yml's per-push floor — are defined in coverage.js
// and nowhere else, coverage.js applies the release one, and coverage below it
// fails the gate. Run: node --test .claude/scripts/prepare-release/coverage.test.js
// @subject .claude/scripts/prepare-release/coverage.js
// @subject .claude/commands/prepare-release.md
// @subject framework-config.json
// @subject .github/workflows/ci.yml

const { test } = require('node:test');
const assert = require('node:assert');
const fs = require('fs');
const os = require('os');
const path = require('path');
const { spawnSync } = require('child_process');

const SCRIPT = path.join(__dirname, 'coverage.js');
const SPEC = path.join(__dirname, '..', '..', 'commands', 'prepare-release.md');
const REPO_ROOT = path.join(__dirname, '..', '..', '..');
const THIS_FILE = '.claude/scripts/prepare-release/coverage.test.js';
const RUN_COMMAND = `node --test ${THIS_FILE}`;

const coverage = require('./coverage.js');

// A Go coverage profile with `covered` of 1000 statements hit.
function profile(covered) {
    const lines = ['mode: set'];
    lines.push(`example.com/pkg/a.go:1.1,2.2 ${covered} 1`);
    lines.push(`example.com/pkg/a.go:3.1,4.2 ${1000 - covered} 0`);
    return lines.join('\n') + '\n';
}

test('coverage.js defines each threshold exactly once, as the exported COVERAGE_THRESHOLD and CI_COVERAGE_THRESHOLD', () => {
    const source = fs.readFileSync(SCRIPT, 'utf8');
    // Every numeric literal assigned to, or defaulted into, a name containing
    // "threshold" (const x = 70, threshold: 70, threshold = 70).
    const definitions = source.match(/\w*threshold\w*\s*[:=]\s*\d+(?:\.\d+)?/gi) || [];
    assert.deepStrictEqual(definitions, [
        `COVERAGE_THRESHOLD = ${coverage.COVERAGE_THRESHOLD}`,
        `CI_COVERAGE_THRESHOLD = ${coverage.CI_COVERAGE_THRESHOLD}`
    ], `expected the two numeric threshold definitions in coverage.js; found ${JSON.stringify(definitions)}`);
});

// A name containing "threshold" given a number: `X_THRESHOLD = 70`,
// `THRESHOLD=15`, `threshold: 80`. Kept to ERE so git grep runs it as is.
const THRESHOLD_DEFINITION = '[A-Za-z0-9_]*threshold[A-Za-z0-9_]*[[:space:]]*[:=][[:space:]]*[0-9]';
const SCANNED = ['*.js', '*.json', '*.md', '*.yml', '*.yaml'];
// Threshold definitions in tracked files that are not about coverage. A new
// unrelated threshold elsewhere fails the scan below; add it here with a reason.
const NOT_COVERAGE = [
    { file: 'PRD/Implemented/PRD-Microsprint-Workflows.md', name: 'stale_threshold_hours', why: 'Microsprint staleness, in hours.' },
    { file: 'Proposal/ParkingLot/PROPOSAL-MCP-Server.md', name: 'preflight_threshold', why: 'MCP preflight failure count.' }
];
const CI = '.github/workflows/ci.yml';
const CI_STEP = 'Check coverage threshold';

function gitGrep(extraArgs) {
    const run = spawnSync('git', ['grep', ...extraArgs, '-I', '-n', '-i', '-E', THRESHOLD_DEFINITION, '--', ...SCANNED],
        { cwd: REPO_ROOT, encoding: 'utf8', timeout: 30000 });
    // git grep exits 1 when nothing matches; anything else is a failure.
    assert.ok(run.status === 0 || run.status === 1, `git grep failed (${run.status}): ${run.stderr}`);
    // A CRLF working-tree file leaves a \r on its matched line.
    return run.stdout.split('\n').filter(Boolean).map((l) => {
        const m = /^([^:]+):(\d+):([^\r]*)/.exec(l);
        return { file: m[1], line: Number(m[2]), text: m[3] };
    });
}

// The line range of ci.yml's "Check coverage threshold" step, 1-based.
function ciStepRange() {
    const lines = fs.readFileSync(path.join(REPO_ROOT, CI), 'utf8').split(/\r?\n/);
    const start = lines.findIndex((l) => new RegExp(`^\\s*- name:\\s*${CI_STEP}\\s*$`).test(l));
    assert.ok(start >= 0, `${CI} has no "${CI_STEP}" step`);
    let end = lines.findIndex((l, i) => i > start && /^\s*- (name|uses):/.test(l));
    if (end < 0) end = lines.length;
    return { first: start + 1, last: end };
}

const COVERAGE_JS = '.claude/scripts/prepare-release/coverage.js';

test('the only numeric coverage-threshold definitions are coverage.js COVERAGE_THRESHOLD and CI_COVERAGE_THRESHOLD', () => {
    // Working-tree files, then tracked files a sparse checkout left off disk
    // (read from the index), so the scan covers every tracked file.
    const onDisk = gitGrep([]);
    const offDisk = gitGrep(['--cached']).filter((h) => !fs.existsSync(path.join(REPO_ROOT, h.file)));
    const hits = [...onDisk, ...offDisk]
        .filter((h) => h.file !== THIS_FILE)
        .filter((h) => !NOT_COVERAGE.some((n) => n.file === h.file && h.text.includes(n.name)));

    const isDefinition = (name) => (h) => h.file === COVERAGE_JS
        && new RegExp(`(?:^|[^A-Za-z0-9_])${name}\\s*=\\s*\\d`).test(h.text);
    const isRelease = isDefinition('COVERAGE_THRESHOLD');
    const isCiFloor = isDefinition('CI_COVERAGE_THRESHOLD');
    const describe = (h) => `${h.file}:${h.line}: ${h.text.trim()}`;

    assert.strictEqual(hits.filter(isRelease).length, 1,
        `expected one release-gate COVERAGE_THRESHOLD definition in ${COVERAGE_JS}; found:\n${hits.map(describe).join('\n')}`);
    assert.strictEqual(hits.filter(isCiFloor).length, 1,
        `expected one per-push CI_COVERAGE_THRESHOLD definition in ${COVERAGE_JS}; found:\n${hits.map(describe).join('\n')}`);
    const stray = hits.filter((h) => !isRelease(h) && !isCiFloor(h));
    assert.deepStrictEqual(stray.map(describe), [],
        `coverage thresholds are defined only in ${COVERAGE_JS} (COVERAGE_THRESHOLD, the release gate; CI_COVERAGE_THRESHOLD, the per-push floor); found a numeric threshold elsewhere`);
});

test('ci.yml\'s "Check coverage threshold" step reads its threshold from coverage.js CI_COVERAGE_THRESHOLD', () => {
    const lines = fs.readFileSync(path.join(REPO_ROOT, CI), 'utf8').split(/\r?\n/);
    const step = ciStepRange();
    const body = lines.slice(step.first, step.last);
    const reads = body.filter((l) => /\bTHRESHOLD=\$\(\s*node\b/.test(l)
        && l.includes(`require('./${COVERAGE_JS}')`)
        && /\.CI_COVERAGE_THRESHOLD\b/.test(l));
    assert.strictEqual(reads.length, 1,
        `expected ${CI}'s "${CI_STEP}" step to set THRESHOLD from node reading ${COVERAGE_JS} CI_COVERAGE_THRESHOLD; step body:\n${body.join('\n')}`);
});

test('evaluateCoverage passes at the threshold and fails just below it', () => {
    const t = coverage.COVERAGE_THRESHOLD;
    const at = coverage.evaluateCoverage(profile(t * 10));
    assert.strictEqual(at.threshold, t);
    assert.strictEqual(at.passed, true, `coverage ${at.coverage}% at threshold ${t}% should pass`);
    const below = coverage.evaluateCoverage(profile(t * 10 - 1));
    assert.strictEqual(below.passed, false, `coverage ${below.coverage}% below threshold ${t}% should fail`);
});

test('the coverage gate exits 1 with success false when coverage is below the threshold', () => {
    const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'coverage-test-'));
    try {
        fs.writeFileSync(path.join(dir, 'coverage.out'), profile(coverage.COVERAGE_THRESHOLD * 10 - 1));
        const run = spawnSync(process.execPath, [SCRIPT], { cwd: dir, encoding: 'utf8', timeout: 30000 });
        assert.strictEqual(run.status, 1, `expected exit 1, got ${run.status}: ${run.stdout}${run.stderr}`);
        const out = JSON.parse(run.stdout.trim());
        assert.strictEqual(out.success, false);
        assert.strictEqual(out.data.threshold, coverage.COVERAGE_THRESHOLD);
        assert.strictEqual(out.data.passed, false);
    } finally {
        fs.rmSync(dir, { recursive: true, force: true });
    }
});

test('the coverage gate exits 0 with success true when coverage meets the threshold', () => {
    const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'coverage-test-'));
    try {
        fs.writeFileSync(path.join(dir, 'coverage.out'), profile(coverage.COVERAGE_THRESHOLD * 10));
        const run = spawnSync(process.execPath, [SCRIPT], { cwd: dir, encoding: 'utf8', timeout: 30000 });
        assert.strictEqual(run.status, 0, `expected exit 0, got ${run.status}: ${run.stdout}${run.stderr}`);
        const out = JSON.parse(run.stdout.trim());
        assert.strictEqual(out.success, true);
        assert.strictEqual(out.data.threshold, coverage.COVERAGE_THRESHOLD);
    } finally {
        fs.rmSync(dir, { recursive: true, force: true });
    }
});

test('prepare-release.md states no second coverage threshold', () => {
    const spec = fs.readFileSync(SPEC, 'utf8');
    assert.doesNotMatch(spec, /^\s*threshold:\s*\d+/m,
        'prepare-release.md documents a threshold: setting that coverage.js never reads');
    assert.doesNotMatch(spec, /^release:\s*$/m,
        'prepare-release.md documents a .gh-pmu.json release: block removed from the schema (#902)');
});

// A framework-config.json match glob as a RegExp: `**/` spans directories,
// `*` stays within one segment.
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

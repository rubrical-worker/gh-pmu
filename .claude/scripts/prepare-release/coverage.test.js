// Regression tests for coverage.js (#904): the coverage threshold is defined
// in exactly one place, coverage.js applies it, and coverage below it fails
// the gate. Run: node --test .claude/scripts/prepare-release/coverage.test.js
// @subject .claude/scripts/prepare-release/coverage.js
// @subject .claude/commands/prepare-release.md
// @subject framework-config.json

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

test('coverage.js defines its threshold exactly once, as the exported COVERAGE_THRESHOLD', () => {
    const source = fs.readFileSync(SCRIPT, 'utf8');
    // Every numeric literal assigned to, or defaulted into, a name containing
    // "threshold" (const x = 70, threshold: 70, threshold = 70).
    const definitions = source.match(/\w*threshold\w*\s*[:=]\s*\d+(?:\.\d+)?/gi) || [];
    assert.deepStrictEqual(definitions, [`COVERAGE_THRESHOLD = ${coverage.COVERAGE_THRESHOLD}`],
        `expected one numeric threshold definition in coverage.js; found ${JSON.stringify(definitions)}`);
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

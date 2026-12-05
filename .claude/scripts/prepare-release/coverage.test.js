// Regression tests for coverage.js (#904): the coverage threshold is defined
// in exactly one place, coverage.js applies it, and coverage below it fails
// the gate. Run: node --test .claude/scripts/prepare-release/coverage.test.js

const { test } = require('node:test');
const assert = require('node:assert');
const fs = require('fs');
const os = require('os');
const path = require('path');
const { spawnSync } = require('child_process');

const SCRIPT = path.join(__dirname, 'coverage.js');
const SPEC = path.join(__dirname, '..', '..', 'commands', 'prepare-release.md');

const coverage = require('./coverage.js');

// A Go coverage profile with `covered` of 1000 statements hit.
function profile(covered) {
    const lines = ['mode: set'];
    lines.push(`example.com/pkg/a.go:1.1,2.2 ${covered} 1`);
    lines.push(`example.com/pkg/a.go:3.1,4.2 ${1000 - covered} 0`);
    return lines.join('\n') + '\n';
}

test('coverage.js exports its threshold as a single numeric constant', () => {
    assert.strictEqual(typeof coverage.COVERAGE_THRESHOLD, 'number');
    assert.ok(coverage.COVERAGE_THRESHOLD > 0 && coverage.COVERAGE_THRESHOLD <= 100,
        `COVERAGE_THRESHOLD should be a percentage, got ${coverage.COVERAGE_THRESHOLD}`);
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
        assert.strictEqual(JSON.parse(run.stdout.trim()).success, true);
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

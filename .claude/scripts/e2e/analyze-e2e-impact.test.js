/**
 * Tests for analyze-e2e-impact.js command-to-E2E-test mapping (#986).
 *
 * Run via: node --test .claude/scripts/e2e/analyze-e2e-impact.test.js
 */

const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

// Requiring the analyzer must not run git: main() runs only as the entry point.
const { E2E_COVERAGE_MAP, selectImpactedTests } = require('./analyze-e2e-impact');

const REPO_ROOT = path.resolve(__dirname, '..', '..', '..');
const E2E_DIR = path.join(REPO_ROOT, 'test', 'e2e');

// Shared harness files in test/e2e/: they test no command of their own.
const INFRASTRUCTURE_TESTS = ['e2e_test.go', 'helpers_test.go', 'fixture_test.go', 'cleanup_test.go'];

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
    const { impactedTests } = selectImpactedTests(['cmd/fieldnames.go']);
    assert.deepStrictEqual(impactedTests, []);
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

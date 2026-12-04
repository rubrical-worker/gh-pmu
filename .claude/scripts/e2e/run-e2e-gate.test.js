/**
 * Tests for run-e2e-gate.js abort detection and result counting (#942).
 *
 * Run via: node --test .claude/scripts/e2e/run-e2e-gate.test.js
 *
 * The go test fixtures below are real output, captured on go1.25.4
 * windows/amd64 from throwaway modules (trimmed after the first stack lines):
 *   TIMEOUT_OUTPUT - `go test -v -count=1 -timeout 2s` with a subtest that sleeps 10s
 *   PANIC_OUTPUT   - `go test -v -count=1` with a test that writes to a nil map
 */

const test = require('node:test');
const assert = require('node:assert');

// Requiring the gate must not start `go test`: main() runs only as the entry point.
const { detectAbort, buildMessage, countTestsRun, buildGoTestArgs, GO_TEST_TIMEOUT } = require('./run-e2e-gate');

const TIMEOUT_OUTPUT = [
    '=== RUN   TestQuick',
    '--- PASS: TestQuick (0.00s)',
    '=== RUN   TestHangs',
    '=== RUN   TestHangs/sub',
    'panic: test timed out after 2s',
    '\trunning tests:',
    '\t\tTestHangs (2s)',
    '\t\tTestHangs/sub (2s)',
    '',
    'goroutine 18 [running]:',
    'testing.(*M).startAlarm.func1()',
    '\tC:/Program Files/Go/src/testing/testing.go:2682 +0x345',
    '',
].join('\n');

const PANIC_OUTPUT = [
    '=== RUN   TestQuick',
    '--- PASS: TestQuick (0.00s)',
    '=== RUN   TestBoom',
    '--- FAIL: TestBoom (0.00s)',
    'panic: assignment to entry in nil map [recovered, repanicked]',
    '',
    'goroutine 7 [running]:',
    'testing.tRunner.func1.2({0x7ff78869d780, 0x7ff788802db0})',
    '\tC:/Program Files/Go/src/testing/testing.go:1872 +0x239',
    'testing.tRunner.func1()',
    '\tC:/Program Files/Go/src/testing/testing.go:1875 +0x35b',
    'panic({0x7ff78869d780?, 0x7ff788802db0?})',
    '\tC:/Program Files/Go/src/runtime/panic.go:783 +0x132',
    '',
].join('\n');

test('GO_TEST_TIMEOUT is longer than go test\'s 10-minute default', () => {
    const match = GO_TEST_TIMEOUT.match(/^(\d+)m$/);
    assert.ok(match, `expected a whole-minute duration, got ${GO_TEST_TIMEOUT}`);
    assert.ok(Number(match[1]) > 10, `expected more than 10m, got ${GO_TEST_TIMEOUT}`);
});

test('the go test command line passes -timeout GO_TEST_TIMEOUT', () => {
    const args = buildGoTestArgs();
    const i = args.indexOf('-timeout');
    assert.ok(i >= 0, `expected -timeout in go test args, got: ${args.join(' ')}`);
    assert.strictEqual(args[i + 1], GO_TEST_TIMEOUT);
});

test('detectAbort classifies a go test timeout and lists the running tests', () => {
    assert.deepStrictEqual(detectAbort(TIMEOUT_OUTPUT), {
        kind: 'timeout',
        detail: 'test timed out after 2s',
        runningTest: 'TestHangs, TestHangs/sub',
    });
});

test('detectAbort reads CRLF output the same way', () => {
    assert.deepStrictEqual(detectAbort(TIMEOUT_OUTPUT.replace(/\n/g, '\r\n')), detectAbort(TIMEOUT_OUTPUT));
});

test('detectAbort falls back to the last === RUN test when there is no running tests block', () => {
    const output = TIMEOUT_OUTPUT.split('\n').filter(l => !/^\t/.test(l)).join('\n');
    assert.strictEqual(detectAbort(output).runningTest, 'TestHangs/sub');
});

test('detectAbort classifies a test panic and names the test that panicked', () => {
    assert.deepStrictEqual(detectAbort(PANIC_OUTPUT), {
        kind: 'panic',
        detail: 'assignment to entry in nil map [recovered, repanicked]',
        runningTest: 'TestBoom',
    });
});

test('detectAbort returns null when the output has no panic line', () => {
    const output = '=== RUN   TestQuick\n--- PASS: TestQuick (0.00s)\nPASS\nok  \tgithub.com/x/test/e2e\t0.2s\n';
    assert.strictEqual(detectAbort(output), null);
});

test('detectAbort ignores an indented panic mention in test log output', () => {
    const output = '=== RUN   TestA\n    a_test.go:9: panic: not a real panic\n--- FAIL: TestA (0.00s)\nFAIL\n';
    assert.strictEqual(detectAbort(output), null);
});

test('buildMessage reports a passing run', () => {
    assert.strictEqual(buildMessage(true, null, 28, 28, 0), 'E2E tests passed (28/28)');
});

test('buildMessage reports a failing run without an abort as failed', () => {
    assert.strictEqual(buildMessage(false, null, 27, 28, 1), 'E2E tests failed (27/28 passed, 1 failed)');
});

test('buildMessage names a timeout and the test that was running', () => {
    assert.strictEqual(
        buildMessage(false, detectAbort(TIMEOUT_OUTPUT), 26, 28, 0),
        'E2E tests timed out (test timed out after 2s) while running TestHangs, TestHangs/sub (26/28 passed, 0 failed)'
    );
});

test('buildMessage names a panic and the test that panicked', () => {
    assert.strictEqual(
        buildMessage(false, detectAbort(PANIC_OUTPUT), 1, 2, 1),
        'E2E tests panicked (assignment to entry in nil map [recovered, repanicked]) while running TestBoom (1/2 passed, 1 failed)'
    );
});

test('countTestsRun reports the full suite total when a run stops early', () => {
    assert.strictEqual(countTestsRun(28, 26, 0), 28);
});

test('countTestsRun falls back to the reported count when the suite total is unavailable', () => {
    assert.strictEqual(countTestsRun(0, 3, 1), 4);
});

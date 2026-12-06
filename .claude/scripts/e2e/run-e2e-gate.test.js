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
const { detectAbort, buildMessage, buildResult, buildErrorResult, processOutputChunk, createLineBuffer, createStdoutHandler, tallyTopLevel, countTestsRun, buildGoTestArgs, GO_TEST_TIMEOUT } = require('./run-e2e-gate');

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

// #999: a top-level test that skips (TestCleanupE2EIssues without E2E_CLEANUP=true)
// is in the `go test -list` total, so a green run must account for it.
test('countTestsRun counts a top-level skip toward the suite total', () => {
    assert.strictEqual(countTestsRun(28, 27, 0, 1), 28);
});

test('countTestsRun counts a top-level skip when the suite total is unavailable', () => {
    assert.strictEqual(countTestsRun(0, 27, 0, 1), 28);
});

test('buildMessage names the skips on a passing run', () => {
    assert.strictEqual(buildMessage(true, null, 27, 28, 0, 1), 'E2E tests passed (27/28, 1 skipped)');
});

test('a passing run with a skip reads differently from a run that stopped early with the same passed count', () => {
    assert.notStrictEqual(buildMessage(true, null, 27, 28, 0, 1), buildMessage(true, null, 27, 28, 0, 0));
});

test('buildMessage names the skips on a failing run', () => {
    assert.strictEqual(buildMessage(false, null, 26, 28, 1, 1), 'E2E tests failed (26/28 passed, 1 failed, 1 skipped)');
});

const RESULT_BASE = {
    success: true, abort: null, output: '', testsPassed: 27, testsFailed: 0, totalTests: 28,
    duration: '1.00', coveragePercentage: null, coverageMerged: false,
};

test('buildResult reports testsSkipped so passed + skipped equals run on a green run with a skip', () => {
    const result = buildResult({ ...RESULT_BASE, testsSkipped: 1 });
    assert.strictEqual(result.testsSkipped, 1);
    assert.strictEqual(result.testsPassed + result.testsSkipped, result.testsRun);
});

test('buildResult for a run that stopped early differs from a green run with a skip', () => {
    const skipped = buildResult({ ...RESULT_BASE, testsSkipped: 1 });
    const stopped = buildResult({ ...RESULT_BASE, testsSkipped: 0 });
    assert.notStrictEqual(skipped.testsSkipped, stopped.testsSkipped);
    assert.notStrictEqual(skipped.message, stopped.message);
});

// go test -v output in the shape the gate streams: a top-level skip (the
// TestCleanupE2EIssues case), a pass, and a pass whose subtest skips.
const SKIP_OUTPUT = [
    '=== RUN   TestCleanupE2EIssues',
    '    cleanup_test.go:18: Skipping cleanup: set E2E_CLEANUP=true to run',
    '--- SKIP: TestCleanupE2EIssues (0.00s)',
    '=== RUN   TestQuick',
    '--- PASS: TestQuick (0.00s)',
    '=== RUN   TestParent',
    '=== RUN   TestParent/sub',
    '    --- SKIP: TestParent/sub (0.00s)',
    '--- PASS: TestParent (0.00s)',
    'PASS',
    '',
].join('\n');

function tallyOutput(output) {
    const counts = { passed: 0, failed: 0, skipped: 0 };
    processOutputChunk(output, 0, (info) => tallyTopLevel(counts, info));
    return counts;
}

test('a top-level --- SKIP line in go test output counts as one skipped test', () => {
    assert.deepStrictEqual(tallyOutput(SKIP_OUTPUT), { passed: 2, failed: 0, skipped: 1 });
});

test('tallyTopLevel does not count a subtest skip', () => {
    const counts = { passed: 0, failed: 0, skipped: 0 };
    tallyTopLevel(counts, { type: 'skip', name: 'TestParent/sub', duration: '0.00s', isSubtest: true });
    assert.strictEqual(counts.skipped, 0);
});

// #1003: stdout arrives in arbitrary 'data' chunks, so a result line can be
// split across two of them. These tests drive createStdoutHandler, the handler
// runTestsWithProgress wires to proc.stdout 'data' and proc 'close', with raw
// Buffers as the child process delivers them.
function driveStdout(chunks) {
    const infos = [];
    const handler = createStdoutHandler(0, (info) => infos.push(info));
    let text = '';
    for (const chunk of chunks) {
        text += handler.onData(Buffer.isBuffer(chunk) ? chunk : Buffer.from(chunk, 'utf8'));
    }
    text += handler.onClose();
    return { infos, text };
}

function tallyChunks(chunks) {
    const counts = { passed: 0, failed: 0, skipped: 0 };
    for (const info of driveStdout(chunks).infos) {
        tallyTopLevel(counts, info);
    }
    return counts;
}

test('a multi-byte character split across two stdout Buffers reaches the result line intact', () => {
    const bytes = Buffer.from('--- PASS: TestÄnderung (0.00s)\n', 'utf8');
    const cut = bytes.indexOf(Buffer.from('Ä', 'utf8')) + 1; // inside the two-byte character
    const { infos, text } = driveStdout([bytes.subarray(0, cut), bytes.subarray(cut)]);
    assert.deepStrictEqual(infos.map((i) => `${i.type} ${i.name}`), ['pass TestÄnderung']);
    assert.strictEqual(text, '--- PASS: TestÄnderung (0.00s)\n');
});

for (const [kind, expected] of [
    ['SKIP', { passed: 0, failed: 0, skipped: 1 }],
    ['PASS', { passed: 1, failed: 0, skipped: 0 }],
    ['FAIL', { passed: 0, failed: 1, skipped: 0 }],
]) {
    test(`a --- ${kind} line split across two stdout chunks is counted once`, () => {
        assert.deepStrictEqual(tallyChunks([`=== RUN   TestX\n--- ${kind}: Te`, 'stX (0.00s)\n']), expected);
    });
}

test('a final --- SKIP line with no trailing newline is counted after flush', () => {
    assert.deepStrictEqual(tallyChunks(['=== RUN   TestX\n', '--- SKIP: TestX (0.00s)']), { passed: 0, failed: 0, skipped: 1 });
});

test('CRLF output split across chunks still tallies each result line', () => {
    assert.deepStrictEqual(
        tallyChunks(['--- PASS: TestA (0.00s)\r', '\n--- SKIP: Tes', 'tB (0.00s)\r\n--- FAIL: TestC (0.01s)\r\n']),
        { passed: 1, failed: 1, skipped: 1 });
});

test('createLineBuffer holds back a partial line until its newline arrives', () => {
    const buffer = createLineBuffer();
    assert.strictEqual(buffer.push('one\ntw'), 'one\n');
    assert.strictEqual(buffer.push('o\nthr'), 'two\n');
    assert.strictEqual(buffer.flush(), 'thr');
    assert.strictEqual(buffer.flush(), '');
});

test('buildErrorResult reports the spawn failure with zero counts and a testsSkipped field', () => {
    const result = buildErrorResult(new Error('spawn go ENOENT'), 28, 0, 0, 0, '0.01');
    assert.deepStrictEqual(result, {
        success: false,
        message: 'E2E test execution failed: spawn go ENOENT',
        testsRun: 28,
        testsPassed: 0,
        testsFailed: 0,
        testsSkipped: 0,
        duration: 0.01,
        coveragePercentage: null,
        coverageMerged: false,
        data: { error: 'spawn go ENOENT' },
    });
});

test('buildErrorResult counts a skip toward testsRun when the suite total is unavailable', () => {
    assert.strictEqual(buildErrorResult(new Error('x'), 0, 2, 0, 1, '0.01').testsRun, 3);
});

// #998: the suite outlasts an agent Bash call's 10-minute foreground limit, so
// every command that runs the gate must say to run it in the background (or in
// a terminal with no such limit) and read its JSON once it exits.
const fs = require('node:fs');
const path = require('node:path');

const GATE_CALLERS = ['merge-branch.md', 'prepare-release.md', 'prepare-beta.md'];

function gateSection(text) {
    const at = text.indexOf('node .claude/scripts/e2e/run-e2e-gate.js');
    assert.ok(at >= 0, 'run-e2e-gate.js invocation not found');
    const start = text.lastIndexOf('\n#', at);
    const end = text.indexOf('<!-- USER-EXTENSION-END', at);
    return text.slice(start, end < 0 ? undefined : end);
}

for (const file of GATE_CALLERS) {
    test(`${file} tells the caller to run the E2E gate in the background and read its JSON once it exits`, () => {
        const text = fs.readFileSync(path.join(__dirname, '..', '..', 'commands', file), 'utf8');
        const section = gateSection(text);
        assert.match(section, /run_in_background: true/, `${file}: no background-mode instruction for run-e2e-gate.js`);
        assert.match(section, /no 10-minute limit/, `${file}: does not offer a terminal with no 10-minute limit`);
        assert.match(section, /JSON once it exits/, `${file}: does not say to read the JSON once the gate exits`);
    });
}

// #986: the coverage merge used `go tool cover -merge`, which is not a flag of
// `go tool cover`, so the merge always failed. processCoverage is run with a
// recording spawn. mergeCoverageProfiles writes one line per block, and the
// total is read back through `go tool cover -func`.
const os = require('node:os');
const { spawnSync } = require('node:child_process');
const { processCoverage, mergeCoverageProfiles } = require('./run-e2e-gate');

const UNIT_PROFILE = 'mode: set\nexample.com/m/a.go:2.19,2.30 1 1\nexample.com/m/a.go:2.44,2.52 1 0\n';
const E2E_PROFILE = 'mode: set\nexample.com/m/a.go:2.19,2.30 1 0\nexample.com/m/a.go:2.44,2.52 1 1\n';

function runProcessCoverage({ unitProfile, htmlResult, funcResult }) {
    const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'e2e-gate-cov-'));
    const files = {
        coverDir: path.join(dir, 'covdata'),
        e2eCoverageFile: path.join(dir, 'e2e-coverage.out'),
        unitCoverageFile: path.join(dir, 'coverage.out'),
        htmlReportFile: path.join(dir, 'coverage.html'),
    };
    if (unitProfile) fs.writeFileSync(files.unitCoverageFile, unitProfile);
    const calls = [];
    const spawn = (cmd, args) => {
        calls.push([cmd, ...args]);
        if (args[1] === 'covdata' && args[2] === 'textfmt') {
            const out = args.find(a => a.startsWith('-o=')).slice(3);
            fs.writeFileSync(out, E2E_PROFILE);
        }
        if (htmlResult && args.some(a => a.startsWith('-html='))) return htmlResult;
        if (funcResult && args.some(a => a.startsWith('-func='))) return funcResult;
        const func = args.some(a => a.startsWith('-func='));
        return { status: 0, stdout: func ? 'example.com/m/a.go:2:\tA\t100.0%\ntotal:\t(statements)\t100.0%\n' : '', stderr: '' };
    };
    try {
        const result = processCoverage({ ...files, cwd: dir, spawn });
        const merged = fs.existsSync(files.unitCoverageFile) ? fs.readFileSync(files.unitCoverageFile, 'utf8') : null;
        return { result, calls, merged, e2eFileLeft: fs.existsSync(files.e2eCoverageFile) };
    } finally {
        fs.rmSync(dir, { recursive: true, force: true });
    }
}

test('the coverage merge invokes only commands the Go toolchain provides, never go tool cover -merge (#986)', () => {
    const { calls } = runProcessCoverage({ unitProfile: UNIT_PROFILE });
    assert.ok(calls.length > 0, 'processCoverage ran no command');
    for (const call of calls) {
        assert.ok(!call.includes('-merge'), `invoked ${call.join(' ')}`);
        assert.deepStrictEqual(call.slice(0, 2), ['go', 'tool'], `not a go tool command: ${call.join(' ')}`);
        assert.ok(['cover', 'covdata'].includes(call[2]), `unexpected go tool: ${call.join(' ')}`);
    }
});

test('every go tool flag the coverage merge passes is one the installed Go toolchain lists (#986)', (t) => {
    if (spawnSync('go', ['version'], { encoding: 'utf8' }).status !== 0) {
        t.skip('go is not on PATH');
        return;
    }
    const { calls } = runProcessCoverage({ unitProfile: UNIT_PROFILE });
    for (const call of calls) {
        const [, , tool, ...rest] = call;
        // covdata takes a subcommand first; its flags are listed by `<sub> -help`.
        const helpArgs = tool === 'covdata' ? ['tool', 'covdata', rest[0], '-help'] : ['tool', 'cover', '-help'];
        const help = spawnSync('go', helpArgs, { encoding: 'utf8' });
        const listed = new Set(`${help.stdout}${help.stderr}`.match(/^\s+-[\w.]+/gm).map(f => f.trim()));
        const flags = rest.filter(a => a.startsWith('-')).map(a => a.split('=')[0]);
        for (const flag of flags) {
            assert.ok(listed.has(flag), `go ${helpArgs.join(' ')} does not list ${flag}`);
        }
    }
});

test('coverage.out holds the merged profile: one mode line, one line per block (#986)', () => {
    const { merged, result } = runProcessCoverage({ unitProfile: UNIT_PROFILE });
    assert.strictEqual(merged, mergeCoverageProfiles([UNIT_PROFILE, E2E_PROFILE]));
    assert.deepStrictEqual(result, { coverageMerged: true, coveragePercentage: 100 });
});

test('a profile pair that cannot merge leaves coverage.out unchanged and reports no merge (#986)', () => {
    const stale = 'mode: set\nexample.com/m/a.go:2.19,2.30 2 1\n';
    const { merged, result } = runProcessCoverage({ unitProfile: stale });
    assert.strictEqual(merged, stale);
    assert.deepStrictEqual(result, { coverageMerged: false, coveragePercentage: null });
});

test('a merge that throws still removes e2e-coverage.out (#986)', () => {
    const stale = 'mode: set\nexample.com/m/a.go:2.19,2.30 2 1\n';
    const { merged, e2eFileLeft } = runProcessCoverage({ unitProfile: stale });
    assert.strictEqual(e2eFileLeft, false, 'e2e-coverage.out was left behind');
    assert.strictEqual(merged, stale);
});

test('a successful merge removes e2e-coverage.out (#986)', () => {
    assert.strictEqual(runProcessCoverage({ unitProfile: UNIT_PROFILE }).e2eFileLeft, false);
});

test('a failed go tool cover -html is reported on stderr, not discarded (#986)', (t) => {
    const written = [];
    t.mock.method(process.stderr, 'write', (chunk) => { written.push(String(chunk)); return true; });
    const { result } = runProcessCoverage({
        unitProfile: UNIT_PROFILE,
        htmlResult: { status: 1, stdout: '', stderr: 'cover: open coverage.html: permission denied\n' },
    });
    t.mock.restoreAll();
    const warning = written.join('');
    assert.match(warning, /coverage\.html/, `no warning naming the HTML report: ${JSON.stringify(warning)}`);
    assert.match(warning, /permission denied/, 'the warning does not carry go tool cover\'s stderr');
    assert.deepStrictEqual(result, { coverageMerged: true, coveragePercentage: 100 });
});

test('a failed go tool cover -func is reported on stderr, not a silent null percentage (#986)', (t) => {
    const written = [];
    t.mock.method(process.stderr, 'write', (chunk) => { written.push(String(chunk)); return true; });
    const { result } = runProcessCoverage({
        unitProfile: UNIT_PROFILE,
        funcResult: { status: 1, stdout: '', stderr: 'cover: inconsistent NumStmt\n' },
    });
    t.mock.restoreAll();
    const warning = written.join('');
    assert.match(warning, /-func/, `no warning naming go tool cover -func: ${JSON.stringify(warning)}`);
    assert.match(warning, /inconsistent NumStmt/, 'the warning does not carry go tool cover\'s stderr');
    assert.deepStrictEqual(result, { coverageMerged: true, coveragePercentage: null });
});

test('a successful go tool cover -html writes no warning (#986)', (t) => {
    const written = [];
    t.mock.method(process.stderr, 'write', (chunk) => { written.push(String(chunk)); return true; });
    runProcessCoverage({ unitProfile: UNIT_PROFILE });
    t.mock.restoreAll();
    assert.strictEqual(written.join(''), '');
});

test('with no unit profile the E2E profile becomes coverage.out (#986)', () => {
    const { merged, result } = runProcessCoverage({ unitProfile: null });
    assert.strictEqual(merged, E2E_PROFILE);
    assert.strictEqual(result.coverageMerged, true);
});

test('mergeCoverageProfiles writes each block once, covered when either set-mode profile covers it (#986)', () => {
    assert.strictEqual(
        mergeCoverageProfiles([UNIT_PROFILE, E2E_PROFILE]),
        'mode: set\nexample.com/m/a.go:2.19,2.30 1 1\nexample.com/m/a.go:2.44,2.52 1 1\n');
});

test('mergeCoverageProfiles sums counts in count and atomic mode (#986)', () => {
    assert.strictEqual(
        mergeCoverageProfiles([
            'mode: atomic\nm/a.go:1.1,1.9 2 3\nm/a.go:2.1,2.9 1 0\n',
            'mode: atomic\r\nm/a.go:1.1,1.9 2 4\r\nm/a.go:3.1,3.9 1 5\r\n',
        ]),
        'mode: atomic\nm/a.go:1.1,1.9 2 7\nm/a.go:2.1,2.9 1 0\nm/a.go:3.1,3.9 1 5\n');
});

test('mergeCoverageProfiles writes set mode when a set profile meets a count profile (#986)', () => {
    // Set-mode counts are 0/1 flags, so a sum would be no count at all; set keeps the coverage exact.
    assert.strictEqual(
        mergeCoverageProfiles(['mode: atomic\nm/a.go:1.1,1.9 2 3\nm/a.go:2.1,2.9 1 0\n', 'mode: set\nm/a.go:2.1,2.9 1 0\n']),
        'mode: set\nm/a.go:1.1,1.9 2 1\nm/a.go:2.1,2.9 1 0\n');
});

test('mergeCoverageProfiles rejects a block whose statement count differs between profiles (#986)', () => {
    assert.throws(
        () => mergeCoverageProfiles(['mode: set\nm/a.go:1.1,1.9 2 1\n', 'mode: set\nm/a.go:1.1,1.9 3 1\n']),
        /m\/a\.go:1\.1,1\.9.*statement count/);
});

test('go tool cover -func reads the merged profile and reports what a line-by-line reader computes (#986)', (t) => {
    if (spawnSync('go', ['version'], { encoding: 'utf8' }).status !== 0) {
        t.skip('go is not on PATH');
        return;
    }
    const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'e2e-gate-gomod-'));
    try {
        fs.writeFileSync(path.join(dir, 'go.mod'), 'module example.com/m\n\ngo 1.21\n');
        // UNIT_PROFILE/E2E_PROFILE blocks sit on line 2: A's condition and its fall-through return.
        fs.writeFileSync(path.join(dir, 'a.go'), 'package m\nfunc A(x int) int { if x > 0 { return 1 }; return 2 }\n');
        const merged = mergeCoverageProfiles([UNIT_PROFILE, E2E_PROFILE]);
        fs.writeFileSync(path.join(dir, 'coverage.out'), merged);
        const func = spawnSync('go', ['tool', 'cover', '-func=coverage.out'], { cwd: dir, encoding: 'utf8' });
        assert.strictEqual(func.status, 0, func.stderr);
        // A reader that sums every block line itself (prepare-release/coverage.js) agrees.
        const blocks = merged.split('\n').filter(l => /\.go:/.test(l)).map(l => l.split(' ').map(Number));
        const lineByLine = 100 * blocks.reduce((n, b) => n + (b[2] > 0 ? b[1] : 0), 0) / blocks.reduce((n, b) => n + b[1], 0);
        assert.match(func.stdout, /^total:\s+\(statements\)\s+100\.0%/m, func.stdout);
        assert.strictEqual(lineByLine, 100);
    } finally {
        fs.rmSync(dir, { recursive: true, force: true });
    }
});

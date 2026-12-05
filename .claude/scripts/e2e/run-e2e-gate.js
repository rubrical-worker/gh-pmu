#!/usr/bin/env node
/**
 * run-e2e-gate.js - Run E2E tests and report results
 *
 * Runs E2E tests via `go test -tags=e2e` and reports pass/fail status.
 * Sets GOCOVERDIR for coverage collection and merges with unit test coverage
 * (go tool covdata textfmt, a block-by-block profile merge, go tool cover -func; #986).
 *
 * Run via: node .claude/scripts/e2e/run-e2e-gate.js
 *
 * Output: JSON with success, message, testsRun, testsPassed, testsFailed, testsSkipped,
 *         duration, coveragePercentage, coverageMerged
 * Exit code: 0 on success, 1 on failure
 *
 * Progress output (stderr):
 *   [1/45] RUN  TestMicrosprintLifecycle
 *   [1/45] PASS TestMicrosprintLifecycle (12.3s)
 */

const { spawn, spawnSync } = require('child_process');
const fs = require('fs');
const { StringDecoder } = require('string_decoder');
const path = require('path');
const os = require('os');

// Explicit go test timeout (#942). Go's 10-minute default is shorter than the
// suite's runtime against the live test project (killed at 607.5s on the
// v1.7.0 run); 30m leaves headroom.
const GO_TEST_TIMEOUT = '30m';

function main() {
    const startTime = Date.now();
    const coverDir = path.join(os.tmpdir(), 'e2e-coverage-' + Date.now());
    const e2eCoverageFile = path.join(process.cwd(), 'e2e-coverage.out');
    const unitCoverageFile = path.join(process.cwd(), 'coverage.out');
    const htmlReportFile = path.join(process.cwd(), 'coverage.html');

    // Create coverage directory
    fs.mkdirSync(coverDir, { recursive: true });

    // Count total tests first
    const totalTests = countTests();
    if (totalTests > 0) {
        process.stderr.write(`\nE2E Test Suite: ${totalTests} tests found\n\n`);
    }

    // Run E2E tests with streaming output
    runTestsWithProgress(coverDir, totalTests, startTime, e2eCoverageFile, unitCoverageFile, htmlReportFile);
}

function countTests() {
    // Use go test -list to count test functions
    const result = spawnSync('go', [
        'test',
        '-tags=e2e',
        '-list', '.*',
        './test/e2e/...'
    ], {
        encoding: 'utf8',
        cwd: process.cwd(),
        stdio: ['pipe', 'pipe', 'pipe']
    });

    if (result.status !== 0) {
        return 0;
    }

    // Count lines that look like test function names (start with Test)
    const lines = result.stdout.split('\n').filter(l => l.match(/^Test[A-Z]/));
    return lines.length;
}

/** The `go test` arguments for the E2E run, with the explicit timeout (#942). */
function buildGoTestArgs() {
    return [
        'test',
        '-tags=e2e',
        '-v',
        '-count=1',
        '-timeout', GO_TEST_TIMEOUT,
        './test/e2e/...'
    ];
}

function runTestsWithProgress(coverDir, totalTests, startTime, e2eCoverageFile, unitCoverageFile, htmlReportFile) {
    let output = '';
    let currentTest = 0;
    const counts = { passed: 0, failed: 0, skipped: 0 };
    let currentTestName = '';

    const proc = spawn('go', buildGoTestArgs(), {
        env: {
            ...process.env,
            GOCOVERDIR: coverDir
        },
        cwd: process.cwd(),
        stdio: ['pipe', 'pipe', 'pipe']
    });

    const stdoutHandler = createStdoutHandler(totalTests, reportProgress);
    proc.stdout.on('data', (data) => {
        output += stdoutHandler.onData(data);
    });

    function reportProgress(info) {
        tallyTopLevel(counts, info);
        if (info.type === 'run') {
            // Only increment counter for top-level tests
            if (!info.isSubtest) {
                currentTest++;
            }
            currentTestName = info.name;
            const progress = totalTests > 0 ? `[${currentTest}/${totalTests}]` : `[${currentTest}]`;
            const indent = info.isSubtest ? '  ' : '';
            process.stderr.write(`${progress} ${indent}RUN  ${info.name}\n`);
        } else if (info.type === 'pass') {
            const progress = totalTests > 0 ? `[${currentTest}/${totalTests}]` : `[${currentTest}]`;
            const indent = info.isSubtest ? '  ' : '';
            process.stderr.write(`${progress} ${indent}PASS ${info.name} (${info.duration})\n`);
        } else if (info.type === 'fail') {
            const progress = totalTests > 0 ? `[${currentTest}/${totalTests}]` : `[${currentTest}]`;
            const indent = info.isSubtest ? '  ' : '';
            process.stderr.write(`${progress} ${indent}FAIL ${info.name} (${info.duration})\n`);
        } else if (info.type === 'skip') {
            const progress = totalTests > 0 ? `[${currentTest}/${totalTests}]` : `[${currentTest}]`;
            const indent = info.isSubtest ? '  ' : '';
            process.stderr.write(`${progress} ${indent}SKIP ${info.name} (${info.duration})\n`);
        }
    }

    proc.stderr.on('data', (data) => {
        output += data.toString();
    });

    proc.on('close', (code) => {
        // A last line with no trailing newline is still held in the buffer.
        output += stdoutHandler.onClose();
        const { passed, failed, skipped } = counts;
        const duration = ((Date.now() - startTime) / 1000).toFixed(2);
        const success = code === 0;

        // Final summary to stderr
        process.stderr.write(`\n${'─'.repeat(50)}\n`);
        process.stderr.write(`Results: ${passed} passed, ${failed} failed, ${skipped} skipped (${duration}s)\n`);
        // A passing run can still print a recovered "panic:" line; only a
        // failed run is reported as aborted.
        const abort = success ? null : detectAbort(output);
        if (abort) {
            process.stderr.write(`Aborted: ${abort.detail} while running ${abort.runningTest}\n`);
        }
        process.stderr.write('\n');

        finishWithCoverage(success, abort, output, passed, failed, skipped, totalTests, duration, coverDir, e2eCoverageFile, unitCoverageFile, htmlReportFile);
    });

    proc.on('error', (err) => {
        const duration = ((Date.now() - startTime) / 1000).toFixed(2);

        // Clean up temp coverage directory on error
        try {
            fs.rmSync(coverDir, { recursive: true, force: true });
        } catch (cleanupErr) {
            // Ignore cleanup errors
        }

        console.log(JSON.stringify(
            buildErrorResult(err, totalTests, counts.passed, counts.failed, counts.skipped, duration),
            null, 2));

        process.exit(1);
    });
}

/**
 * Add a top-level pass, fail or skip to counts; subtests and RUN lines are
 * not counted. Skips are counted so a green run with a skipped top-level test
 * reports passed + skipped = run (#999).
 */
function tallyTopLevel(counts, info) {
    if (info.isSubtest) {
        return;
    }
    if (info.type === 'pass') {
        counts.passed++;
    } else if (info.type === 'fail') {
        counts.failed++;
    } else if (info.type === 'skip') {
        counts.skipped++;
    }
}

/** The JSON result when `go test` could not be spawned. */
function buildErrorResult(err, totalTests, passed, failed, skipped, duration) {
    return {
        success: false,
        message: `E2E test execution failed: ${err.message}`,
        testsRun: countTestsRun(totalTests, passed, failed, skipped),
        testsPassed: 0,
        testsFailed: 0,
        testsSkipped: 0,
        duration: parseFloat(duration),
        coveragePercentage: null,
        coverageMerged: false,
        data: {
            error: err.message
        }
    };
}

/**
 * Carry-over buffer for stdout 'data' chunks (#1003): push() returns the
 * complete lines received so far (through the last newline) and holds back a
 * trailing partial line, so a result line split across chunks is matched
 * whole; flush() returns whatever is still held back.
 */
function createLineBuffer() {
    let pending = '';
    return {
        push(chunk) {
            pending += chunk;
            const end = pending.lastIndexOf('\n') + 1;
            const complete = pending.slice(0, end);
            pending = pending.slice(end);
            return complete;
        },
        flush() {
            const rest = pending;
            pending = '';
            return rest;
        },
    };
}

/**
 * The go test stdout handler runTestsWithProgress wires to proc.stdout 'data'
 * and proc 'close' (#1003). onData(buffer) decodes the Buffer with a
 * StringDecoder, so a multi-byte UTF-8 character split across two Buffers is
 * kept whole, passes the complete lines to processOutputChunk and returns the
 * decoded text; onClose() decodes any held-back bytes, flushes the last
 * partial line and returns that text.
 */
function createStdoutHandler(totalTests, callback) {
    const decoder = new StringDecoder('utf8');
    const lineBuffer = createLineBuffer();
    return {
        onData(buffer) {
            const text = decoder.write(buffer);
            processOutputChunk(lineBuffer.push(text), totalTests, callback);
            return text;
        },
        onClose() {
            const text = decoder.end();
            lineBuffer.push(text);
            processOutputChunk(lineBuffer.flush(), totalTests, callback);
            return text;
        },
    };
}

function processOutputChunk(chunk, totalTests, callback) {
    const lines = chunk.split('\n');
    for (const line of lines) {
        // Match: === RUN   TestName
        // Only count top-level tests (no "/" in name) for the counter
        const runMatch = line.match(/^=== RUN\s+(\S+)/);
        if (runMatch) {
            const isSubtest = runMatch[1].includes('/');
            callback({ type: 'run', name: runMatch[1], isSubtest });
            continue;
        }

        // Match: --- PASS: TestName (0.00s)
        const passMatch = line.match(/^--- PASS: (\S+) \(([^)]+)\)/);
        if (passMatch) {
            const isSubtest = passMatch[1].includes('/');
            callback({ type: 'pass', name: passMatch[1], duration: passMatch[2], isSubtest });
            continue;
        }

        // Match: --- FAIL: TestName (0.00s)
        const failMatch = line.match(/^--- FAIL: (\S+) \(([^)]+)\)/);
        if (failMatch) {
            const isSubtest = failMatch[1].includes('/');
            callback({ type: 'fail', name: failMatch[1], duration: failMatch[2], isSubtest });
            continue;
        }

        // Match: --- SKIP: TestName (0.00s)
        const skipMatch = line.match(/^--- SKIP: (\S+) \(([^)]+)\)/);
        if (skipMatch) {
            const isSubtest = skipMatch[1].includes('/');
            callback({ type: 'skip', name: skipMatch[1], duration: skipMatch[2], isSubtest });
            continue;
        }
    }
}

/**
 * Detect a go test run that aborted on a timeout or panic (#942).
 * Returns null when the output has no `panic:` line, otherwise
 * { kind: 'timeout' | 'panic', detail, runningTest }, where runningTest is
 * the test(s) Go lists under "running tests:" or, failing that, the last
 * `=== RUN` test in the output.
 */
function detectAbort(output) {
    const lines = output.split(/\r?\n/);
    const panicIndex = lines.findIndex(l => /^panic: /.test(l));
    if (panicIndex < 0) {
        return null;
    }
    const detail = lines[panicIndex].replace(/^panic: /, '').trim();
    const kind = /^test timed out after /.test(detail) ? 'timeout' : 'panic';

    const running = [];
    const listIndex = lines.findIndex((l, i) => i > panicIndex && /^\s*running tests:\s*$/.test(l));
    if (listIndex >= 0) {
        for (let i = listIndex + 1; i < lines.length; i++) {
            const m = lines[i].match(/^\s+(Test\S*)/);
            if (!m) break;
            running.push(m[1]);
        }
    }
    let runningTest = running.join(', ');
    if (!runningTest) {
        const runs = lines.slice(0, panicIndex)
            .map(l => l.match(/^=== RUN\s+(\S+)/))
            .filter(Boolean);
        runningTest = runs.length > 0 ? runs[runs.length - 1][1] : 'unknown';
    }
    return { kind, detail, runningTest };
}

/**
 * The result message. Top-level skips are named when there are any (#999), so
 * a green run with a skipped test (27/28, 1 skipped) never reads like a run
 * that stopped early (27/28).
 */
function buildMessage(success, abort, testsPassed, testsRun, testsFailed, testsSkipped = 0) {
    const skips = testsSkipped > 0 ? `, ${testsSkipped} skipped` : '';
    if (success) {
        return `E2E tests passed (${testsPassed}/${testsRun}${skips})`;
    }
    const counts = `${testsPassed}/${testsRun} passed, ${testsFailed} failed${skips}`;
    if (abort) {
        const what = abort.kind === 'timeout' ? 'timed out' : 'panicked';
        return `E2E tests ${what} (${abort.detail}) while running ${abort.runningTest} (${counts})`;
    }
    return `E2E tests failed (${counts})`;
}

/**
 * The suite total from `go test -list` (#942), so a run that stops early
 * reports fewer passed than run; falls back to the reported count when the
 * list was unavailable (countTests() returned 0). The list total includes
 * top-level tests that skip, so the fallback counts skips too (#999).
 */
function countTestsRun(totalTests, testsPassed, testsFailed, testsSkipped = 0) {
    return Math.max(totalTests, testsPassed + testsFailed + testsSkipped);
}

/** The JSON result for a finished run (#999: carries testsSkipped). */
function buildResult({ success, abort, output, testsPassed, testsFailed, testsSkipped, totalTests, duration, coveragePercentage, coverageMerged }) {
    const testsRun = countTestsRun(totalTests, testsPassed, testsFailed, testsSkipped);
    return {
        success,
        message: buildMessage(success, abort, testsPassed, testsRun, testsFailed, testsSkipped),
        testsRun,
        testsPassed,
        testsFailed,
        testsSkipped,
        duration: parseFloat(duration),
        coveragePercentage,
        coverageMerged,
        data: {
            exitCode: success ? 0 : 1,
            output: truncateOutput(output, 2000)
        }
    };
}

function finishWithCoverage(success, abort, output, testsPassed, testsFailed, testsSkipped, totalTests, duration, coverDir, e2eCoverageFile, unitCoverageFile, htmlReportFile) {

    const { coveragePercentage, coverageMerged } = processCoverage({
        coverDir, e2eCoverageFile, unitCoverageFile, htmlReportFile, cwd: process.cwd(), spawn: spawnSync
    });

    // Clean up temp coverage directory
    try {
        fs.rmSync(coverDir, { recursive: true, force: true });
    } catch (cleanupErr) {
        // Ignore cleanup errors
    }

    const response = buildResult({
        success, abort, output, testsPassed, testsFailed, testsSkipped, totalTests,
        duration, coveragePercentage, coverageMerged
    });

    console.log(JSON.stringify(response, null, 2));

    if (!success) {
        process.exit(1);
    }
}

/**
 * Merge text coverage profiles into one (#986), one line per block, so every
 * reader of coverage.out agrees: `go tool cover` and
 * prepare-release/coverage.js, which sums block lines as they stand. There is
 * no `go tool cover -merge`, and `go tool covdata merge` reads only binary
 * coverage directories, never the text profile `go test -coverprofile` writes.
 *
 * A block is keyed on `file:start,end`. When every profile has the same mode,
 * that mode is kept; count and atomic mixed keep the first one's. In those
 * modes counts are summed. When any profile is in set mode while another is
 * not, the result is set mode, because set counts are 0/1 flags, not
 * executions. In set mode a block is covered (1) when any profile covers it. A
 * block whose statement count differs between profiles comes from different
 * source and throws, as `go tool cover` would reject it.
 */
function mergeCoverageProfiles(profiles) {
    const modes = [];
    const blocks = new Map();
    for (const profile of profiles) {
        for (const line of profile.split(/\r?\n/)) {
            if (!line) continue;
            const mode = /^mode:\s*(\S+)/.exec(line);
            if (mode) {
                modes.push(mode[1]);
                continue;
            }
            const block = /^(.+:\d+\.\d+,\d+\.\d+) (\d+) (\d+)$/.exec(line);
            if (!block) {
                throw new Error(`unparseable coverage profile line: ${line}`);
            }
            const [, key, numStmt, count] = block;
            const seen = blocks.get(key);
            if (seen && seen.numStmt !== numStmt) {
                throw new Error(`block ${key} has statement count ${seen.numStmt} in one profile and ${numStmt} in another`);
            }
            blocks.set(key, { numStmt, counts: [...(seen ? seen.counts : []), Number(count)] });
        }
    }
    const mode = modes.includes('set') && modes.some(m => m !== 'set') ? 'set' : (modes[0] || 'set');
    const lines = [`mode: ${mode}`];
    for (const [key, { numStmt, counts }] of blocks) {
        const count = mode === 'set'
            ? (counts.some(c => c > 0) ? 1 : 0)
            : counts.reduce((a, b) => a + b, 0);
        lines.push(`${key} ${numStmt} ${count}`);
    }
    return lines.join('\n') + '\n';
}

/** The total statement coverage `go tool cover -func` prints, or null. */
function parseFuncTotal(stdout) {
    const match = /^total:\s+\(statements\)\s+([\d.]+)%/m.exec(stdout || '');
    return match ? parseFloat(match[1]) : null;
}

/**
 * Convert the E2E run's binary coverage (`go tool covdata textfmt`), merge it
 * into the unit profile (mergeCoverageProfiles), read the total back through
 * `go tool cover -func` and regenerate the HTML report with
 * `go tool cover -html` (#986). `spawn` is spawnSync's signature, injected so
 * tests can record the commands.
 */
function processCoverage({ coverDir, e2eCoverageFile, unitCoverageFile, htmlReportFile, cwd, spawn }) {
    let coveragePercentage = null;
    let coverageMerged = false;
    const opts = { encoding: 'utf8', cwd, stdio: ['pipe', 'pipe', 'pipe'] };

    try {
        // Convert E2E coverage to text format
        const convertResult = spawn('go', [
            'tool', 'covdata', 'textfmt',
            '-i=' + coverDir,
            '-o=' + e2eCoverageFile
        ], opts);

        if (convertResult.status === 0 && fs.existsSync(e2eCoverageFile)) {
            const profiles = [unitCoverageFile, e2eCoverageFile]
                .filter(f => fs.existsSync(f))
                .map(f => fs.readFileSync(f, 'utf8'));
            fs.writeFileSync(unitCoverageFile, profiles.length === 1 ? profiles[0] : mergeCoverageProfiles(profiles));
            coverageMerged = true;

            const funcResult = spawn('go', ['tool', 'cover', '-func=' + unitCoverageFile], opts);
            if (funcResult.status === 0) {
                coveragePercentage = parseFuncTotal(funcResult.stdout);
            } else {
                process.stderr.write(`Coverage total warning: go tool cover -func exited ${funcResult.status}; no coverage percentage: ${(funcResult.stderr || '').trim()}\n`);
            }

            const htmlResult = spawn('go', ['tool', 'cover', '-html=' + unitCoverageFile, '-o', htmlReportFile], opts);
            if (htmlResult.status !== 0) {
                process.stderr.write(`Coverage HTML warning: go tool cover -html exited ${htmlResult.status}; ${htmlReportFile} may be stale: ${(htmlResult.stderr || '').trim()}\n`);
            }
        }
    } catch (coverErr) {
        // Coverage processing failed, but tests may still have passed
        process.stderr.write(`Coverage processing warning: ${coverErr.message}\n`);
    } finally {
        // The intermediate E2E profile goes on every path: it sits at the
        // repository root, and .gitignore does not cover it.
        try {
            if (fs.existsSync(e2eCoverageFile)) fs.unlinkSync(e2eCoverageFile);
        } catch (cleanupErr) {
            process.stderr.write(`Coverage cleanup warning: ${cleanupErr.message}\n`);
        }
    }
    return { coveragePercentage, coverageMerged };
}

function truncateOutput(output, maxLength) {
    if (output.length <= maxLength) {
        return output;
    }
    return output.substring(0, maxLength) + '\n... (truncated)';
}

if (require.main === module) {
    main();
}

module.exports = { detectAbort, buildMessage, buildResult, buildErrorResult, processOutputChunk, createLineBuffer, createStdoutHandler, tallyTopLevel, countTestsRun, buildGoTestArgs, GO_TEST_TIMEOUT, processCoverage, mergeCoverageProfiles };

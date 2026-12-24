#!/usr/bin/env node
/**
 * analyze-e2e-impact.js - Analyze E2E test impact from commits
 *
 * Maps commands (cmd/<name>.go and cmd/<name>_*.go) to E2E test files and identifies which tests
 * may be impacted by recent changes.
 *
 * Run via: node .claude/scripts/e2e/analyze-e2e-impact.js [base-ref]
 *
 * Output: JSON with impactedTests, newCommandsWithoutTests, recommendation
 */

const { execSync } = require('child_process');

// E2E coverage map: command name to the E2E test files that run it (#986).
// cmd/ is flat: command <name> lives in cmd/<name>.go and cmd/<name>_*.go.
// Built from the commands each test file runs through runPMU, directly or
// through a helper (createTestIssue, setupTestBranch, assignIssueToBranch,
// waitForProjectSync); analyze-e2e-impact.test.js derives the same mapping
// from test/e2e/ and fails when the two disagree. e2e_test.go,
// helpers_test.go, fixture_test.go, fixture_literals_test.go and
// cleanup_test.go are shared harness files and test no command of their own. No E2E test runs `filter`.
const E2E_COVERAGE_MAP = {
    board: ['test/e2e/board_test.go'],
    branch: ['test/e2e/board_test.go', 'test/e2e/branch_test.go', 'test/e2e/filter_test.go', 'test/e2e/view_test.go', 'test/e2e/workflow_test.go'],
    close: ['test/e2e/close_test.go'],
    comment: ['test/e2e/comment_test.go'],
    config: ['test/e2e/config_test.go'],
    create: ['test/e2e/board_test.go', 'test/e2e/branch_test.go', 'test/e2e/close_test.go', 'test/e2e/comment_test.go', 'test/e2e/control_chars_test.go', 'test/e2e/filter_test.go', 'test/e2e/org_test.go', 'test/e2e/view_test.go', 'test/e2e/workflow_test.go'],
    edit: ['test/e2e/board_test.go', 'test/e2e/close_test.go', 'test/e2e/workflow_test.go'],
    field: ['test/e2e/org_test.go'],
    init: ['test/e2e/init_test.go', 'test/e2e/org_test.go'],
    label: ['test/e2e/label_test.go'],
    list: ['test/e2e/branch_test.go', 'test/e2e/control_chars_test.go', 'test/e2e/filter_test.go'],
    move: ['test/e2e/board_test.go', 'test/e2e/branch_test.go', 'test/e2e/filter_test.go', 'test/e2e/org_test.go', 'test/e2e/view_test.go', 'test/e2e/workflow_test.go'],
    sub: ['test/e2e/workflow_test.go'],
    view: ['test/e2e/control_chars_test.go', 'test/e2e/org_test.go', 'test/e2e/view_test.go', 'test/e2e/workflow_test.go'],
};

// Shared cmd/ sources (#1015): flat cmd/<stem>.go files that define no command
// of their own. Every command runs through them, so a change to one selects
// every mapped E2E test file and is never reported as an uncovered command.
// analyze-e2e-impact.test.js derives the same set from the commands root.go
// registers and fails when the two disagree.
const SHARED_CMD_SOURCES = [
    'assignee',
    'fieldnames',
    'integrity_check',
    'partial_failures',
    'repo_resolve',
    'root',
    'validation',
];

/**
 * The stem of a cmd/ Go source file (cmd/<stem>.go), or null for any other
 * path and for a Go test file: a unit test change does not change the binary
 * the E2E tests run.
 */
function cmdSourceStem(file) {
    const match = file.match(/^cmd\/([^/]+)\.go$/);
    if (!match || match[1].endsWith('_test')) return null;
    return match[1];
}

/**
 * The command a changed file belongs to: <name> for cmd/<name>.go or
 * cmd/<name>_*.go when <name> is in the coverage map, otherwise null.
 */
function commandForFile(file) {
    const base = cmdSourceStem(file);
    if (!base) return null;
    return Object.keys(E2E_COVERAGE_MAP)
        .find(name => base === name || base.startsWith(name + '_')) || null;
}

/** True when file is a shared cmd/ source (SHARED_CMD_SOURCES). */
function isSharedCmdSource(file) {
    return SHARED_CMD_SOURCES.includes(cmdSourceStem(file));
}

/** The E2E test files and commands the changed files select. */
function selectImpactedTests(changedFiles) {
    const impactedTests = new Set();
    const changedCommands = new Set();
    const changedSharedSources = new Set();
    for (const file of changedFiles) {
        if (isSharedCmdSource(file)) {
            changedSharedSources.add(cmdSourceStem(file));
            Object.values(E2E_COVERAGE_MAP).flat().forEach(t => impactedTests.add(t));
            continue;
        }
        const name = commandForFile(file);
        if (!name) continue;
        changedCommands.add(name);
        E2E_COVERAGE_MAP[name].forEach(t => impactedTests.add(t));
    }
    return {
        impactedTests: Array.from(impactedTests),
        changedCommands: Array.from(changedCommands),
        changedSharedSources: Array.from(changedSharedSources),
    };
}

function main() {
    const baseRef = process.argv[2] || 'main';

    try {
        // Get list of changed files since base ref
        const changedFiles = getChangedFiles(baseRef);

        // Analyze which E2E tests are impacted
        const { impactedTests, changedCommands, changedSharedSources } = selectImpactedTests(changedFiles);

        // Check for new commands without tests
        const newCommandsWithoutTests = findNewCommandsWithoutTests(changedFiles);

        // Generate recommendation
        const recommendation = generateRecommendation(
            impactedTests.length,
            newCommandsWithoutTests.length,
            changedCommands,
            changedSharedSources
        );

        const result = {
            success: true,
            impactedTests,
            changedCommands,
            changedSharedSources,
            newCommandsWithoutTests,
            recommendation,
            data: {
                baseRef,
                changedFilesCount: changedFiles.length,
                impactedTestsCount: impactedTests.length
            }
        };

        console.log(JSON.stringify(result, null, 2));

    } catch (err) {
        console.log(JSON.stringify({
            success: false,
            message: `E2E impact analysis failed: ${err.message}`,
            impactedTests: [],
            newCommandsWithoutTests: [],
            recommendation: 'Unable to analyze impact. Review all E2E tests manually.'
        }));
        process.exit(1);
    }
}

function getChangedFiles(baseRef) {
    try {
        const output = execSync(`git diff --name-only ${baseRef}...HEAD`, {
            encoding: 'utf8',
            stdio: ['pipe', 'pipe', 'pipe']
        });
        return output.trim().split('\n').filter(Boolean);
    } catch {
        // Fallback: compare to main directly
        try {
            const output = execSync(`git diff --name-only ${baseRef}`, {
                encoding: 'utf8',
                stdio: ['pipe', 'pipe', 'pipe']
            });
            return output.trim().split('\n').filter(Boolean);
        } catch {
            return [];
        }
    }
}

/**
 * Changed command source files (cmd/<name>.go, not a Go test file) that no
 * coverage-map command covers, named by file stem.
 */
function findNewCommandsWithoutTests(changedFiles) {
    const newCommands = [];
    for (const file of changedFiles) {
        const stem = cmdSourceStem(file);
        if (!stem || commandForFile(file) || isSharedCmdSource(file)) continue;
        if (!newCommands.includes(stem)) {
            newCommands.push(stem);
        }
    }
    return newCommands;
}

function generateRecommendation(impactedCount, newCommandsCount, changedCommands, changedSharedSources = []) {
    const parts = [];

    if (impactedCount === 0 && newCommandsCount === 0) {
        return 'No E2E test impact detected. Changes do not affect tested commands.';
    }

    if (impactedCount > 0) {
        const changed = [];
        if (changedCommands.length > 0) changed.push(`Changed commands: ${changedCommands.join(', ')}.`);
        if (changedSharedSources.length > 0) changed.push(`Changed shared cmd source(s): ${changedSharedSources.join(', ')}.`);
        parts.push([`Run E2E tests for ${impactedCount} impacted test file(s).`, ...changed].join(' '));
    }

    if (newCommandsCount > 0) {
        parts.push(`WARNING: ${newCommandsCount} command(s) modified without E2E test coverage.`);
    }

    return parts.join(' ');
}

if (require.main === module) {
    main();
}

module.exports = { E2E_COVERAGE_MAP, SHARED_CMD_SOURCES, commandForFile, selectImpactedTests, findNewCommandsWithoutTests, generateRecommendation };

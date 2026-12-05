#!/usr/bin/env node
// **Version:** 0.16.0
/**
 * coverage.js - Validate test coverage meets threshold
 *
 * Standalone script that outputs JSON to stdout.
 * Run via: node .claude/scripts/prepare-release/coverage.js
 */

const fs = require('fs');
const path = require('path');
const { execSync } = require('child_process');

// The release coverage gate's threshold, in percent. This is its only
// definition (#904): /prepare-release documents no other, and no config
// file overrides it. ci.yml's "Check coverage threshold" THRESHOLD is a
// separate gate — the lower floor every push and PR must clear — and is not
// a copy of this one.
const COVERAGE_THRESHOLD = 70;

/**
 * Compute total statement coverage from a Go coverage profile and compare it
 * with COVERAGE_THRESHOLD.
 * @param {string} profileText - contents of a `go test -coverprofile` file
 * @returns {{coverage: number, threshold: number, passed: boolean}}
 */
function evaluateCoverage(profileText) {
    const lines = profileText.split('\n').filter(l => l && !l.startsWith('mode:'));

    let covered = 0, total = 0;

    for (const line of lines) {
        const match = line.match(/(\d+)\.(\d+),(\d+)\.(\d+) (\d+) (\d+)/);
        if (match) {
            const statements = parseInt(match[5]);
            const count = parseInt(match[6]);
            total += statements;
            if (count > 0) covered += statements;
        }
    }

    const coverage = total > 0 ? Math.round((covered / total) * 100 * 10) / 10 : 0;
    return { coverage, threshold: COVERAGE_THRESHOLD, passed: coverage >= COVERAGE_THRESHOLD };
}

async function main() {
    const coveragePath = path.join(process.cwd(), 'coverage.out');

    try {
        // Run tests with coverage if file doesn't exist
        if (!fs.existsSync(coveragePath)) {
            execSync('go test -coverprofile=coverage.out ./...', {
                encoding: 'utf8',
                stdio: 'pipe'
            });
        }

        const result = evaluateCoverage(fs.readFileSync(coveragePath, 'utf8'));
        const { coverage: totalCoverage, threshold } = result;

        if (!result.passed) {
            console.log(JSON.stringify({
                success: false,
                message: `Coverage ${totalCoverage}% is below threshold ${threshold}%`,
                data: result
            }));
            process.exit(1);
        }

        console.log(JSON.stringify({
            success: true,
            message: `Coverage ${totalCoverage}% meets threshold ${threshold}%`,
            data: result
        }));

    } catch (err) {
        console.log(JSON.stringify({
            success: false,
            message: `Coverage analysis failed: ${err.message}`
        }));
        process.exit(1);
    }
}

if (require.main === module) {
    main();
}

module.exports = { COVERAGE_THRESHOLD, evaluateCoverage };

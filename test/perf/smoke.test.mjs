// Run only by perf:smoke after collecting a fresh raw-data report.
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";

// AC: SPEC-0015 AC-05
test("SPEC-0015 smoke measurement", () => {
	assert.ok(process.env.HALVO_PERF_REPORT, "a fresh smoke report is required");
	const report = JSON.parse(
		readFileSync(process.env.HALVO_PERF_REPORT, "utf8"),
	);
	assert.equal(report.profile, "smoke");
	assert.equal(report.gate_numbers, false);
	assert.equal(report.d32.evaluated, false);
	assert.equal(report.d32.passed, false);
	assert.equal(report.runs.length, 1);
	const run = report.runs[0];
	assert.equal(run.variant, "halvod-default");
	assert.equal(run.valid, true);
	assert.equal(run.manifest.profile.repetitions, 1);
	assert.ok(run.manifest.profile.bots <= 2);
	assert.ok(run.manifest.profile.measure_seconds <= 60);
	assert.ok(run.measured_ticks > 0);
	assert.ok(run.healthy_ticks * 100 >= run.measured_ticks * 95);
	assert.ok(run.mspt.count > 0);
	assert.ok(run.velocity_backend_status_ping.count > 0);
	assert.ok(run.client_velocity_backend_keepalive_rtt.count > 0);
	assert.equal(
		run.paper_cgroup.oom_kills +
			run.velocity_cgroup.oom_kills +
			run.docker_oom_kills,
		0,
	);
	assert.ok(
		run.manifest.artifacts.every(
			(a) =>
				![
					"wings",
					"panel",
					"php",
					"mariadb",
					"paper-egg",
					"velocity-egg",
				].includes(a.id),
		),
	);
});

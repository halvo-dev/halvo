// Unit tests of the online suite helpers (node --test, no stack; TASK-0027).
//
// Regression test for the corpus SOURCES.md row format: the File column and
// the Path column both hold a backticked .json name, so a parser that takes
// the first one never finds the upstream path (Velocity is imported by URL
// from it, AC-43).

import assert from "node:assert/strict";
import { join } from "node:path";
import { describe, it } from "node:test";
import {
  CORPUS_DIR,
  findCorpusEgg,
  probeResult,
  scriptAssignments,
  sourcesRow,
  upstreamRawURL,
} from "./online.ts";

const VELOCITY = "pelican-eggs-minecraft--proxy--java--velocity--egg-velocity.json";

describe("SOURCES.md rows", () => {
  it("reads the repository, commit and upstream path columns by header", () => {
    const table = [
      "| File | Repository | Commit | Path | License |",
      "|---|---|---|---|---|",
      "| `a--b--egg-x.json` | https://github.com/pelican-eggs/minecraft | `c6f2262eb351054d1be44d3f6a3a605ae163d682` | `java/x/egg-x.json` | MIT |",
      "| `other.json` | https://github.com/o/r | `0000000000000000000000000000000000000000` | `y.json` | MIT |",
    ].join("\n");
    assert.deepEqual(sourcesRow(table, "a--b--egg-x.json"), {
      repository: "https://github.com/pelican-eggs/minecraft",
      commit: "c6f2262eb351054d1be44d3f6a3a605ae163d682",
      path: "java/x/egg-x.json",
    });
    assert.equal(sourcesRow(table, "egg-x.json"), null, "only an exact File cell matches");
  });

  it("resolves the Velocity corpus egg to its raw upstream URL at the pinned commit", () => {
    const url = upstreamRawURL(join(CORPUS_DIR, VELOCITY));
    assert.match(
      url ?? "",
      /^https:\/\/raw\.githubusercontent\.com\/pelican-eggs\/minecraft\/[0-9a-f]{40}\/.+velocity.+\.json$/,
    );
  });
});

describe("findCorpusEgg", () => {
  it("takes the preferred corpus file when the corpus has several eggs of a name", () => {
    assert.equal(
      findCorpusEgg(/^velocity$/i, "HALVO_E2E_TEST_UNSET", VELOCITY),
      join(CORPUS_DIR, VELOCITY),
    );
    assert.match(findCorpusEgg(/^velocity$/i, "HALVO_E2E_TEST_UNSET"), /velocity/);
  });

  it("refuses a preferred file that is not an egg of that name", () => {
    assert.throws(
      () => findCorpusEgg(/^paper$/i, "HALVO_E2E_TEST_UNSET", VELOCITY),
      /not an egg named/,
    );
  });
});

describe("upstream probes (D58)", () => {
  it("names HTTP 410 an upstream sunset", () => {
    assert.equal(probeResult(410), "HTTP 410 (gone: upstream sunset)");
    assert.equal(probeResult(404), "HTTP 404");
  });

  it("reads a script's literal constants, not computed values", () => {
    assert.deepEqual(
      scriptAssignments("#!/bin/ash\nPROJECT=velocity\n  X=$(curl y)\nJAR=${A}.jar\n"),
      {
        PROJECT: "velocity",
      },
    );
  });
});

import { describe, expect, it } from "vitest";
import { installCommand, publicHost, shellQuote } from "@/features/nodes/install-command";
import { makeUpdateOverview } from "@/mocks/update-fixtures";

const stable = makeUpdateOverview();
const stablePrefix =
  "curl -fsSL https://get.halvo.dev/releases/1.0.0/node.sh | sudo bash -s -- --channel stable --version 1.0.0";

const enroll = {
  token: "halvo_enroll_EXAMPLE-TOKEN_0000",
  command:
    "halvod enroll --panel https://panel.example.com --token halvo_enroll_EXAMPLE-TOKEN_0000",
};

const FP = Array.from({ length: 32 }, (_, i) =>
  (i * 7 + 16).toString(16).toUpperCase().padStart(2, "0"),
).join(":");

describe("installCommand (SPEC-0012 D52, review M2)", () => {
  // TASK-0515 AC-01
  it.each(["1.0.0-beta.1", "1.0.0-rc.1"])("pins the beta-channel release %s", (version) => {
    const release = makeUpdateOverview({
      channel: "beta",
      current: { ...stable.current, version },
    });
    expect(installCommand(enroll, "https://node.example.com", release)).toBe(
      `curl -fsSL https://get.halvo.dev/releases/${version}/node.sh | sudo bash -s -- --channel beta --version ${version} --panel https://panel.example.com --public-host node.example.com`,
    );
  });

  it.each([
    { version: "1.2.3", updateChannel: "beta", publishChannel: "stable" },
    { version: "1.0.0-rc.1", updateChannel: "stable", publishChannel: "beta" },
  ] as const)(
    "uses $publishChannel for $version while the panel checks $updateChannel",
    ({ version, updateChannel, publishChannel }) => {
      const release = makeUpdateOverview({
        channel: updateChannel,
        current: { ...stable.current, version },
      });
      expect(installCommand(enroll, "https://node.example.com", release)).toContain(
        `--channel ${publishChannel} --version ${version}`,
      );
    },
  );

  it("passes the host of the node's public URL as --public-host", () => {
    expect(installCommand(enroll, "https://Node-1.Example.com:8443/", stable)).toBe(
      `${stablePrefix} --panel https://panel.example.com --public-host node-1.example.com`,
    );
    expect(installCommand(enroll, "https://203.0.113.7:8443", stable)).toContain(
      "--public-host 203.0.113.7",
    );
    // An IPv6 literal without brackets, which a shell would glob.
    expect(installCommand(enroll, "https://[2001:db8::7]:8443", stable)).toMatch(
      /--public-host 2001:db8::7$/,
    );
  });

  // TASK-0186 AC-02 (audit J-11): node.sh asks for the token on the
  // terminal; the line never puts it on argv.
  it("never puts the token on the command line", () => {
    const line = installCommand(enroll, "https://node-1.example.com:8443", stable);
    expect(line).not.toBeNull();
    expect(line).not.toContain(enroll.token);
    expect(line).not.toContain("--token");
  });

  // TASK-0186 AC-01 (audit J-02): a self-signed panel is pinned.
  it("pins the panel's self-signed certificate with --fingerprint", () => {
    const pinned = {
      token: enroll.token,
      panel_fingerprint: FP,
      command: `halvod enroll --panel https://203.0.113.10 --fingerprint ${FP} --token ${enroll.token}`,
    };
    expect(installCommand(pinned, "https://203.0.113.20:8443", stable)).toBe(
      `${stablePrefix} --panel https://203.0.113.10 --fingerprint ${FP} --public-host 203.0.113.20`,
    );
    // The pin of the field and of the command must agree and be well-formed.
    expect(
      installCommand({ ...pinned, panel_fingerprint: undefined }, "https://n.example.com", stable),
    ).toBeNull();
    expect(
      installCommand({ ...enroll, panel_fingerprint: FP }, "https://n.example.com", stable),
    ).toBeNull();
    const bad = "AB:CD $(id)";
    expect(
      installCommand(
        {
          ...pinned,
          panel_fingerprint: bad,
          command: `halvod enroll --panel https://p.example.com --fingerprint ${bad} --token t`,
        },
        "https://n.example.com",
        stable,
      ),
    ).toBeNull();
  });

  it("shows no install line when the enroll command or the public URL is not usable", () => {
    expect(
      installCommand(
        { ...enroll, command: "something else" },
        "https://node-1.example.com",
        stable,
      ),
    ).toBeNull();
    expect(installCommand(enroll, "not a url", stable)).toBeNull();
  });

  it("shows no install line for an unversioned development build", () => {
    const development = makeUpdateOverview({
      current: { ...stable.current, version: "0.0.0-dev" },
    });
    expect(installCommand(enroll, "https://node.example.com", development)).toBeNull();
  });

  it("quotes values a shell would read differently", () => {
    expect(shellQuote("https://panel.example.com:8443")).toBe("https://panel.example.com:8443");
    expect(shellQuote("a b")).toBe("'a b'");
    expect(shellQuote("it's")).toBe(`'it'"'"'s'`);
    expect(shellQuote("$(id)")).toBe("'$(id)'");
  });

  it("reads the host as node.sh takes it", () => {
    expect(publicHost("https://[2001:DB8::1]:8443")).toBe("2001:db8::1");
    expect(publicHost("https://node.example.com")).toBe("node.example.com");
    expect(publicHost("::")).toBeNull();
  });
});

// TASK-0216 (audit J-05): on the panel's own server the line ends in --local.
describe("installCommand --local (SPEC-0012 D22)", () => {
  it("appends --local only when asked", () => {
    expect(installCommand(enroll, "https://panel.example.com:8443", stable)).not.toContain(
      "--local",
    );
    expect(installCommand(enroll, "https://panel.example.com:8443", stable, { local: true })).toBe(
      `${stablePrefix} --panel https://panel.example.com --public-host panel.example.com --local`,
    );
  });
});

// D81 is a package-and-version exception, never an SPDX normalization or a
// general grant for packages declaring the ambiguous string "BSD".
export function readAllowedLicenses(markdown) {
  const section = markdown.split(/^## Allowed licenses\s*$/m)[1]?.split(/^## /m)[0];
  if (!section) throw new Error("missing Allowed licenses table");
  return section.split("\n").flatMap(line => {
    if (!line.startsWith("|")) return [];
    const firstColumn = line.split("|")[1];
    return [...firstColumn.matchAll(/`([^`]+)`/g)].map(match => match[1]);
  });
}

export function licenseAllowed(key, license, allowed, scope = "shipped") {
  if (license === "BSD") return scope === "non-shipped-tooling" && (key === "vec3@0.1.10" || key === "vec3@0.2.0");
  if (license === "CC0-1.0") return scope === "non-shipped-tooling" && allowed.includes(license);
  return allowed.includes(license);
}

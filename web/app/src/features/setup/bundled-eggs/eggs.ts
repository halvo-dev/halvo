// The default eggs Halvo ships (SPEC-0004 D25): copies of
// internal/panel/eggs/defaults/*.json, so the setup wizard can offer them
// without the egg index (audit J-07). setup-eggs-step.test.tsx proves the
// copies hold the same definitions as the embedded files.
import paper from "@/features/setup/bundled-eggs/paper.json";
import vanilla from "@/features/setup/bundled-eggs/vanilla.json";
import velocity from "@/features/setup/bundled-eggs/velocity.json";

export interface BundledEgg {
  /** The file name in internal/panel/eggs/defaults. */
  file: string;
  name: string;
  description: string;
  /** The halvo.egg/v1 source as the import receives it. */
  content: string;
}

function bundled(file: string, definition: { name: string; description: string }): BundledEgg {
  return {
    file,
    name: definition.name,
    description: definition.description,
    content: JSON.stringify(definition, null, 2),
  };
}

export const BUNDLED_EGGS: readonly BundledEgg[] = [
  bundled("paper.json", paper),
  bundled("velocity.json", velocity),
  bundled("vanilla.json", vanilla),
];

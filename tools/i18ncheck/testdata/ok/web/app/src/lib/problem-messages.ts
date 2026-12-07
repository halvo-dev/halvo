import type { MessageDescriptor } from "@lingui/core";
import { msg } from "@lingui/core/macro";

// Error texts.
const messages: Record<string, MessageDescriptor> = {
  not_found: msg`The ${kind} was not found.`,
  // A comment line inside the map.
  backup_limit_reached: msg`The server has reached its backup limit of {limit}.`,
};

export { messages };

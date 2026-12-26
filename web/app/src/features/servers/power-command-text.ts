import { useLingui } from "@lingui/react/macro";
import type { LastCommand } from "@/lib/api";

/** "Last command: Start, accepted by the node." — the one wording for a command and its progress. */
export function useCommandText(): (
  action: LastCommand["action"],
  status: LastCommand["status"],
) => string {
  const { t } = useLingui();
  return (commandAction, commandStatus) => {
    let action: string;
    switch (commandAction) {
      case "start":
        action = t`Start`;
        break;
      case "stop":
        action = t`Stop`;
        break;
      case "create":
        action = t`Create`;
        break;
      case "install":
        action = t`Install`;
        break;
      case "reinstall":
        action = t`Reinstall`;
        break;
      case "restart":
        action = t`Restart`;
        break;
      case "kill":
        action = t`Kill`;
        break;
    }
    let status: string;
    switch (commandStatus) {
      case "pending":
        status = t`waiting to be sent`;
        break;
      case "sent":
        status = t`sent to the node`;
        break;
      case "accepted":
        status = t`accepted by the node`;
        break;
      case "succeeded":
        status = t`succeeded`;
        break;
      case "failed":
        status = t`failed`;
        break;
      case "expired":
        status = t`expired`;
        break;
    }
    return t`Last command: ${action}, ${status}.`;
  };
}

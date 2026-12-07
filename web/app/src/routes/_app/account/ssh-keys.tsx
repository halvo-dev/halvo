import { createFileRoute } from "@tanstack/react-router";
import { AccountSshKeysPage } from "@/features/account/ssh-keys-page";

export const Route = createFileRoute("/_app/account/ssh-keys")({
  component: AccountSshKeysPage,
});

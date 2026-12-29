// Removes a picture a user uploaded (SPEC-0009 D102, moderation; TASK-0601).
// The panel says whether there is one (`has_uploaded_avatar`), also while
// uploads are off and another picture shows. It decides the request
// (admin.users.manage, dominance); the page offers it only to who may change
// the user.
import { useLingui } from "@lingui/react/macro";
import { useQueryClient } from "@tanstack/react-query";
import { useRef, useState } from "react";
import { ConfirmDialog } from "@/components/confirm-dialog";
import { Button } from "@/components/ui/button";
import { SectionCard } from "@/features/account/account-ui";
import { type AdminUser, userKeys } from "@/features/admin-users/user-queries";
import { useRemovalFocus } from "@/lib/action-focus";
import { api, unwrap } from "@/lib/api";
import { failureText } from "@/lib/form-errors";

export function UserPictureSection({ target }: { target: AdminUser }) {
  const { t, i18n } = useLingui();
  const queryClient = useQueryClient();
  const headingRef = useRef<HTMLHeadingElement>(null);
  const removal = useRemovalFocus(headingRef);
  const [removing, setRemoving] = useState(false);
  const [status, setStatus] = useState("");
  const uploaded = target.has_uploaded_avatar === true;
  if (!uploaded && status === "") return null;
  const { username } = target;
  return (
    <SectionCard title={t`Profile picture`} headingRef={headingRef}>
      {uploaded && (
        <div className="flex min-w-0 flex-wrap items-center justify-between gap-3">
          <p className="min-w-0 flex-1 basis-64 text-sm break-words">
            {t`The user has uploaded a picture. Remove it if it does not belong here. While uploads are turned on, the user can upload another one.`}
          </p>
          <Button variant="destructive" onClick={() => setRemoving(true)}>
            {t`Remove the picture`}
          </Button>
        </div>
      )}
      <p role="status" className="text-sm break-words empty:sr-only">
        {status}
      </p>
      <ConfirmDialog
        open={removing}
        onOpenChange={setRemoving}
        title={t`Remove the picture of ${username}?`}
        description={t`The panel deletes the file. The removal is recorded in the activity log.`}
        confirmLabel={t`Remove the picture`}
        pendingLabel={t`Removing…`}
        destructive
        finalFocus={removal.finalFocus}
        onConfirm={async () => {
          try {
            await unwrap(
              api.DELETE("/api/application/users/{user_id}/avatar", {
                params: { path: { user_id: target.id } },
              }),
            );
          } catch (failure) {
            return failureText(i18n, failure, t`The picture could not be removed. Try again.`);
          }
          removal.removed();
          setStatus(t`The picture was removed.`);
          queryClient.setQueryData<AdminUser>(userKeys.detail(target.id), (current) =>
            current === undefined ? current : { ...current, has_uploaded_avatar: false },
          );
          // The detail and the lists have another picture now, or none. The opened
          // key lists stay as they are: every reading of them is recorded.
          void queryClient.invalidateQueries({ queryKey: userKeys.detail(target.id) });
          void queryClient.invalidateQueries({ queryKey: [...userKeys.all, "list"] });
          return undefined;
        }}
      />
    </SectionCard>
  );
}

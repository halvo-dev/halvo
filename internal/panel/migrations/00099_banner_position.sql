-- Unique admin banner positions (SPEC-0013 D14, D31(2); TASK-0123 review
-- F6, coordinator msg_7e6b8119d23f).
--
-- Expand only (01 §4): one constraint. The writer (updateAdminBanners)
-- rewrites the whole list with positions 0..n-1 in list order, so it never
-- writes a duplicate; the previous release does the same and keeps working
-- after a rollback.
--
-- Up first renumbers any existing duplicates deterministically, in the
-- order (position, updated_at, id), so the constraint cannot fail on rows
-- written by hand. Positions are bounded to 0..9 (at most 10 banners); a
-- row beyond the tenth can only exist by hand and is removed together with
-- its dismissals, as updateAdminBanners would remove it.

-- +goose Up
WITH ordered AS (
    SELECT id, row_number() OVER (ORDER BY position, updated_at, id) - 1 AS rn FROM notifications.banners
)
DELETE FROM notifications.dismissals d USING ordered o WHERE d.banner_id = o.id AND o.rn > 9;
WITH ordered AS (
    SELECT id, row_number() OVER (ORDER BY position, updated_at, id) - 1 AS rn FROM notifications.banners
)
DELETE FROM notifications.banners b USING ordered o WHERE b.id = o.id AND o.rn > 9;
WITH ordered AS (
    SELECT id, row_number() OVER (ORDER BY position, updated_at, id) - 1 AS rn FROM notifications.banners
)
UPDATE notifications.banners b SET position = o.rn FROM ordered o WHERE b.id = o.id AND b.position <> o.rn;
ALTER TABLE notifications.banners ADD CONSTRAINT banners_position UNIQUE (position);

-- +goose Down
ALTER TABLE notifications.banners DROP CONSTRAINT banners_position;

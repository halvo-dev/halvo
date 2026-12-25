-- TASK-0546: The TASK-0508 contract extends SPEC-0009 D25's navigation choices.
-- +goose Up
ALTER TABLE auth.account_preferences
    DROP CONSTRAINT account_preferences_navigation_check,
    ADD CONSTRAINT account_preferences_navigation_check CHECK (navigation IN ('sidebar', 'top', 'mixed')),
    ADD COLUMN content_width text CHECK (content_width IN ('default', 'narrow', 'wide', 'full')),
    ADD COLUMN dashboard_layout text CHECK (dashboard_layout IN ('grid', 'table')),
    ADD COLUMN button_style text CHECK (button_style IN ('icon', 'icon_button')),
    ADD COLUMN redirect_to_admin boolean NOT NULL DEFAULT false,
    ADD COLUMN servers_per_page integer CHECK (servers_per_page BETWEEN 1 AND 100),
    ADD COLUMN use_custom_console_font boolean NOT NULL DEFAULT false,
    ADD COLUMN console_font bytea,
    ADD COLUMN console_font_mime text,
    ADD CONSTRAINT account_preferences_console_font_check CHECK (
        (console_font IS NULL AND console_font_mime IS NULL AND NOT use_custom_console_font) OR
        (console_font IS NOT NULL AND octet_length(console_font) BETWEEN 1 AND 1048576 AND
         console_font_mime IS NOT NULL AND console_font_mime IN ('font/ttf', 'font/woff2'))
    );

-- +goose Down
-- Mixed follows the instance default when reverting to the old choices.
UPDATE auth.account_preferences SET navigation = NULL WHERE navigation = 'mixed';
ALTER TABLE auth.account_preferences
    DROP CONSTRAINT account_preferences_navigation_check,
    ADD CONSTRAINT account_preferences_navigation_check CHECK (navigation IN ('sidebar', 'top')),
    DROP CONSTRAINT account_preferences_console_font_check,
    DROP COLUMN console_font_mime,
    DROP COLUMN console_font,
    DROP COLUMN use_custom_console_font,
    DROP COLUMN servers_per_page,
    DROP COLUMN redirect_to_admin,
    DROP COLUMN button_style,
    DROP COLUMN dashboard_layout,
    DROP COLUMN content_width;

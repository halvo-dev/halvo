-- TASK-0672: accounts and mails in every language of Halvo (ADR-0046 §8).
--
-- Expand only (01 §4): two CHECKs accept 30 more values, so the previous
-- release keeps working after a rollback. It reads a language it does not know
-- as none: such an account gets the instance's default language.
--
-- The list is the one of internal/panel/i18n (Locales); a test compares them.

-- +goose Up
ALTER TABLE auth.account_preferences
    DROP CONSTRAINT account_preferences_language_check,
    ADD CONSTRAINT account_preferences_language_check
        CHECK (language IS NULL OR language IN (
            'en', 'de',
            'ar', 'be', 'bg', 'cs', 'da', 'el', 'es', 'fi', 'fr', 'hu', 'id', 'it', 'ja', 'ko', 'lt',
            'nl', 'no', 'pl', 'pt', 'pt-BR', 'ro', 'ru', 'sk', 'sr', 'sv', 'tr', 'uk', 'vi', 'zh-CN', 'zh-TW'));
ALTER TABLE mail.outbox
    DROP CONSTRAINT outbox_locale_check,
    ADD CONSTRAINT outbox_locale_check
        CHECK (locale IN (
            'en', 'de',
            'ar', 'be', 'bg', 'cs', 'da', 'el', 'es', 'fi', 'fr', 'hu', 'id', 'it', 'ja', 'ko', 'lt',
            'nl', 'no', 'pl', 'pt', 'pt-BR', 'ro', 'ru', 'sk', 'sr', 'sv', 'tr', 'uk', 'vi', 'zh-CN', 'zh-TW'));

-- +goose Down
-- The old CHECKs refuse every later change of a row with another language, so
-- those accounts follow the instance's default again and their mails are in
-- English.
UPDATE auth.account_preferences SET language = NULL WHERE language NOT IN ('en', 'de');
UPDATE mail.outbox SET locale = 'en' WHERE locale NOT IN ('en', 'de');
ALTER TABLE auth.account_preferences
    DROP CONSTRAINT account_preferences_language_check,
    ADD CONSTRAINT account_preferences_language_check
        CHECK (language IS NULL OR language IN ('en', 'de'));
ALTER TABLE mail.outbox
    DROP CONSTRAINT outbox_locale_check,
    ADD CONSTRAINT outbox_locale_check
        CHECK (locale IN ('en', 'de'));

-- +goose Up
ALTER TABLE servers.servers ADD COLUMN start_on_completion boolean NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE servers.servers DROP COLUMN start_on_completion;

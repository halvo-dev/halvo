-- TASK-0668: the sweep removes old commands and leases once a minute. It finds
-- them by their age without reading the young ones, which are nearly all, and
-- looks for the commands of each old lease: once to select it and once for each
-- foreign key. Without an index each of these reads a whole table.
-- +goose Up
CREATE INDEX operation_commands_lease ON backups.operation_commands(lease_id);
CREATE INDEX management_commands_lease ON backups.management_commands(lease_id);
CREATE INDEX management_commands_created ON backups.management_commands(created_at);
CREATE INDEX repository_leases_created ON backups.repository_leases(created_at,id);

-- +goose Down
DROP INDEX backups.repository_leases_created;
DROP INDEX backups.management_commands_created;
DROP INDEX backups.management_commands_lease;
DROP INDEX backups.operation_commands_lease;

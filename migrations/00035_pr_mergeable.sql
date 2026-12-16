-- FTR.HMR.DEV-0004: whether the branch of a PR merges cleanly into the default branch.

-- +goose Up
ALTER TABLE pull_requests ADD COLUMN mergeable BOOLEAN;

-- +goose Down
ALTER TABLE pull_requests DROP COLUMN mergeable;

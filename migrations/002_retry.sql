ALTER TABLE jobs ADD COLUMN retry_at timestamptz;
CREATE INDEX notifications_owner_idx ON notifications(owner);

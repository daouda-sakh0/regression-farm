ALTER TABLE regression_progress ADD COLUMN total int NOT NULL DEFAULT 0;
CREATE INDEX job_events_at_idx ON job_events(at);
CREATE INDEX regressions_team_submitted_idx ON regressions(team, submitted_at);

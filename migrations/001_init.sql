CREATE TABLE regressions (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  owner text NOT NULL, team text NOT NULL, tier text NOT NULL, type text NOT NULL,
  idempotency_key text UNIQUE,
  submitted_at timestamptz NOT NULL DEFAULT now(),
  finished_at timestamptz
);
CREATE TABLE jobs (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  regression_id uuid NOT NULL REFERENCES regressions(id),
  test_name text NOT NULL, seed bigint NOT NULL,
  status text NOT NULL DEFAULT 'pending',
  attempt int NOT NULL DEFAULT 1,
  last_cause text,
  updated_at timestamptz NOT NULL DEFAULT now(),
  UNIQUE (regression_id, test_name)
);
CREATE INDEX jobs_status_idx ON jobs(status);
CREATE TABLE job_events (
  id bigserial PRIMARY KEY,
  job_id uuid NOT NULL REFERENCES jobs(id),
  attempt int NOT NULL, type text NOT NULL, cause text,
  exit_code int, detail jsonb NOT NULL DEFAULT '{}',
  at timestamptz NOT NULL DEFAULT now(),
  UNIQUE (job_id, attempt, type)
);
CREATE TABLE license_leases (
  job_id uuid NOT NULL REFERENCES jobs(id), attempt int NOT NULL,
  token text NOT NULL,
  acquired_at timestamptz NOT NULL DEFAULT now(),
  released_at timestamptz,
  PRIMARY KEY (job_id, attempt)
);
CREATE UNIQUE INDEX one_active_lease_per_job ON license_leases(job_id) WHERE released_at IS NULL;
CREATE UNIQUE INDEX one_job_per_active_license ON license_leases(token) WHERE released_at IS NULL;
CREATE TABLE team_shares (team text PRIMARY KEY, nominal_licenses int NOT NULL, borrowing_limit int NOT NULL DEFAULT 0);
INSERT INTO team_shares VALUES ('team-a',7,13),('team-b',7,13),('team-c',6,14);
CREATE TABLE license_snapshots (at timestamptz PRIMARY KEY, total int, in_use int, ours int, desk_estimate int);
CREATE TABLE regression_progress (
  regression_id uuid PRIMARY KEY REFERENCES regressions(id),
  queued int, running int, passed int, failed_design int, flaky int, infra_exhausted int,
  pass_rate numeric, done bool, updated_at timestamptz);
CREATE TABLE notifications (
  id bigserial PRIMARY KEY, owner text, regression_id uuid, job_id uuid, cause text,
  at timestamptz NOT NULL DEFAULT now(), sent bool NOT NULL DEFAULT false);

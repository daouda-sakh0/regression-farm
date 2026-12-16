#!/usr/bin/env python3
"""Generate deploy/monitoring/dashboard.yaml: the "Regression farm" Grafana dashboard as a
ConfigMap the Grafana sidecar picks up. Edit panels here, then run this script."""
import json, os

PROM = {"type": "prometheus", "uid": "prometheus"}
PG = {"type": "grafana-postgresql-datasource", "uid": "farm-postgres"}
panels, y = [], 0
nid = iter(range(1, 1000))


def ts(title, w, h, targets, unit="short", stack=False, desc=""):
    return {"type": "timeseries", "title": title, "description": desc, "datasource": PROM,
            "fieldConfig": {"defaults": {"unit": unit, "custom": {"stacking": {"mode": "normal" if stack else "none"},
                                                                   "fillOpacity": 40 if stack else 10}}, "overrides": []},
            "options": {"legend": {"displayMode": "list", "placement": "bottom"}, "tooltip": {"mode": "multi"}},
            "targets": [{"datasource": PROM, "expr": e, "legendFormat": l, "refId": chr(65 + i)} for i, (e, l) in enumerate(targets)],
            "_w": w, "_h": h}


def stat(title, expr, unit="short", desc="", mappings=None):
    p = {"type": "stat", "title": title, "description": desc, "datasource": PROM,
         "fieldConfig": {"defaults": {"unit": unit, "mappings": mappings or []}, "overrides": []},
         "options": {"reduceOptions": {"calcs": ["lastNotNull"]}, "colorMode": "value", "graphMode": "area"},
         "targets": [{"datasource": PROM, "expr": expr, "refId": "A"}], "_w": 3, "_h": 4}
    return p


def table(title, sql, w, h, desc=""):
    return {"type": "table", "title": title, "description": desc, "datasource": PG,
            "targets": [{"datasource": PG, "format": "table", "rawQuery": True, "editorMode": "code", "rawSql": sql, "refId": "A"}],
            "_w": w, "_h": h}


def row(*ps):
    global y
    x = 0
    for p in ps:
        w, h = p.pop("_w"), p.pop("_h")
        p["gridPos"] = {"x": x, "y": y, "w": w, "h": h}
        p["id"] = next(nid)
        panels.append(p)
        x += w
    y += max(p["gridPos"]["h"] for p in ps)


q = lambda p, metric, by: f'histogram_quantile({p}, sum by (le, {by}) (rate({metric}_bucket[2m])))' if by else \
    f'histogram_quantile({p}, sum by (le) (rate({metric}_bucket[2m])))'

row(stat("Licenses: ours", "farm_license_leases_active", desc="Active leases held by farm jobs."),
    stat("Licenses: desk", "farm_license_desk_estimate", desc="Estimated licenses held outside the farm (median of 3 snapshots)."),
    stat("Licenses: free", "farm_license_pool_total - farm_license_in_use"),
    stat("Utilisation", "farm:license_utilisation:ratio", unit="percentunit"),
    stat("Jobs running", "farm_jobs_running"),
    stat("Jobs queued", "sum(farm_jobs_pending)"),
    stat("Open regressions", "farm_regressions_open"),
    stat("License server", "farm_license_server_healthy",
         mappings=[{"type": "value", "options": {"0": {"text": "PAUSED", "color": "red"}, "1": {"text": "OK", "color": "green"}}}]))
row(ts("License pool: ours vs desk vs free", 12, 8, [
        ("farm_license_leases_active", "ours (farm)"),
        ("farm_license_desk_estimate", "desk (outside farm)"),
        ("clamp_min(farm_license_pool_total - farm_license_in_use, 0)", "free")], stack=True,
       desc="Licenses, not cores, are the scarce resource. Free licenses while work is queued means over-gating."),
    ts("License quota per team (Kueue nominalQuota)", 12, 8, [("farm_license_quota", "{{team}}"),
                                                             ("farm_license_desk_estimate", "desk estimate")],
       desc="The quota adjuster shrinks team quotas as desk use grows, keeping fair-share ratios; 0 while the license server is sick."))
row(ts("Queue wait p50 / p95 by tier (Job created → runner started)", 12, 8, [
        (q(0.5, "farm_queue_wait_seconds", "tier"), "p50 {{tier}}"),
        (q(0.95, "farm_queue_wait_seconds", "tier"), "p95 {{tier}}")], unit="s"),
    ts("Pod startup tax: dispatch latency vs job runtime", 12, 8, [
        (q(0.5, "farm_dispatch_latency_seconds", None), "dispatch latency p50 (admission → started)"),
        (q(0.95, "farm_dispatch_latency_seconds", None), "dispatch latency p95"),
        (q(0.5, "farm_job_runtime_seconds", None), "job runtime p50")], unit="s",
       desc="A 3 s job pays 1-2 s of pod startup: the 'a 5 s job waiting 30 s' problem."))
row(ts("Finished attempts per minute by result", 8, 8, [('sum by (result) (rate(farm_jobs_total[1m])) * 60', "{{result}}")], stack=True),
    ts("Infra failures per minute by cause", 8, 8, [('sum by (cause) (rate(farm_jobs_total{cause=~"infra:.*"}[1m])) * 60', "{{cause}}")], stack=True,
       desc="Classified and retried: engineers never see these as design failures."),
    ts("Retries and give-ups per minute", 8, 8, [
        ('sum by (cause) (rate(farm_retries_total[1m])) * 60', "retry {{cause}}"),
        ('sum by (cause) (rate(farm_infra_exhausted_total[1m])) * 60', "exhausted {{cause}}")]))
row(ts("Regression turnaround p50 / p95 by tier", 12, 8, [
        ('histogram_quantile(0.5, sum by (le, tier) (rate(farm_regression_turnaround_seconds_bucket[15m])))', "p50 {{tier}}"),
        ('histogram_quantile(0.95, sum by (le, tier) (rate(farm_regression_turnaround_seconds_bucket[15m])))', "p95 {{tier}}")], unit="s"),
    ts("Oldest pending regression age by tier", 12, 8, [("farm_oldest_pending_age_seconds", "{{tier}}")], unit="s",
       desc="Nightly work pending longer than STARVATION_AGE is raised one tier."))
row(table("Running regressions", """SELECT left(r.id::text, 8) AS regression, r.team,
  r.tier || CASE WHEN r.boost > 0 THEN ' (aged)' ELSE '' END AS tier, r.type, r.owner,
  p.total, p.queued, p.running, p.passed, p.failed_design, p.flaky, p.infra_exhausted,
  round(100.0 * (p.total - p.queued - p.running) / greatest(p.total, 1), 1) AS "done %",
  extract(epoch FROM now() - r.submitted_at)::int AS "age s"
FROM regressions r JOIN regression_progress p ON p.regression_id = r.id
WHERE r.finished_at IS NULL
ORDER BY CASE r.tier WHEN 'tapeout' THEN 0 WHEN 'critical' THEN 1 WHEN 'development' THEN 2 ELSE 3 END, r.submitted_at""", 24, 8))
row(table("Finished in the last 2 hours", """SELECT left(r.id::text, 8) AS regression, r.team, r.tier, r.type, p.total, p.passed,
  p.failed_design, p.flaky, p.infra_exhausted, round(100 * p.pass_rate, 1) AS "pass %",
  round(extract(epoch FROM r.finished_at - r.submitted_at)::numeric, 1) AS "turnaround s", r.finished_at
FROM regressions r JOIN regression_progress p ON p.regression_id = r.id
WHERE r.finished_at > now() - interval '2 hours' ORDER BY r.finished_at DESC LIMIT 30""", 14, 8),
    ts("farmd loop freshness and event backlog", 10, 8, [
        ("time() - farm_loop_last_run_timestamp", "{{loop}} since last tick"),
        ("farm_event_backlog_age_seconds", "event backlog age")], unit="s"))

dash = {"uid": "regression-farm", "title": "Regression farm", "timezone": "browser", "refresh": "5s",
        "time": {"from": "now-30m", "to": "now"}, "schemaVersion": 39, "tags": ["farm"], "panels": panels}
out = os.path.join(os.path.dirname(__file__), "..", "deploy", "monitoring", "dashboard.yaml")
with open(out, "w") as f:
    f.write("# Generated by scripts/gen-dashboard.py: edit that, not this.\n")
    f.write("apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: regression-farm-dashboard\n  namespace: monitoring\n"
            "  labels: {grafana_dashboard: \"1\"}\ndata:\n  regression-farm.json: |\n")
    for line in json.dumps(dash, indent=1).splitlines():
        f.write("    " + line + "\n")
print("wrote", os.path.normpath(out), len(panels), "panels")

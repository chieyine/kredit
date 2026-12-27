# Monitoring deployment

Deploy the OpenTelemetry Collector on a private network, configure Prometheus
to scrape `/api/v1/ops/metrics/prometheus` with the protected operations
identity, load `prometheus-rules.yaml`, and route `critical` alerts to the
financial-operations on-call path. Alert routing must be exercised in staging;
the repository cannot supply deployment-owned receiver addresses or tokens.

Migration 156 and the matching API collector add open/unassigned financial-review counts, oldest-open review age, and open/oldest delivery-issue gauges. Apply the migration before the new API. Update alert rules after the API rollout; the original metric function is unchanged and the new API combines it with a separate recovery projection. Revert required-metric alert rules when rolling back the API.

Initial escalation thresholds are fifteen minutes without a financial-review owner, one hour for the oldest financial review, and one day for an open delivery issue. These gauges contain no customer references. Follow `docs/runbooks/recovery-operations.md` for ownership and recovery. Verify receiver routing separately; these files do not configure a paging destination.

The collector needs these settings before it starts: `OTLP_RECEIVER_TOKEN` (the bearer token applications send), `OTLP_TLS_CERT_FILE` and `OTLP_TLS_KEY_FILE` for its own listener, and `OBSERVABILITY_OTLP_ENDPOINT` with `OBSERVABILITY_OTLP_TOKEN` for the storage service. `OTLP_LISTEN_ADDRESS` and `OTLP_HEALTH_ADDRESS` default to this machine only; set the first to a private address when applications run elsewhere. Run `otelcol validate --config otel-collector.yaml` with the chosen collector version before deploying; the repository has not been checked against a running collector.

Every alert rule selects `job="kredit-api"` and `environment="production"`. Set both on the scrape job, for example:

```yaml
scrape_configs:
  - job_name: kredit-api
    metrics_path: /api/v1/ops/metrics/prometheus
    static_configs:
      - targets: ["api.example.internal:443"]
        labels: {environment: production}
```

Without these labels `KreditAPIUnavailable` and `KreditFinancialTelemetryMissing` fire; that is intended. Other environments need their own copy of the rules with their own label.

`KreditWorkerUnavailable` uses `kredit_worker_heartbeat_age_seconds`, which the API reads from `app.runtime_process_instances`. The worker writes there every ten seconds. The gauge covers the most recent of all workers, so one of several replicas stopping does not raise it. Deploy the API before these rules, because the gauge is also a required signal.

The API latency percentile covers the last five minutes and is not exported when there were no requests in that time.

These rules and their tests in `phase5-rules.test.yaml` have not been run through `promtool` since this change, because it was not available. The `phase5-production-assurance` workflow runs it. Before loading them run `promtool check rules prometheus-rules.yaml` and `promtool test rules phase5-rules.test.yaml`.

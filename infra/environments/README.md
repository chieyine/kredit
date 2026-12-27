# Deployment environments

This OpenTofu/Terraform root deploys the immutable API, worker, and web images
to a Kubernetes-compatible platform. Managed PostgreSQL, S3-compatible object
storage, provider credentials, keys, and signed approvals are injected through
a pre-created secret; they are deliberately not stored in Terraform state.

Use a protected remote state backend in the environment wrapper, review every
plan, and apply staging before production. The runtime secret must contain the
validated variables documented in `README.md` and the deployment must attach
the monitoring resources in `infra/monitoring`.

## Network policies

Pods in the namespace may only use the connections below. Enforcement needs a
cluster network plugin that supports NetworkPolicy egress.

| Pods | May connect to |
| --- | --- |
| All | DNS in `dns_namespace` |
| `web` | `api` on port 8080 |
| `api`, `worker`, `maintenance` | PostgreSQL, public addresses on HTTPS and the collector port, and `private_egress` |

Public access never includes private, shared or link-local ranges, so instance
metadata at `169.254.169.254` is unreachable. A NetworkPolicy cannot match host
names: these rules do not limit which public HTTPS host is contacted.

| Variable | Default | Set it when |
| --- | --- | --- |
| `postgres_egress_cidrs` | none, required | Always. For example `["10.20.0.0/24"]` for the database subnet. Planning stops until it is set, because the backend would otherwise lose its database. |
| `postgres_port` | `5432` | The database or its pooler uses another port. |
| `monitoring_namespace` | `null` | Prometheus runs in this cluster. It opens `api` 8080 and `worker` 8081 to that namespace, and lets the backend send traces to a collector there. While it is null, an in-cluster Prometheus is blocked and `KreditAPIUnavailable` fires. |
| `private_egress` | `[]` | Storage, a scanner, a provider endpoint or a collector has a private address. For example `[{ cidr = "10.30.0.5/32", ports = [443] }]`. |
| `dns_namespace` | `kube-system` | Cluster DNS runs elsewhere. |
| `dns_egress_cidrs` | `[]` | The cluster uses NodeLocal DNSCache: `["169.254.20.10/32"]`. |

Before the first apply on a running cluster, check these values in staging. The
deny rule is created after the allow rules. Label the pods of a migration or
reconciliation job `component = "maintenance"`; unlabelled pods only get DNS.
Rules see pod addresses and ports, not Service ones, and some plugins ignore
address blocks for destinations inside the cluster.

For the selected Vercel/VPS deployment, use `docs/operations/PRODUCTION-DEPLOYMENT-GUIDE.md`. Compose requires both `.env.production` (deployment database passwords) and `.env.runtime` (application settings). Certificates remain outside version control.

Legal publication metadata is source-controlled and later versions use the website-content publication workflow. Legacy Terraform legal environment values do not change the current pages. Follow `docs/release/go-live-runbook.md` for release evidence and cutover.

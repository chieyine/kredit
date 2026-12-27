locals {
  labels = {
    "app.kubernetes.io/name"        = "kredit"
    "app.kubernetes.io/part-of"     = "kredit"
    "app.kubernetes.io/environment" = var.environment
  }
  common_env = [
    { name = "APP_ENV", value = var.environment },
    { name = "PUBLIC_BASE_URL", value = var.public_base_url },
    { name = "APP_BASE_URL", value = var.public_base_url },
    { name = "OTEL_EXPORTER_OTLP_ENDPOINT", value = var.otel_endpoint }
  ]
  # The port in the collector URL, or the default port of its scheme.
  otel_port = try(
    tonumber(regex("^https?://[^/?#]*:([0-9]+)(?:[/?#]|$)", var.otel_endpoint)[0]),
    startswith(var.otel_endpoint, "http://") ? 80 : 443
  )
  # Provider, object storage and collector hosts have changing addresses, and a
  # NetworkPolicy cannot match host names. Public addresses are therefore allowed
  # on these ports only; everything that is not public is excluded.
  public_egress_ports = distinct([443, local.otel_port])
  public_egress_blocks = {
    "0.0.0.0/0" = [
      "10.0.0.0/8",
      "100.64.0.0/10",
      "127.0.0.0/8",
      "169.254.0.0/16", # instance metadata
      "172.16.0.0/12",
      "192.0.0.0/24",
      "192.168.0.0/16",
      "198.18.0.0/15",
    ]
    "::/0" = [
      "::1/128",
      "64:ff9b::a9fe:0/112", # instance metadata through NAT64
      "fc00::/7",
      "fe80::/10",
    ]
  }
}
resource "kubernetes_namespace_v1" "kredit" {
  metadata {
    name   = "${var.namespace}-${var.environment}"
    labels = local.labels
  }
}
resource "kubernetes_service_account_v1" "api" {
  metadata {
    name      = "api"
    namespace = kubernetes_namespace_v1.kredit.metadata[0].name
    labels    = local.labels
  }
  automount_service_account_token = false
}
resource "kubernetes_service_account_v1" "worker" {
  metadata {
    name      = "worker"
    namespace = kubernetes_namespace_v1.kredit.metadata[0].name
    labels    = local.labels
  }
  automount_service_account_token = false
}
resource "kubernetes_service_account_v1" "web" {
  metadata {
    name      = "web"
    namespace = kubernetes_namespace_v1.kredit.metadata[0].name
    labels    = local.labels
  }
  automount_service_account_token = false
}
resource "kubernetes_deployment_v1" "api" {
  metadata {
    name      = "api"
    namespace = kubernetes_namespace_v1.kredit.metadata[0].name
    labels    = merge(local.labels, { component = "api" })
  }
  spec {
    replicas = var.api_replicas
    selector {
      match_labels = { component = "api" }
    }
    strategy {
      type = "RollingUpdate"
      rolling_update {
        max_unavailable = 0
        max_surge       = 1
      }
    }
    template {
      metadata {
        labels = merge(local.labels, { component = "api" })
      }
      spec {
        service_account_name = kubernetes_service_account_v1.api.metadata[0].name
        security_context {
          run_as_non_root = true
          run_as_user     = 65532
          seccomp_profile {
            type = "RuntimeDefault"
          }
        }
        # Spread copies over nodes and zones when there are enough of them.
        dynamic "topology_spread_constraint" {
          for_each = ["kubernetes.io/hostname", "topology.kubernetes.io/zone"]
          content {
            max_skew           = 1
            topology_key       = topology_spread_constraint.value
            when_unsatisfiable = "ScheduleAnyway"
            label_selector {
              match_labels = { component = "api" }
            }
          }
        }
        container {
          name              = "api"
          image             = var.api_image
          image_pull_policy = var.image_pull_policy
          dynamic "env" {
            for_each = local.common_env
            content {
              name  = env.value.name
              value = env.value.value
            }
          }
          env_from {
            secret_ref {
              name = var.runtime_secret_name
            }
          }
          port {
            name           = "http"
            container_port = 8080
          }
          # Allows a slow start without weakening the liveness check.
          startup_probe {
            http_get {
              path = "/healthz"
              port = "http"
            }
            period_seconds    = 5
            failure_threshold = 24
          }
          readiness_probe {
            http_get {
              path = "/readyz"
              port = "http"
            }
          }
          liveness_probe {
            http_get {
              path = "/healthz"
              port = "http"
            }
          }
          resources {
            requests = { cpu = "200m", memory = "256Mi" }
            limits   = { cpu = "1", memory = "512Mi" }
          }
          security_context {
            allow_privilege_escalation = false
            read_only_root_filesystem  = true
            capabilities {
              drop = ["ALL"]
            }
          }
        }
        termination_grace_period_seconds = 30
      }
    }
  }
  # The autoscaler owns the number of copies; an apply must not undo it.
  lifecycle {
    ignore_changes = [spec[0].replicas]
  }
}
resource "kubernetes_deployment_v1" "worker" {
  metadata {
    name      = "worker"
    namespace = kubernetes_namespace_v1.kredit.metadata[0].name
    labels    = merge(local.labels, { component = "worker" })
  }
  spec {
    replicas = var.worker_replicas
    selector {
      match_labels = { component = "worker" }
    }
    template {
      metadata {
        labels = merge(local.labels, { component = "worker" })
      }
      spec {
        service_account_name = kubernetes_service_account_v1.worker.metadata[0].name
        security_context {
          run_as_non_root = true
          run_as_user     = 65532
          seccomp_profile {
            type = "RuntimeDefault"
          }
        }
        # Spread copies over nodes and zones when there are enough of them.
        dynamic "topology_spread_constraint" {
          for_each = ["kubernetes.io/hostname", "topology.kubernetes.io/zone"]
          content {
            max_skew           = 1
            topology_key       = topology_spread_constraint.value
            when_unsatisfiable = "ScheduleAnyway"
            label_selector {
              match_labels = { component = "worker" }
            }
          }
        }
        container {
          name              = "worker"
          image             = var.worker_image
          image_pull_policy = var.image_pull_policy
          dynamic "env" {
            for_each = local.common_env
            content {
              name  = env.value.name
              value = env.value.value
            }
          }
          env_from {
            secret_ref {
              name = coalesce(var.worker_secret_name, var.runtime_secret_name)
            }
          }
          port {
            name           = "health"
            container_port = 8081
          }
          liveness_probe {
            http_get {
              path = "/healthz"
              port = "health"
            }
            initial_delay_seconds = 15
            period_seconds        = 30
          }
          readiness_probe {
            http_get {
              path = "/readyz"
              port = "health"
            }
            initial_delay_seconds = 5
            period_seconds        = 15
          }
          resources {
            requests = { cpu = "200m", memory = "256Mi" }
            limits   = { cpu = "1", memory = "768Mi" }
          }
          security_context {
            allow_privilege_escalation = false
            read_only_root_filesystem  = true
            capabilities {
              drop = ["ALL"]
            }
          }
        }
        termination_grace_period_seconds = 60
      }
    }
  }
}
resource "kubernetes_deployment_v1" "web" {
  metadata {
    name      = "web"
    namespace = kubernetes_namespace_v1.kredit.metadata[0].name
    labels    = merge(local.labels, { component = "web" })
  }
  spec {
    replicas = var.web_replicas
    selector {
      match_labels = { component = "web" }
    }
    strategy {
      type = "RollingUpdate"
      rolling_update {
        max_unavailable = 0
        max_surge       = 1
      }
    }
    template {
      metadata {
        labels = merge(local.labels, { component = "web" })
      }
      spec {
        service_account_name = kubernetes_service_account_v1.web.metadata[0].name
        security_context {
          run_as_non_root = true
          run_as_user     = 1000
          seccomp_profile {
            type = "RuntimeDefault"
          }
        }
        # Spread copies over nodes and zones when there are enough of them.
        dynamic "topology_spread_constraint" {
          for_each = ["kubernetes.io/hostname", "topology.kubernetes.io/zone"]
          content {
            max_skew           = 1
            topology_key       = topology_spread_constraint.value
            when_unsatisfiable = "ScheduleAnyway"
            label_selector {
              match_labels = { component = "web" }
            }
          }
        }
        container {
          name              = "web"
          image             = var.web_image
          image_pull_policy = var.image_pull_policy
          port {
            name           = "http"
            container_port = 3000
          }
          env {
            name  = "ORIGIN"
            value = var.public_base_url
          }
          env {
            name  = "APP_ENV"
            value = var.environment
          }
          # Without this every visitor is signed with the ingress address and
          # shares one rate limit.
          env {
            name  = "ADDRESS_HEADER"
            value = var.visitor_address_header
          }
          env {
            name = "FRONTEND_PROXY_SIGNING_KEY"
            value_from {
              secret_key_ref {
                name = var.runtime_secret_name
                key  = "FRONTEND_PROXY_SIGNING_KEY"
              }
            }
          }
          env {
            name  = "API_INTERNAL_URL"
            value = "http://api:8080"
          }
          readiness_probe {
            http_get {
              path = "/healthz"
              port = "http"
            }
            initial_delay_seconds = 5
            period_seconds        = 15
          }
          liveness_probe {
            http_get {
              path = "/healthz"
              port = "http"
            }
            initial_delay_seconds = 20
            period_seconds        = 30
          }
          resources {
            requests = { cpu = "100m", memory = "128Mi" }
            limits   = { cpu = "500m", memory = "384Mi" }
          }
          security_context {
            allow_privilege_escalation = false
            read_only_root_filesystem  = true
            capabilities {
              drop = ["ALL"]
            }
          }
        }
        termination_grace_period_seconds = 30
      }
    }
  }
}
resource "kubernetes_service_v1" "api" {
  metadata {
    name      = "api"
    namespace = kubernetes_namespace_v1.kredit.metadata[0].name
  }
  spec {
    selector = { component = "api" }
    port {
      name        = "http"
      port        = 8080
      target_port = "http"
    }
  }
}
resource "kubernetes_service_v1" "web" {
  metadata {
    name      = "web"
    namespace = kubernetes_namespace_v1.kredit.metadata[0].name
  }
  spec {
    selector = { component = "web" }
    port {
      name        = "http"
      port        = 80
      target_port = "http"
    }
  }
}
resource "kubernetes_ingress_v1" "web" {
  metadata {
    name      = "web"
    namespace = kubernetes_namespace_v1.kredit.metadata[0].name
    annotations = {
      "nginx.ingress.kubernetes.io/proxy-body-size" = "6m"
    }
  }
  spec {
    # spec.ingressClassName replaces the kubernetes.io/ingress.class
    # annotation, deprecated since Kubernetes 1.18.
    ingress_class_name = var.ingress_class
    tls {
      hosts       = [var.host]
      secret_name = var.tls_secret_name
    }
    rule {
      host = var.host
      http {
        path {
          path      = "/"
          path_type = "Prefix"
          backend {
            service {
              name = kubernetes_service_v1.web.metadata[0].name
              port {
                number = 80
              }
            }
          }
        }
      }
    }
  }
}
resource "kubernetes_horizontal_pod_autoscaler_v2" "api" {
  metadata {
    name      = "api"
    namespace = kubernetes_namespace_v1.kredit.metadata[0].name
  }
  spec {
    min_replicas = var.api_replicas
    max_replicas = 10
    scale_target_ref {
      api_version = "apps/v1"
      kind        = "Deployment"
      name        = kubernetes_deployment_v1.api.metadata[0].name
    }
    metric {
      type = "Resource"
      resource {
        name = "cpu"
        target {
          type                = "Utilization"
          average_utilization = 70
        }
      }
    }
  }
}
resource "kubernetes_pod_disruption_budget_v1" "api" {
  metadata {
    name      = "api"
    namespace = kubernetes_namespace_v1.kredit.metadata[0].name
  }
  spec {
    min_available = "50%"
    selector {
      match_labels = { component = "api" }
    }
  }
}
resource "kubernetes_pod_disruption_budget_v1" "web" {
  metadata {
    name      = "web"
    namespace = kubernetes_namespace_v1.kredit.metadata[0].name
  }
  spec {
    min_available = "50%"
    selector {
      match_labels = { component = "web" }
    }
  }
}
# With a single worker this would stop its node from ever being drained.
resource "kubernetes_pod_disruption_budget_v1" "worker" {
  count = var.worker_replicas > 1 ? 1 : 0
  metadata {
    name      = "worker"
    namespace = kubernetes_namespace_v1.kredit.metadata[0].name
  }
  spec {
    max_unavailable = "1"
    selector {
      match_labels = { component = "worker" }
    }
  }
}
resource "kubernetes_network_policy_v1" "default_deny" {
  metadata {
    name      = "default-deny-ingress"
    namespace = kubernetes_namespace_v1.kredit.metadata[0].name
  }
  spec {
    pod_selector {
    }
    policy_types = ["Ingress"]
  }
}
resource "kubernetes_network_policy_v1" "api_from_web" {
  metadata {
    name      = "api-from-web"
    namespace = kubernetes_namespace_v1.kredit.metadata[0].name
  }
  spec {
    pod_selector {
      match_labels = { component = "api" }
    }
    ingress {
      from {
        pod_selector {
          match_labels = { component = "web" }
        }
      }
      ports {
        protocol = "TCP"
        port     = "8080"
      }
    }
    policy_types = ["Ingress"]
  }
}
resource "kubernetes_network_policy_v1" "web_from_ingress" {
  metadata {
    name      = "web-from-ingress"
    namespace = kubernetes_namespace_v1.kredit.metadata[0].name
  }
  spec {
    pod_selector {
      match_labels = { component = "web" }
    }
    ingress {
      from {
        namespace_selector {
          match_labels = { "kubernetes.io/metadata.name" = var.ingress_namespace }
        }
      }
      ports {
        protocol = "TCP"
        port     = "http"
      }
    }
    policy_types = ["Ingress"]
  }
}
resource "kubernetes_network_policy_v1" "metrics_from_monitoring" {
  count = var.monitoring_namespace == null ? 0 : 1
  metadata {
    name      = "metrics-from-monitoring"
    namespace = kubernetes_namespace_v1.kredit.metadata[0].name
  }
  spec {
    pod_selector {
      match_labels = { component = "api" }
    }
    ingress {
      from {
        namespace_selector {
          match_labels = { "kubernetes.io/metadata.name" = var.monitoring_namespace }
        }
      }
      ports {
        protocol = "TCP"
        port     = "8080"
      }
    }
    policy_types = ["Ingress"]
  }
}
resource "kubernetes_network_policy_v1" "worker_health_from_monitoring" {
  count = var.monitoring_namespace == null ? 0 : 1
  metadata {
    name      = "worker-health-from-monitoring"
    namespace = kubernetes_namespace_v1.kredit.metadata[0].name
  }
  spec {
    pod_selector {
      match_labels = { component = "worker" }
    }
    ingress {
      from {
        namespace_selector {
          match_labels = { "kubernetes.io/metadata.name" = var.monitoring_namespace }
        }
      }
      ports {
        protocol = "TCP"
        port     = "8081"
      }
    }
    policy_types = ["Ingress"]
  }
}
resource "kubernetes_network_policy_v1" "egress_dns" {
  metadata {
    name      = "egress-dns"
    namespace = kubernetes_namespace_v1.kredit.metadata[0].name
  }
  spec {
    pod_selector {
    }
    egress {
      to {
        namespace_selector {
          match_labels = { "kubernetes.io/metadata.name" = var.dns_namespace }
        }
      }
      dynamic "to" {
        for_each = var.dns_egress_cidrs
        content {
          ip_block {
            cidr = to.value
          }
        }
      }
      ports {
        protocol = "UDP"
        port     = "53"
      }
      ports {
        protocol = "TCP"
        port     = "53"
      }
    }
    policy_types = ["Egress"]
  }
}
resource "kubernetes_network_policy_v1" "web_egress" {
  metadata {
    name      = "web-egress"
    namespace = kubernetes_namespace_v1.kredit.metadata[0].name
  }
  spec {
    pod_selector {
      match_labels = { component = "web" }
    }
    egress {
      to {
        pod_selector {
          match_labels = { component = "api" }
        }
      }
      ports {
        protocol = "TCP"
        port     = "8080"
      }
    }
    policy_types = ["Egress"]
  }
}
resource "kubernetes_network_policy_v1" "backend_egress" {
  metadata {
    name      = "backend-egress"
    namespace = kubernetes_namespace_v1.kredit.metadata[0].name
  }
  spec {
    pod_selector {
      match_expressions {
        key      = "component"
        operator = "In"
        # "maintenance" is for one-off migration and reconciliation jobs.
        values = ["api", "worker", "maintenance"]
      }
    }
    # PostgreSQL. An any-address entry still means public addresses only.
    egress {
      dynamic "to" {
        for_each = var.postgres_egress_cidrs
        content {
          ip_block {
            cidr   = to.value
            except = lookup(local.public_egress_blocks, to.value, [])
          }
        }
      }
      ports {
        protocol = "TCP"
        port     = tostring(var.postgres_port)
      }
    }
    egress {
      dynamic "to" {
        for_each = local.public_egress_blocks
        content {
          ip_block {
            cidr   = to.key
            except = to.value
          }
        }
      }
      dynamic "ports" {
        for_each = local.public_egress_ports
        content {
          protocol = "TCP"
          port     = tostring(ports.value)
        }
      }
    }
    # A collector that runs in the monitoring namespace. 4318 is the port its pod
    # listens on when its Service uses another one.
    dynamic "egress" {
      for_each = var.monitoring_namespace == null ? [] : [var.monitoring_namespace]
      content {
        to {
          namespace_selector {
            match_labels = { "kubernetes.io/metadata.name" = egress.value }
          }
        }
        dynamic "ports" {
          for_each = distinct([4318, local.otel_port])
          content {
            protocol = "TCP"
            port     = tostring(ports.value)
          }
        }
      }
    }
    dynamic "egress" {
      for_each = var.private_egress
      content {
        to {
          ip_block {
            cidr = egress.value.cidr
          }
        }
        dynamic "ports" {
          for_each = egress.value.ports
          content {
            protocol = "TCP"
            port     = tostring(ports.value)
          }
        }
      }
    }
    policy_types = ["Egress"]
  }
}
# Applied last, so that running pods never lose egress before it is allowed again.
resource "kubernetes_network_policy_v1" "default_deny_egress" {
  metadata {
    name      = "default-deny-egress"
    namespace = kubernetes_namespace_v1.kredit.metadata[0].name
  }
  spec {
    pod_selector {
    }
    policy_types = ["Egress"]
  }
  depends_on = [
    kubernetes_network_policy_v1.egress_dns,
    kubernetes_network_policy_v1.web_egress,
    kubernetes_network_policy_v1.backend_egress,
  ]
}

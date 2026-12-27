variable "environment" {
  type = string
  validation {
    condition     = contains(["staging", "production"], var.environment)
    error_message = "environment must be staging or production"
  }
}
variable "namespace" {
  type    = string
  default = "kredit"
}
variable "kubeconfig_path" {
  type    = string
  default = null
}
variable "kubeconfig_context" {
  type    = string
  default = null
}
variable "api_image" {
  type        = string
  description = "Image by digest, so that a changed tag cannot alter a release."
  validation {
    condition     = can(regex("@sha256:[a-f0-9]{64}$", var.api_image))
    error_message = "api_image must end in @sha256: and a 64-character digest"
  }
}
variable "worker_image" {
  type        = string
  description = "Image by digest, so that a changed tag cannot alter a release."
  validation {
    condition     = can(regex("@sha256:[a-f0-9]{64}$", var.worker_image))
    error_message = "worker_image must end in @sha256: and a 64-character digest"
  }
}
variable "web_image" {
  type        = string
  description = "Image by digest, so that a changed tag cannot alter a release."
  validation {
    condition     = can(regex("@sha256:[a-f0-9]{64}$", var.web_image))
    error_message = "web_image must end in @sha256: and a 64-character digest"
  }
}
variable "image_pull_policy" {
  type    = string
  default = "IfNotPresent"
  validation {
    condition     = contains(["Always", "IfNotPresent", "Never"], var.image_pull_policy)
    error_message = "image_pull_policy must be Always, IfNotPresent or Never"
  }
}
variable "public_base_url" {
  type = string
  validation {
    condition     = can(regex("^https://[^/?#@ ]+", var.public_base_url))
    error_message = "public_base_url must be an https:// address"
  }
}
variable "api_replicas" {
  type    = number
  default = 2
  validation {
    condition     = var.api_replicas >= (var.environment == "production" ? 2 : 1) && floor(var.api_replicas) == var.api_replicas
    error_message = "api_replicas must be a whole number: at least 2 in production, 1 elsewhere"
  }
}
variable "web_replicas" {
  type    = number
  default = 2
  validation {
    condition     = var.web_replicas >= (var.environment == "production" ? 2 : 1) && floor(var.web_replicas) == var.web_replicas
    error_message = "web_replicas must be a whole number: at least 2 in production, 1 elsewhere"
  }
}
variable "worker_replicas" {
  type    = number
  default = 1
  validation {
    condition     = var.worker_replicas >= 1 && floor(var.worker_replicas) == var.worker_replicas
    error_message = "worker_replicas must be a whole number of at least 1"
  }
}
variable "runtime_secret_name" {
  type        = string
  description = "Pre-created secret containing database, object-store, signing, provider, notification, and approval values."
}
variable "worker_secret_name" {
  type        = string
  default     = null
  description = "Pre-created secret for the worker alone, without the keys only the API uses (session signing, frontend proxy, metrics). Null shares runtime_secret_name."
}
variable "ingress_class" {
  type    = string
  default = "nginx"
}
variable "ingress_namespace" {
  type        = string
  default     = "ingress-nginx"
  description = "Namespace hosting the ingress controller; allowed to reach the web service."
}
variable "tls_secret_name" {
  type = string
}
variable "host" {
  type = string
}
variable "otel_endpoint" {
  type = string
  validation {
    condition     = can(regex("^https://[^/?#@ ]+", var.otel_endpoint))
    error_message = "otel_endpoint must be an https:// address"
  }
}
variable "monitoring_namespace" {
  type        = string
  default     = null
  description = "Namespace running Prometheus and, optionally, the OTLP collector. It may scrape the API (8080) and worker health (8081), and the backend may send it traces. Null allows neither."
  validation {
    condition     = var.monitoring_namespace == null || can(regex("^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$", var.monitoring_namespace))
    error_message = "monitoring_namespace must be null or a valid Kubernetes namespace name"
  }
}
variable "dns_namespace" {
  type        = string
  default     = "kube-system"
  description = "Namespace running the cluster DNS pods."
}
variable "dns_egress_cidrs" {
  type        = list(string)
  default     = []
  nullable    = false
  description = "Extra DNS server addresses, port 53 only. NodeLocal DNSCache normally needs 169.254.20.10/32."
  validation {
    condition     = alltrue([for cidr in var.dns_egress_cidrs : can(cidrhost(cidr, 0))])
    error_message = "dns_egress_cidrs must contain valid CIDR blocks"
  }
}
variable "postgres_egress_cidrs" {
  type        = list(string)
  nullable    = false
  description = "Addresses of the PostgreSQL server or its subnet. Required: egress is denied by default, so the API and worker cannot reach a database that is not listed. Use 0.0.0.0/0 only for a public server without fixed addresses; private and link-local ranges stay excluded."
  validation {
    condition     = length(var.postgres_egress_cidrs) > 0 && alltrue([for cidr in var.postgres_egress_cidrs : can(cidrhost(cidr, 0)) && !startswith(cidr, "169.254.")])
    error_message = "postgres_egress_cidrs must contain at least one valid CIDR block outside 169.254.0.0/16"
  }
}
variable "postgres_port" {
  type        = number
  default     = 5432
  description = "Port of the PostgreSQL server or its connection pooler."
}
variable "private_egress" {
  type = list(object({
    cidr  = string
    ports = list(number)
  }))
  default     = []
  nullable    = false
  description = "Other private destinations for the API and worker, such as internal object storage, a document scanner or a private collector."
  validation {
    # An entry without ports would allow every port.
    condition = alltrue([
      for rule in var.private_egress :
      can(cidrhost(rule.cidr, 0)) && !startswith(rule.cidr, "169.254.") && !endswith(rule.cidr, "/0") && length(rule.ports) > 0
    ])
    error_message = "each private_egress entry needs a valid CIDR block outside 169.254.0.0/16, narrower than /0, and at least one port"
  }
}
variable "visitor_address_header" {
  type        = string
  default     = "X-Real-IP"
  description = "Header in which the ingress puts the visitor address. ingress-nginx always overwrites X-Real-IP; name only a header your ingress overwrites."
  validation {
    condition     = can(regex("^[A-Za-z0-9-]+$", var.visitor_address_header)) && lower(var.visitor_address_header) != "x-forwarded-for"
    error_message = "visitor_address_header must be one header name, and not X-Forwarded-For, which visitors can extend"
  }
}

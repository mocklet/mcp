# mcp.mocklet.io: the remote (streamable HTTP) Mocklet MCP server.
# The gateway in harmockery (deploy/nomad/harmockery.nomad.hcl) finds this service
# by name and proxies mcp.<public_domain> to it.
#
# Vault (KV v2, read through the nomad-workloads role):
#   secret/harmockery/mcp             internal_token, upload_hmac_key
#   secret/harmockery/object_storage  object_storage_{endpoint,bucket,region,access_key,secret_key}
# JWKS is read from the auth internal listener (it serves /.well-known/jwks.json
# next to the token exchange), so key rotation does not depend on the gateway.
# Uploads share the HAR bucket under the mcp-uploads/ prefix; the server's sweeper
# deletes them after MCP_UPLOAD_TTL.
job "mocklet-mcp" {
  datacenters = ["dc1"]
  namespace   = "production"
  type        = "service"

  group "mcp" {
    count = 1

    # Same node as the Mocklet services (APP_NODE_ID in the production CI scope).
    constraint {
      attribute = "${node.unique.id}"
      value     = var.app_node_id
    }

    network {
      mode = "host"
      # Static port on the WireGuard network. The node firewall (wg-guard.nft)
      # must let the gateway node reach it.
      port "http" {
        host_network = "wg"
        static       = 8087
        to           = 8087
      }
      # Prometheus on the monitoring node scrapes /metrics here; the same
      # wg-guard rule that admits the gateway to 8087 covers 8088.
      port "metrics" {
        host_network = "wg"
        static       = 8088
        to           = 8088
      }
    }

    service {
      name     = "mocklet-mcp"
      port     = "http"
      provider = "nomad"

      check {
        name         = "healthz"
        type         = "http"
        path         = "/healthz"
        interval     = "10s"
        timeout      = "2s"
        address_mode = "host"
      }
    }

    update {
      max_parallel     = 1
      min_healthy_time = "10s"
      healthy_deadline = "2m"
      auto_revert      = true
    }

    restart {
      attempts = 3
      interval = "5m"
      delay    = "15s"
      mode     = "delay"
    }

    task "mcp" {
      driver = "docker"
      # Long tool calls and SSE streams get up to a minute to finish on shutdown.
      kill_timeout = "65s"

      vault {
        policies = ["harmockery"]
        role     = "nomad-workloads"
      }

      # The image is in a public registry, so the task needs no registry credentials.
      config {
        image = var.image
        args  = ["--transport", "http"]
        ports = ["http", "metrics"]
      }

      env {
        MCP_LISTEN              = "0.0.0.0:8087"
        MCP_METRICS_LISTEN      = "0.0.0.0:8088"
        MCP_PUBLIC_URL          = "https://mcp.${var.public_domain}/mcp"
        MCP_ALLOWED_HOSTS       = "mcp.${var.public_domain}"
        OAUTH_ISSUER            = "https://auth.${var.public_domain}"
        MCP_PUBLIC              = var.mcp_public
        MCP_ANONYMOUS_DISCOVERY = var.anonymous_discovery
        MCP_TRUSTED_PROXIES     = var.trusted_proxies
        MCP_UPLOAD_STORAGE      = "s3"
        MCP_UPLOAD_PREFIX       = "mcp-uploads/"
        MCP_DOCUMENTATION_URL   = "https://docs.${var.public_domain}/integrations/mcp"
      }

      template {
        data                 = <<-EOT
          {{- $api := nomadService "harmockery-management" }}
          {{- if gt (len $api) 0 }}
          MOCKLET_API_URL=http://{{ (index $api 0).Address }}:{{ (index $api 0).Port }}
          {{- else }}
          MOCKLET_API_URL=https://api.${var.public_domain}
          {{- end }}
          {{- $auth := nomadService "harmockery-auth-internal" }}
          {{- if gt (len $auth) 0 }}
          {{- $authURL := printf "http://%s:%d" (index $auth 0).Address (index $auth 0).Port }}
          MOCKLET_AUTH_INTERNAL_URL={{ $authURL }}
          OAUTH_JWKS_URL={{ $authURL }}/.well-known/jwks.json
          {{- else }}
          MOCKLET_AUTH_INTERNAL_URL=${var.auth_internal_url}
          OAUTH_JWKS_URL=${var.auth_internal_url}/.well-known/jwks.json
          {{- end }}
          {{- $redis := nomadService "harmockery-redis" }}
          {{- if gt (len $redis) 0 }}
          REDIS_ADDR={{ (index $redis 0).Address }}:{{ (index $redis 0).Port }}
          {{- end }}
          {{ with secret "secret/data/harmockery/mcp" }}
          MOCKLET_MCP_INTERNAL_TOKEN={{ .Data.data.internal_token }}
          MCP_UPLOAD_HMAC_KEY={{ .Data.data.upload_hmac_key }}
          {{ end }}
          {{ with secret "secret/data/harmockery/object_storage" }}
          S3_ENDPOINT={{ .Data.data.object_storage_endpoint }}
          S3_BUCKET={{ .Data.data.object_storage_bucket }}
          S3_REGION={{ .Data.data.object_storage_region }}
          S3_ACCESS_KEY_ID={{ .Data.data.object_storage_access_key }}
          S3_SECRET_ACCESS_KEY={{ .Data.data.object_storage_secret_key }}
          {{ end }}
        EOT
        destination          = "secrets/mcp.env"
        env                  = true
        change_mode          = "restart"
        error_on_missing_key = true
      }

      resources {
        cpu        = 200
        memory     = 256
        memory_max = 512
      }
    }
  }
}

variable "image" {
  type        = string
  description = "Container image of the MCP server"
}

variable "app_node_id" {
  type        = string
  description = "Nomad node ID the MCP server runs on"
}

variable "public_domain" {
  type        = string
  default     = "mocklet.io"
  description = "Base domain: the server is mcp.<domain>, the authorization server auth.<domain>"
}

variable "mcp_public" {
  type        = string
  default     = "false"
  description = "true once the endpoint is announced (Registry, docs); false keeps it unlisted"
}

variable "anonymous_discovery" {
  type        = string
  default     = "true"
  description = "true lets clients and directories list tools without a token; tool calls still need one"
}

variable "trusted_proxies" {
  type        = string
  default     = "10.77.0.1/32"
  description = "Gateway addresses whose X-Forwarded-For / X-Real-IP is trusted"
}

variable "auth_internal_url" {
  type        = string
  default     = "http://10.77.0.2:8089"
  description = "Auth internal listener (token exchange), used until it is registered as harmockery-auth-internal"
}

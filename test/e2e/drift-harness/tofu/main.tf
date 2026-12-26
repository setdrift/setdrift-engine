# the OpenTofu app of the drift harness, objects the kubernetes provider manages in sd-tofu
# apps.sh runs tofu apply with config_path and config_context set to the harness's kind cluster

terraform {
  required_providers {
    kubernetes = {
      source  = "hashicorp/kubernetes"
      version = "2.38.0"
    }
  }
}

variable "config_path" {
  type = string
}

variable "config_context" {
  type = string
}

provider "kubernetes" {
  config_path    = var.config_path
  config_context = var.config_context
}

resource "kubernetes_namespace_v1" "tofu" {
  metadata {
    name = "sd-tofu"
  }
}

resource "kubernetes_config_map_v1" "settings" {
  metadata {
    name      = "app-settings"
    namespace = kubernetes_namespace_v1.tofu.metadata[0].name
  }
  data = {
    LOG_LEVEL = "info"
    REGION    = "local"
  }
}

resource "kubernetes_deployment_v1" "web" {
  metadata {
    name      = "web"
    namespace = kubernetes_namespace_v1.tofu.metadata[0].name
    labels = {
      app = "web"
    }
  }
  spec {
    replicas = 1
    selector {
      match_labels = {
        app = "web"
      }
    }
    template {
      metadata {
        labels = {
          app = "web"
        }
      }
      spec {
        container {
          name  = "web"
          image = "public.ecr.aws/nginx/nginx:1.27"
          env_from {
            config_map_ref {
              name = kubernetes_config_map_v1.settings.metadata[0].name
            }
          }
        }
      }
    }
  }
  wait_for_rollout = false
}

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0

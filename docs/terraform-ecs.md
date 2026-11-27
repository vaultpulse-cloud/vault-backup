# Deploy to ECS with Terraform

This example creates a Vault Backup Fargate task definition and single-task ECS service, an ALB target group and listener rule, and a CloudWatch log group. It uses **existing** AWS infrastructure; it is not a complete VPC, database, IAM or ALB module. Read the [ECS guide](ecs.md) first for network, IAM, secrets, TLS and operational requirements.

The example has not been applied to a live AWS account. Review it for your environment and test using non-critical data. AWS resources incur charges.

## Prerequisites

Create these separately, in the same AWS region:

1. A VPC with private subnets, outbound connectivity, and a task security group. The task must reach GitHub, PostgreSQL, storage, the container registry, Secrets Manager and CloudWatch Logs. The ALB security group must reach the task on TCP 8080, and the task must reach PostgreSQL on TCP 5432.
2. An ECS cluster, an HTTPS ALB listener with a certificate for your hostname, and DNS pointing that hostname to the ALB. The listener must permit an additional host-based rule at your chosen unused priority.
3. Persistent PostgreSQL with backups and a database/user for Vault Backup. Choose a verified TLS configuration and ensure any required CA certificate is present in the image.
4. An image built from this repository and pushed to a registry ECS can access.
5. A task execution role with image-pull and CloudWatch Logs permissions, plus permission to read the Secrets Manager secret and decrypt its KMS key when applicable. A separate task role must have any AWS permissions the application needs, such as `sts:AssumeRole` for the configured S3 destination role. The destination role's trust policy must also allow the task role and external ID. Supply valid role ARNs; this example does not create IAM roles or policies.
6. A Secrets Manager secret containing the seven JSON keys in the [ECS configuration section](ecs.md#2-store-configuration-securely), including `DATABASE_URL` and the GitHub App credentials. The example passes only the secret ARN to Terraform; do not put secret values in Terraform files, variables or state.

Fargate requires Internet access for GitHub, usually via NAT in private subnets. Add VPC endpoints where appropriate for AWS services. An Internet-facing webhook also requires inbound access to the ALB. Restrict user access to the application: registration is public and the app currently has no built-in login rate limiting.

## Terraform configuration

Create an **empty, separate infrastructure directory** and save the following as `main.tf`. It does not depend on a Terraform module shipped with this repository. Use a protected remote state backend with locking for shared environments; configure your backend according to your organization's requirements. Even without secret values, Terraform state contains infrastructure details and must be protected.

```hcl
terraform {
  required_version = ">= 1.5.0"

  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = "~> 5.0"
    }
  }
}

variable "region" {
  type = string
}

variable "vpc_id" {
  type = string
}

variable "private_subnet_ids" {
  type = list(string)
}

variable "task_security_group_id" {
  type = string
}

variable "cluster_arn" {
  type = string
}

variable "https_listener_arn" {
  type = string
}

variable "execution_role_arn" {
  type = string
}

variable "task_role_arn" {
  type = string
}

variable "secret_arn" {
  type = string
}

variable "image" {
  type = string
}

variable "hostname" {
  type = string
}

variable "listener_rule_priority" {
  type = number
}

provider "aws" {
  region = var.region
}

locals {
  secret_names = [
    "DATABASE_URL",
    "JWT_SECRET",
    "CREDENTIALS_ENCRYPTION_KEY",
    "GITHUB_APP_ID",
    "GITHUB_APP_SLUG",
    "GITHUB_APP_PRIVATE_KEY",
    "GITHUB_WEBHOOK_SECRET",
  ]
}

resource "aws_cloudwatch_log_group" "app" {
  name              = "/ecs/vault-backup"
  retention_in_days = 30
}

resource "aws_lb_target_group" "app" {
  name        = "vault-backup"
  port        = 8080
  protocol    = "HTTP"
  target_type = "ip"
  vpc_id      = var.vpc_id

  health_check {
    path    = "/api/v1/health"
    matcher = "200"
  }
}

resource "aws_lb_listener_rule" "app" {
  listener_arn = var.https_listener_arn
  priority     = var.listener_rule_priority

  action {
    type             = "forward"
    target_group_arn = aws_lb_target_group.app.arn
  }

  condition {
    host_header {
      values = [var.hostname]
    }
  }
}

resource "aws_ecs_task_definition" "app" {
  family                   = "vault-backup"
  requires_compatibilities = ["FARGATE"]
  network_mode             = "awsvpc"
  cpu                      = "512"
  memory                   = "1024"
  execution_role_arn       = var.execution_role_arn
  task_role_arn            = var.task_role_arn

  container_definitions = jsonencode([{
    name      = "vault-backup"
    image     = var.image
    essential = true
    portMappings = [{
      containerPort = 8080
      protocol      = "tcp"
    }]
    environment = [
      { name = "FRONTEND_URL", value = "https://${var.hostname}" },
      { name = "BACKEND_URL", value = "https://${var.hostname}" },
      { name = "VAULTPULSE_AWS_PRINCIPAL_ARN", value = var.task_role_arn },
    ]
    secrets = [
      for name in local.secret_names : {
        name      = name
        valueFrom = "${var.secret_arn}:${name}::"
      }
    ]
    logConfiguration = {
      logDriver = "awslogs"
      options = {
        awslogs-group         = aws_cloudwatch_log_group.app.name
        awslogs-region        = var.region
        awslogs-stream-prefix = "app"
      }
    }
  }])
}

resource "aws_ecs_service" "app" {
  name                               = "vault-backup"
  cluster                            = var.cluster_arn
  task_definition                    = aws_ecs_task_definition.app.arn
  desired_count                      = 1
  launch_type                        = "FARGATE"
  platform_version                   = "1.4.0"
  deployment_minimum_healthy_percent = 0
  deployment_maximum_percent         = 100
  health_check_grace_period_seconds  = 120

  deployment_circuit_breaker {
    enable   = true
    rollback = true
  }

  network_configuration {
    subnets          = var.private_subnet_ids
    security_groups  = [var.task_security_group_id]
    assign_public_ip = false
  }

  load_balancer {
    target_group_arn = aws_lb_target_group.app.arn
    container_name   = "vault-backup"
    container_port   = 8080
  }

  depends_on = [aws_lb_listener_rule.app]
}

output "url" {
  value = "https://${var.hostname}"
}
```

The fixed names in this example must be unique in the relevant account/region; adjust them if you already have resources with those names. Choose CPU, memory and Fargate ephemeral disk capacity for your repositories and LFS data. See the [Fargate storage documentation](https://docs.aws.amazon.com/AmazonECS/latest/developerguide/fargate-task-storage.html) if the default is insufficient. The image must support the Fargate runtime architecture you select.

For optional SMTP and OAuth settings, add the appropriate names to `local.secret_names` and add those keys to the same Secrets Manager secret; alternatively set genuinely non-secret values in the environment list. Update the execution-role permissions if your configuration references additional secrets. The app reads environment values at startup.

## Plan and deploy

Set the declared variables using your normal Terraform variable-management approach. For example, create a private `terraform.tfvars` in the infrastructure directory, containing **resource identifiers, not credentials**:

```hcl
region                 = "eu-west-1"
vpc_id                 = "vpc-REPLACE"
private_subnet_ids     = ["subnet-REPLACE1", "subnet-REPLACE2"]
task_security_group_id = "sg-REPLACE"
cluster_arn            = "arn:aws:ecs:REGION:ACCOUNT:cluster/REPLACE"
https_listener_arn     = "arn:aws:elasticloadbalancing:REGION:ACCOUNT:listener/app/REPLACE"
execution_role_arn     = "arn:aws:iam::ACCOUNT:role/REPLACE-execution"
task_role_arn          = "arn:aws:iam::ACCOUNT:role/REPLACE-task"
secret_arn             = "arn:aws:secretsmanager:REGION:ACCOUNT:secret:REPLACE"
image                  = "ACCOUNT.dkr.ecr.REGION.amazonaws.com/vault-backup:YOUR-TAG"
hostname               = "backup.example.com"
listener_rule_priority = 100
```

Replace every placeholder, including the complete listener and secret ARNs. Then:

```sh
terraform init
terraform fmt -check
terraform validate
terraform plan -out=tfplan
```

Review the plan, costs and security settings before applying it with `terraform apply tfplan`. Plan files and state may contain sensitive infrastructure information; protect and delete them according to your organization's policy. Do not apply against an existing environment without reviewing resource-name conflicts and the listener rule.

After deployment, check the ECS service, CloudWatch logs, target health and `https://backup.example.com/api/v1/health`. Configure the GitHub App, test the storage destination, then perform and verify a backup and restore. Health checks do not prove recovery works.

Run one task only. The 0%/100% deployment settings allow replacement without deliberately running a second task, so updates have downtime. Secret changes require a new ECS deployment; encryption-key rotation requires a separate data migration and is not automated. Treat database backups, repository archives and the encryption key as independently protected recovery assets.

Do not run `terraform destroy` without reviewing the plan and the impact on application availability and logs. PostgreSQL, secrets, networking and archive storage are outside this example and have separate lifecycles.

## References

- [ECS Fargate and ALB target groups](https://docs.aws.amazon.com/AmazonECS/latest/developerguide/alb.html)
- [ECS Secrets Manager injection](https://docs.aws.amazon.com/AmazonECS/latest/developerguide/secrets-envvar-secrets-manager.html)
- [AWS provider ECS service](https://registry.terraform.io/providers/hashicorp/aws/latest/docs/resources/ecs_service)

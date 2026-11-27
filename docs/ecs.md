# Deploy on Amazon ECS with Fargate

This guide describes a single-task deployment on AWS. It assumes existing networking, PostgreSQL and an HTTPS load balancer; it does not create AWS infrastructure. The application image and chart have been tested locally, but this deployment has **not** been tested in an AWS account. Validate backup and restore with non-critical repositories first. For an example that creates the task definition and service with Terraform, see [Terraform on ECS](terraform-ecs.md).

## Architecture and prerequisites

Use an Application Load Balancer (ALB) with an HTTPS listener and ACM certificate, an ECS Fargate task, PostgreSQL such as RDS, AWS Secrets Manager, and S3 or Azure Blob Storage. Build the image locally and push it to a registry available to ECS; no official image is published yet.

- Use private task and database subnets. Provide outbound access to GitHub, your storage endpoint and, when needed, STS, Secrets Manager, the registry, CloudWatch Logs and SMTP through NAT or appropriate VPC endpoints. GitHub requires Internet access. The ALB must be reachable by GitHub if using webhooks.
- Allow the ALB security group to reach the task on TCP 8080, and allow the task security group to reach PostgreSQL on TCP 5432. Restrict database access to the task. Configure DNS, HTTPS and an ingress policy appropriate for your users.
- Restrict public access to the application. Registration is open and there is no built-in login rate limiting.
- Use a persistent, backed-up database; ECS task disk is ephemeral. Temporary disk must accommodate Git clones, LFS objects and archives. Select Fargate storage and CPU/memory according to the largest workload.
- Use **one task**, with deployment minimum healthy percent **0** and maximum percent **100** for a desired count of one. Deployments cause downtime, but do not deliberately overlap workers or schema migrations. Do not enable service autoscaling or blue/green deployments until concurrency is supported.

## 1. Prepare the image and GitHub App

Build the image using the [Docker quick start](../README.md#quick-start-with-docker-compose) or your CI, then push it to ECR or another registry reachable by ECS. Use a fixed version tag or digest. Set up your GitHub App with the public HTTPS origin and webhook described in the [GitHub App setup](../README.md#github-app-setup).

## 2. Store configuration securely

Create a Secrets Manager secret using your normal secrets-management process. Store these as individual JSON keys: `DATABASE_URL`, `JWT_SECRET`, `CREDENTIALS_ENCRYPTION_KEY`, `GITHUB_APP_ID`, `GITHUB_APP_SLUG`, `GITHUB_APP_PRIVATE_KEY` and `GITHUB_WEBHOOK_SECRET`. The PEM may contain actual newlines or literal `\n` sequences. Generate independent random secrets using the commands in the [main README](../README.md#quick-start-with-docker-compose).

Use a PostgreSQL URI with URL-encoded credentials and TLS. For server identity verification, use `sslmode=verify-full` with a trusted CA. If a custom RDS CA is needed, build a custom image containing the CA and use `sslrootcert` in the URI. Protect the secret, database backups and encryption key; losing the key can make stored credentials unreadable. There is no automated encryption-key rotation.

The ECS **task execution role** needs ECR image-pull and CloudWatch Logs permissions, plus `secretsmanager:GetSecretValue` for the secret and `kms:Decrypt` if a customer-managed KMS key is used. The distinct **task role** supplies application AWS credentials: for S3 assume-role authentication it needs permission to assume the configured destination role, whose trust policy must also allow the task role and the configured external ID. Set `VAULTPULSE_AWS_PRINCIPAL_ARN` to the task role ARN if automatic principal discovery is unsuitable. Azure Blob and S3 access-key authentication use their configured destination credentials instead.

## 3. Configure the task and service

Create a Linux Fargate task definition with `awsvpc` networking, container port **8080**, and an `awslogs` log configuration. Set non-secret environment variables `FRONTEND_URL` and `BACKEND_URL` to the same HTTPS origin, for example `https://backup.example.com`. Add the secret JSON keys above as container **secrets**, not plain environment values. Add optional SMTP or OAuth configuration as required; authenticated SMTP requires STARTTLS.

When referencing individual Secrets Manager JSON keys in ECS, use `secret-arn:JSON_KEY::` and Linux Fargate platform version **1.4.0 or later**. ECS injects values when a task starts; after changing a secret, force a new deployment. Restarting with a different encryption key without migrating encrypted data is not supported.

Create an ALB target group with target type **IP**, HTTP port **8080**, and health check path `/api/v1/health`. Add a listener rule for your hostname. Configure an ECS service using the target group, private subnets, the task security group, desired count one, and the deployment limits above. Disable public IP assignment when using private subnets.

## 4. Verify and operate

Check that the ECS task is running, its target is healthy and its CloudWatch logs have no startup or database errors. Then:

```sh
curl -fsS https://backup.example.com/api/v1/health
```

Register, create a workspace, connect the GitHub App, test storage, and verify a backup and restore. The health endpoint does not test the database or backups. Check GitHub webhook delivery, logs, database backups and storage permissions if anything fails.

Keep PostgreSQL and archive storage backed up separately, including the encryption key. Monitor failed backup jobs and disk exhaustion. Register and deploy a new task definition to update the application; because the deployment replaces the only task, expect downtime and plan around running operations. Review all AWS resources and data retention before removing the service.

## References

- [ECS Application Load Balancers](https://docs.aws.amazon.com/AmazonECS/latest/developerguide/alb.html)
- [Secrets Manager values in ECS](https://docs.aws.amazon.com/AmazonECS/latest/developerguide/secrets-envvar-secrets-manager.html)
- [ECS task execution IAM role](https://docs.aws.amazon.com/AmazonECS/latest/developerguide/task_execution_IAM_role.html)

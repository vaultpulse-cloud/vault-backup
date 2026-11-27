# Deploy on Kubernetes with Helm

This guide deploys one Vault Backup instance using the chart in this repository and an existing PostgreSQL server. The chart has been linted and rendered, but has **not** been tested against a live cluster. Validate the entire backup and restore workflow before relying on it.

## Prerequisites

- `kubectl` access to a cluster and Helm 3.
- An image built from this repository and pushed to a registry reachable by the cluster. There is no published official image yet.
- PostgreSQL reachable from the pod, with a dedicated database and user, TLS, backups and a tested recovery process. The chart does not install PostgreSQL.
- An ingress controller and DNS name, plus a TLS certificate in a Secret in the application's namespace. The chart creates an Ingress, not an ingress controller or certificate.
- A GitHub App configured as described in the [main README](../README.md#github-app-setup), and an S3 bucket or Azure Blob container for archive storage.

For private registries, arrange authentication using your cluster's image-pull configuration; the current chart does not expose an `imagePullSecrets` value. Restrict who can access the application: registration is public, and the application currently has no built-in login rate limiting. This chart runs **one** replica because migrations and background workers are not safe to run concurrently.

## 1. Prepare the namespace and secrets

```sh
kubectl create namespace vault-backup
```

Use your secrets manager or create a Kubernetes Secret named `vault-backup-secrets` in that namespace. The following example reads local files; it avoids putting values in command arguments or Helm values:

```sh
kubectl -n vault-backup create secret generic vault-backup-secrets \
  --from-env-file=/secure/path/vault-backup.env \
  --from-file=GITHUB_APP_PRIVATE_KEY=/secure/path/github-app.pem
```

Protect these files and exclude them from Git. The env file contains `KEY=value` lines **without shell-style quotes**; do not put `GITHUB_APP_PRIVATE_KEY` in it when using `--from-file`. At minimum it must contain `DATABASE_URL`, `JWT_SECRET`, `CREDENTIALS_ENCRYPTION_KEY`, `GITHUB_APP_ID`, `GITHUB_APP_SLUG` and `GITHUB_WEBHOOK_SECRET`. `DATABASE_URL` is a PostgreSQL connection URI; URL-encode special characters in its username or password. Generate the two application keys independently as described in the [quick start](../README.md#quick-start-with-docker-compose). Keep the encryption key unchanged and backed up securely.

Add SMTP and optional OAuth variables to the same Secret if needed; see the [configuration reference](../README.md#configuration). SMTP with STARTTLS is required when using SMTP authentication. Kubernetes Secrets are base64 encoded, not encrypted by default: configure encryption at rest, restrictive RBAC and appropriate secrets-management controls.

The database connection should verify the server certificate. For a private CA, use `sslmode=verify-full` and an `sslrootcert` path available inside the container. Mounting a custom CA is not supported by the current chart; use a custom image containing the CA or provide a separately managed deployment modification. Do not silently downgrade certificate verification.

## 2. Install

Create a TLS Secret using your organization's certificate process. For example, with existing certificate files:

```sh
kubectl -n vault-backup create secret tls vault-backup-tls \
  --cert=/secure/path/tls.crt --key=/secure/path/tls.key
```

Replace the example registry, tag, ingress class and hostname below. The host must resolve to the ingress controller and the certificate must cover that hostname.

```sh
helm upgrade --install vault-backup ./charts/vault-backup \
  --namespace vault-backup \
  --set image.repository=registry.example.com/vault-backup \
  --set image.tag=your-tag \
  --set existingSecret=vault-backup-secrets \
  --set frontendURL=https://backup.example.com \
  --set backendURL=https://backup.example.com \
  --set ingress.enabled=true \
  --set ingress.className=your-ingress-class \
  --set ingress.host=backup.example.com \
  --set ingress.tlsSecretName=vault-backup-tls
```

If your ingress controller requires annotations, a Gateway, or a cloud-specific load balancer configuration, disable the chart's ingress and manage that resource separately; the chart does not expose ingress annotations. Ensure HTTPS reaches the chart Service on port 80. The application listens on port 8080, and the chart probes `/api/v1/health`.

## 3. Verify and operate

```sh
kubectl -n vault-backup rollout status deployment/vault-backup-vault-backup
kubectl -n vault-backup get pods,service,ingress
kubectl -n vault-backup logs deployment/vault-backup-vault-backup
curl -fsS https://backup.example.com/api/v1/health
```

Register, create a workspace, connect the GitHub App, configure storage and perform a backup followed by a restore. The health endpoint only checks HTTP availability, not database or backup readiness. Provision sufficient temporary disk for repository clones, LFS objects and archives; the chart does not set an ephemeral-storage limit.

The application reads Secrets at startup. After updating a Secret, restart the deployment with `kubectl -n vault-backup rollout restart deployment/vault-backup-vault-backup`. Do not replace the encryption key without a credential migration; there is no automated rotation. Back up PostgreSQL and the encryption key independently of your repository archives.

Use `helm upgrade` for image or configuration changes and monitor the rollout. The chart's `Recreate` strategy causes downtime during updates. `helm uninstall vault-backup -n vault-backup` removes chart resources, not externally managed PostgreSQL, Secrets or archive storage; check your own lifecycle policies before removing anything.

## References

- [Kubernetes Secrets](https://kubernetes.io/docs/concepts/configuration/secret/)
- [Kubernetes Ingress](https://kubernetes.io/docs/concepts/services-networking/ingress/)
- [Helm upgrade](https://helm.sh/docs/helm/helm_upgrade/)

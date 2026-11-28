# Project website and GitHub Pages

The public, static project site lives in `website/`; it is separate from the self-hosted application. It contains no backend, login, analytics or secrets. Preview locally from the repository root:

```sh
python3 -m http.server 8000 --directory website
```

Open `http://localhost:8000/`. Stop the preview with Ctrl+C. Links and assets are relative so the site also works under a GitHub Pages project subpath.

## Publishing

The `pages.yml` workflow publishes only `website/` on changes to `main` or when manually dispatched. In the GitHub repository, select **Settings → Pages → Build and deployment → Source → GitHub Actions**. Push the workflow and site to `main`, then check the Actions run and Pages environment. Repository administration permissions and GitHub Pages availability for the repository are required.

## Pointing vaultpulse.cloud to GitHub Pages

**Changing the domain moves web traffic away from its existing service.** Confirm the impact on the current site, API, GitHub App callbacks and integrations before making changes. This static site cannot serve the old API. DNS mail records, including MX, should not be removed as part of this change.

1. Follow [GitHub's domain verification instructions](https://docs.github.com/en/pages/configuring-a-custom-domain-for-your-github-pages-site/verifying-your-custom-domain-for-github-pages) for the `vaultpulse-cloud` organization. Verification helps prevent domain takeover.
2. In **Settings → Pages**, add `vaultpulse.cloud` as the custom domain **before** pointing DNS to GitHub. With the Actions-based workflow, a `CNAME` file in the artifact is not required.
3. At the DNS provider, replace only the conflicting apex web records with GitHub Pages `A` records: `185.199.108.153`, `185.199.109.153`, `185.199.110.153` and `185.199.111.153`. Alternatively use a supported ALIAS/ANAME record pointing at `vaultpulse-cloud.github.io`. Remove conflicting old apex `AAAA` records or configure [GitHub's current IPv6 addresses](https://docs.github.com/en/pages/configuring-a-custom-domain-for-your-github-pages-site/managing-a-custom-domain-for-your-github-pages-site#configuring-an-apex-domain). Avoid wildcard records.
4. Optionally point `www` via CNAME directly to `vaultpulse-cloud.github.io`, not to a repository path. See GitHub's [apex and www instructions](https://docs.github.com/en/pages/configuring-a-custom-domain-for-your-github-pages-site/managing-a-custom-domain-for-your-github-pages-site#configuring-an-apex-domain-and-the-www-subdomain-variant).
5. Once DNS checks and certificate provisioning complete, enable **Enforce HTTPS** in Pages settings. DNS and certificate changes can take up to 24 hours. Verify the site and any remaining services.

Do not store secrets in `website/`: all uploaded Pages files are public. The Pages workflow does not modify DNS or repository settings automatically.

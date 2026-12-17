# runtime-manager docs

## Set up

- [Install](setup/install.md): the Helm chart, the Secret, the first ArgoCD instance and how to verify the image.
- [ArgoCD permissions](setup/argocd.md): the token runtime-manager needs per ArgoCD instance.
- [Login](setup/login.md): browser login with a token or with an OpenID Connect provider, sessions and roles.

## Tutorials

- [Your first addon](tutorials/first-addon.md): onboard a cluster, add an addon, install, upgrade and remove it.

## Concepts

- [Addon catalog](concepts/addon-catalog.md): addons, versions, overlays, values and instances.
- [Clusters](concepts/clusters.md): onboard, adopt a cluster ArgoCD already has, day 2, release, offboard, ArgoCD instances and the delete breaker.
- [Namespaces](concepts/namespaces.md): namespaces with labels and annotations.
- [Git catalog](concepts/git-catalog.md): keep the catalog in a git repository.
- [HTTP catalog](concepts/http-catalog.md): fill the catalog from your own service.
- [Inventories](concepts/inventories.md): take cluster data from your inventory or CMDB.
- [Access providers](concepts/access-providers.md): one-time cluster access for setup.
- [Approval](concepts/approval.md): hold changes until they are approved.
- [Events](concepts/events.md): send changes to a webhook.
- [Import and adopt](concepts/import-and-adopt.md): take over addons that already run, after you adopt the cluster.
- [UI](concepts/ui.md): the web UI and what each role sees.
- [Adapters](concepts/adapters.md): plug in your own systems.

## Reference

- [Configuration](reference/configuration.md): every config key, and the OpenTelemetry env vars.
- [adapter-check](reference/adapter-check.md): test an adapter service that you built.
- Contracts for an adapter service (OpenAPI): [inventory](../api/adapters/inventory.yaml), [access](../api/adapters/access.yaml), [approval](../api/adapters/approval.yaml), [events](../api/adapters/events.yaml), [catalog](../api/adapters/catalog.yaml). Start with [Write an adapter service](concepts/adapters.md#write-an-adapter-service).
- [Upgrading](upgrading.md): the upgrade policy, release notes and release recovery.
- [HTTP API (OpenAPI)](../api/openapi.yaml)
- [Design](design/2026-12-08-runtime-manager-design.md)
- [Logo guide](assets/brand/README.md)

## Contribute

- [Develop the UI](development.md)
- [CONTRIBUTING.md](../CONTRIBUTING.md)

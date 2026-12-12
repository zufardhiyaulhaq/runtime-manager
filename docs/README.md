# runtime-manager docs

## Set up

- [ArgoCD permissions](setup/argocd.md): the token runtime-manager needs per ArgoCD instance.
- [Login](setup/login.md): browser login with an OpenID Connect provider, sessions and roles.

## Concepts

- [Addon catalog](concepts/addon-catalog.md): addons, versions, overlays, values and instances.
- [Clusters](concepts/clusters.md): onboard, day 2, offboard, ArgoCD instances and the delete breaker.
- [Namespaces](concepts/namespaces.md): namespaces with labels and annotations.
- [Git catalog](concepts/git-catalog.md): keep the catalog in a git repository.
- [Inventories](concepts/inventories.md): take cluster data from your inventory or CMDB.
- [Access providers](concepts/access-providers.md): one-time cluster access for setup.
- [Approval](concepts/approval.md): hold changes until they are approved.
- [Events](concepts/events.md): send changes to a webhook.
- [Import and adopt](concepts/import-and-adopt.md): take over addons that already run.
- [UI](concepts/ui.md): the web UI and what each role sees.
- [Adapters](concepts/adapters.md): plug in your own systems.

## Reference

- [HTTP API (OpenAPI)](../api/openapi.yaml)
- [Design](design/2026-12-08-runtime-manager-design.md)
- [Logo guide](assets/brand/README.md)

## Contribute

- [Develop the UI](development.md)
- [CONTRIBUTING.md](../CONTRIBUTING.md)

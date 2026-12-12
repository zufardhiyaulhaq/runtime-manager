# Access providers

An access provider gives runtime-manager the admin kubeconfig of a cluster, for a login that needs one (for example `serviceaccount-token`). A cluster names its provider in `access.provider`. The default is `inline`: the kubeconfig comes in the request, or from `access.kubeconfig_ref`.

Add an `http` provider in the config. `name` is a DNS label, unique, and not `inline`. `token_env` names an env var that holds the bearer token.

```yaml
access_providers:
  - name: vault-kc
    type: http
    url: https://access.example.com/api
    token_env: ACCESS_TOKEN
```

A private build may add its own with `server.WithAccessProvider`. A config entry then names it in `type`. An unknown `type` stops the server at start.

## The http access provider

Your system answers 1 call. When `token_env` is set, it carries `Authorization: Bearer <token>`. The call has a 10 second timeout, and a redirect is not followed.

`POST <url>/kubeconfig`

```json
{"cluster": {"name": "c1", "env": "prod", "provider": "cloud-a", "labels": {"team": "payments"},
 "endpoint": {"server": "https://10.0.0.10:6443", "ca_data": "<base64 PEM>"},
 "access_config": {"kubeconfig_ref": "db://kubeconfigs/c1"}}}
```

The answer is `{"kubeconfig": "<base64>"}`. `404` means there is no kubeconfig for this cluster, and the onboarding fails with `422`. `access_config` is what the cluster stores for access: today only `kubeconfig_ref`, when the onboard request gave one. The request never holds the kubeconfig of the onboard request, the auth config or any login material. The answer is kept in memory, is never stored and is never logged. Any answer other than `2xx` is a failure, and the error names the URL and the status code, never the body. The same protocol is in `api/openapi.yaml` under `x-access-http-protocol`.


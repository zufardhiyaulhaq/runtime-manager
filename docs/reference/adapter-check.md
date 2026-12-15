# adapter-check

`runtime-manager adapter-check` tests a service that you built for runtime-manager, such as an inventory or an approval service. It calls the service in the same way as the server does, and tells you where the service breaks its [contract](../concepts/adapters.md#write-an-adapter-service). It needs no database, no config file and no running server.

Run it against a test instance of your service. Some kinds leave something behind, see [What each kind checks](#what-each-kind-checks).

## Run it

The command is in the runtime-manager binary and in the image. To build the binary from a clone:

```console
go build -o runtime-manager ./cmd/runtime-manager
```

```console
runtime-manager adapter-check inventory --url https://cmdb.example.com/rm --token-env RM_CMDB_TOKEN
runtime-manager adapter-check access    --url https://access.example.com/api --token-env ACCESS_TOKEN --request request.json
runtime-manager adapter-check approval  --url https://approvals.example.com/api --token-env RM_APPROVAL_TOKEN --create-ticket --wait 5m
runtime-manager adapter-check events    --url https://hooks.example.com/rm --secret-env RM_HOOK_SECRET
runtime-manager adapter-check catalog   --url https://catalog.example.com/api --token-env CATALOG_TOKEN
```

The kind comes first, then the flags:

| Flag | Kinds | Meaning |
|---|---|---|
| `--url URL` | all, required | The `url` that you set in the config of runtime-manager. |
| `--token-env NAME` | all except `events` | The name of the environment variable that holds the bearer token. Leave it out when your service wants no token. |
| `--request FILE` | `access`, required | A JSON file with the request body for a cluster that your service knows. See [access](#access). |
| `--secret-env NAME` | `events`, required | The name of the environment variable that holds the secret of the sink. |
| `--create-ticket` | `approval`, required | Allows the check to open one test ticket. |
| `--wait DURATION` | `approval` | How long to wait for a decision on that ticket, for example `5m`. It must be more than 0. Without it, the decision is not checked. |

`--token-env` and `--secret-env` take the name of a variable, not its value. So write `--token-env RM_CMDB_TOKEN` and not `--token-env $RM_CMDB_TOKEN`. The command does not start when the name is empty, or when the variable is not set or is empty.

## The output

Each check writes one line: `PASS`, `FAIL` with the reason, or `SKIP` with the reason. For example, for an inventory with one wrong name:

```
PASS list
FAIL names: cluster "C2": runtime-manager cannot onboard this cluster: a cluster name must be a DNS label
PASS labels
PASS get
PASS not-found
```

A reason such as `/clusters/0/endpoint/server: required` names a place in the answer and the rule of the contract file that it breaks. It does not show the value. `*` stands for a key that the contract does not name.

The output never holds a token, a secret, a kubeconfig or the body of an answer. It can show a name that your service sent, such as the name of a cluster or a `ref`. The name is in quotes, a long one is cut, and a token or a secret in it shows as `***`.

| Exit code | Meaning |
|---|---|
| `0` | No check failed. Read the `SKIP` lines: these checks did not run. |
| `1` | At least one check failed. |
| `2` | The command is wrong, and no check ran. The error says why. It does not repeat what you typed, because that can be a token. |

Ctrl-C ends the run.

These rules are the same for every kind:

- A call has the time limit of the server: 10 seconds, or 1 minute for `catalog`. A slower answer is a `FAIL`.
- Any `2xx` counts as `200`. A missing or another `Content-Type` is not a `FAIL`.
- A redirect is not followed. Your service must answer itself.
- The field names must be exactly the ones of the contract file. `Clusters` in place of `clusters` is a `FAIL`.

## What each kind checks

| Kind | Side effects |
|---|---|
| `inventory` | None. |
| `access` | It gets a real admin kubeconfig. It checks the kubeconfig in memory, drops it, and does not call the cluster. |
| `approval` | It opens one ticket. A service that fails `same-ref` opens 2. The command does not close them. |
| `events` | It sends exactly 4 test events. When the first one is not taken, it sends no other. |
| `catalog` | None. |

### inventory

| Check | Passes when |
|---|---|
| `list` | `GET /clusters` matches the contract, and each endpoint is one that runtime-manager accepts. |
| `names` | Each cluster has a name that is a DNS label, and no name comes twice. runtime-manager cannot onboard a cluster with another name. |
| `labels` | The labels are valid Kubernetes labels. |
| `get` | `GET /clusters/<name>` gives the same cluster as the list. It reads the first 20 clusters of the list. When a cluster changed in between, it reads the list once more. |
| `not-found` | `GET /clusters/adapter-check-missing` answers `404`. |

### access

`--request` is a file with the body that the server sends, for a cluster that your service knows:

```json
{"cluster": {"name": "c1", "env": "prod", "provider": "", "labels": {},
 "endpoint": {"server": "https://10.0.0.10:6443"},
 "access_config": {"kubeconfig_ref": "db://kubeconfigs/c1"}}}
```

`access_config` is optional. The other fields of `cluster` are required, also when they are empty.

| Check | Passes when |
|---|---|
| `request` | The file matches the contract. When it fails, no call is made. |
| `kubeconfig` | `POST /kubeconfig` matches the contract, and runtime-manager can log in with the kubeconfig: it has [inline data only](../concepts/access-providers.md#what-a-kubeconfig-may-hold), a login, and a `server` that starts with `https://`. |
| `not-found` | The same body with the name `adapter-check-missing` and the server `https://adapter-check.invalid` answers `404`. |

`not-found` is a `SKIP` when the file has an `access_config` that is not empty and your service answers with a `2xx`. Your service may then find the kubeconfig by `access_config`, and that is allowed:

```
PASS request
PASS kubeconfig
SKIP not-found: the service answered for an unknown cluster; it may find the kubeconfig by access_config
```

### approval

The ticket has the kind `install`. The `operation_id` is a random UUID, as in a real change. To find the ticket in your service, look for the `cluster` and the `instance` `adapter-check`. The `actor` is `adapter-check` too, `approval_ref` starts with `adapter-check-`, and `summary` says that it is a test. `callback_url` is empty: the callback is not checked.

Your service must take a request for the cluster `adapter-check`, which it does not know. When it refuses it, for example with `404` or `422`, `request` is a `FAIL`. Then let your test instance accept this cluster.

| Check | Passes when |
|---|---|
| `request` | `POST <url>` matches the contract and gives a `ref`. |
| `same-ref` | The same request again gives the same `ref`. |
| `status` | `GET <url>/<ref>` matches the contract and gives a `state`. |
| `decision` | With `--wait`: somebody approves or rejects the ticket in time, and the next call still gives this decision. |

With `--wait 5m`, approve or reject the ticket in your service while the command waits. Both are a `PASS`. The command asks every 5 seconds and stops when there is a decision. This is the output for a service that gives a new `ref` each time, and whose states have other names:

```
PASS request
FAIL same-ref: the same request got another ref: first "T-7", then "T-8"
FAIL status: /state: enum
SKIP decision: needs status
```

### events

The 4 events have the type `adapter.check`, so you can find them by it. Their `id` is a random UUID, as in a real event. Your service can drop them, but it must answer the good ones with a `2xx`.

| Check | Passes when |
|---|---|
| `signed` | An event with a good signature gets a `2xx`. |
| `repeat` | The same event again, with a new timestamp and a new signature, gets a `2xx`. |
| `bad-signature` | An event that is signed with another secret gets any status other than a `2xx`. |
| `old-timestamp` | An event with a timestamp of 10 minutes ago, and a good signature for it, gets any status other than a `2xx`. |

Without an answer, the last 2 are a `FAIL` too. They run only when `signed` passed, because a service that is down also takes no bad event. This is the output for a service that does not look at the signature and the timestamp:

```
PASS signed
PASS repeat
FAIL bad-signature: the service answered 202 to an event with a bad signature, so anybody can send it events
FAIL old-timestamp: the service answered 202 to an event with a timestamp of 10 minutes ago, so an old call can be sent again
```

### catalog

| Check | Passes when |
|---|---|
| `fetch` | `GET /catalog` gives a catalog that runtime-manager can read as a whole. See [When the whole answer fails](../concepts/http-catalog.md#when-the-whole-answer-fails). |
| `files` | Each addon matches the contract and the rules of the catalog. See [When one addon fails](../concepts/http-catalog.md#when-one-addon-fails). |
| `unchanged` | `GET /catalog?since=<revision>` gives the same `revision`. When the catalog changed in between, it asks once more. |

runtime-manager reads each addon, version and overlay as one file, so a reason can name a file and a place in the answer:

```
PASS fetch
FAIL files: addon "ingress", file "versions/4.11.0.yaml": unknown field "colour"; /addons/0/versions/0: properties
PASS unchanged
```

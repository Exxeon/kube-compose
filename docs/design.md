# kube-compose design

Status: Draft
Date: 2026-12-01

## 1. Summary

kube-compose gives Kubernetes a Docker Compose API. A team describes an
application as one `ComposeApp` custom resource whose `spec` **is** a Compose
file: the same field names, nesting and meaning wherever Kubernetes allows it.
The resource lives in git and a GitOps tool (Argo CD or Flux) applies it.

Two components do the work:

1. **kro** turns a `ComposeApp` into Deployments, Services, PVCs, ConfigMaps,
   HTTPRoutes and `Build` resources, through one ResourceGraphDefinition (RGD).
2. **The build controller** (Go) reconciles `Build` resources. It drives a shared
   BuildKit daemon to build images from git at a pinned commit and push them to
   your container registry. It reports the image digest in `status`.

## 2. Goals and non-goals

### Goals

- **Compose first.** A typical `compose.yaml` should apply after small, mechanical
  edits: put it under `spec:`, pin `build.context` to a git commit, quote `cpus`.
  [compatibility.md](compatibility.md) lists every field.
- Fully GitOps: everything is driven from resources in git. No CLI is needed and
  nothing is uploaded from a laptop.
- Reproducible builds: a commit SHA goes in, an image digest comes out.
- Runs on local clusters (kind, k3d, OrbStack), a homelab, shared nonprod EKS
  and production.
- kro is the default way to compose resources. A small Go controller fills the
  gaps kro can't cover.

### Non-goals

- **Full Compose fidelity.** Fields with no Kubernetes meaning are accepted and
  ignored (section 4.4).
- **Startup ordering (`depends_on`).** Services start together and must retry
  their connections (section 5.5).
- **Build contexts from local folders.** Only git sources are supported.
- **Raw Kubernetes passthrough.** Kubernetes-only settings are named fields
  under `x-kube-compose`. There is no "merge this pod spec" escape hatch.
- **Dev-loop features** such as file sync, hot reload and `up --build` from a
  laptop.

## 3. Architecture

```
 git repo (GitOps)
   └── ComposeApp CR ──► Argo CD / Flux ──► API server
                                                │
                      ┌─────────────────────────┴──────────────────────┐
                      ▼                                                ▼
              kro (RGD: ComposeApp)                          build controller (Go)
                      │ creates                                        │ watches Build
      ┌───────┬───────┼─────────┬──────────┬──────────┐                │ drives via gRPC
      ▼       ▼       ▼         ▼          ▼          ▼                ▼
   Build   Deploy-  Service   PVC     ConfigMap   HTTPRoute     buildkitd (shared,
   (CR)    ment                                                 release namespace)
     ▲       ▲                                                         │ git fetch @ SHA
     │       └── image: <host>/<prefix>/<ns>/<app>-<svc>@sha256:…      │ push
     └──────── status.imageRef ◄───────────────────────────────────────┤
                                                                       ▼
                                                    your registry (create on push:
                                                    ECR, Artifact Registry, ACR, GHCR…)
```

Who owns what:

| Component | Owns | Does not own |
|---|---|---|
| kro RGD | Turning a `ComposeApp` into Kubernetes resources, and the status rolled up from them | Running builds |
| Build controller | `Build` lifecycle, BuildKit sessions, git credentials, registry push | Deployments, networking, pull credentials |
| Platform install (Helm chart, section 11) | kro, the RGDs (from values), the controller, buildkitd | The registry and its credentials, Gateway API, StorageClasses, application resources |

## 4. `ComposeApp` API

### 4.1 Example

```yaml
apiVersion: compose.kube-compose.dev/v1alpha1
kind: ComposeApp
metadata:
  name: shop
  namespace: team-a
spec:
  services:
    web:
      build:
        context: https://github.com/acme/shop.git#3f9c2e1d8b7a6c5d4e3f2a1b0c9d8e7f6a5b4c3d:services/web
        dockerfile: Dockerfile
        target: runtime
        args:
          NODE_ENV: production
      entrypoint: ["node"]
      command: ["server.js"]
      environment:
        DB_HOST: db
        DB_PASSWORD_FILE: /run/secrets/db_password
      ports:
        - "80:3000"
      healthcheck:
        test: ["CMD", "curl", "-fsS", "http://localhost:3000/healthz"]
        interval: 10s
        timeout: 2s
        retries: 3
        start_period: 15s
      deploy:
        replicas: 2
        resources:
          limits:       { cpus: "1", memory: 512M }    # Compose units: 512 MiB
          reservations: { cpus: "0.1", memory: 256Mi } # Kubernetes units also work
      volumes:
        - uploads:/data/uploads
      configs:
        - { source: web_config, target: /etc/web/config.yaml }
      secrets:
        - db_password             # -> /run/secrets/db_password, key db_password of Secret `shop`
      depends_on: [db]          # accepted, ignored
      x-kube-compose:
        routes:
          - { port: 80, hostnames: [shop.example.com], path: / }

    db:
      image: postgres:17.2
      environment:
        POSTGRES_PASSWORD_FILE: /run/secrets/db_password
      expose:
        - "5432"
      volumes:
        - pgdata:/var/lib/postgresql/data
      secrets:
        - db_password

  volumes:
    uploads:
      x-kube-compose: { size: 5Gi }
    pgdata:
      x-kube-compose: { size: 20Gi, storage_class: gp3 }

  configs:
    web_config:                   # key web_config of ConfigMap `shop`
      content: |
        featureFlags: { checkout: true }

  secrets:
    db_password:                  # key db_password of Secret `shop` (supplied separately)
      file: ./secrets/db_password.txt   # accepted, ignored

  x-kube-compose:
    gateway:
      parent_ref: { name: shared-gw, namespace: gateway-system }
```

The values for `secrets` live in a Secret named after the app, created by
whatever the platform uses (section 4.6):

```yaml
apiVersion: v1
kind: Secret
metadata: { name: shop, namespace: team-a }
stringData:
  db_password: …
```

### 4.2 Schema rules

The `ComposeApp` schema follows these rules, in order of priority:

1. **Compose first.** Use Compose's field names, nesting and meaning. Depart from
   them only when Kubernetes or kro force it, and record every departure in
   [compatibility.md](compatibility.md).
2. **snake_case,** as in Compose (`start_period`, `stop_grace_period`), including
   inside `x-kube-compose`.
3. **Maps where Compose uses maps:** `services`, `volumes`, `configs`, `secrets`,
   `environment`, `labels`, `build.args`. kro iterates over the sorted keys
   (section 5.2).
4. **One shape per field,** with one exception. Kubernetes schemas can't say "a
   string or an object" (only int-or-string exists). Where Compose accepts
   several shapes, we accept exactly one:
   - the **short syntax** where it can express everything we support (`ports`,
     `expose`, service `volumes`);
   - the **long syntax** where the short one can't (`build`);
   - the **list form** for commands (`command`, `entrypoint`, `healthcheck.test`),
     because a shell string would need shell-style splitting.

   **Exception:** service `secrets`, service `configs` and `build.secrets` accept
   **both** `- name` and `{source, target, mode}`, because both are common in
   real Compose files. Their list items are untyped and validated in CEL
   (section 4.5).
5. **Both unit systems, Compose wins a clash.** Memory accepts Compose suffixes
   (`512m`, `1g`, powers of 1024) and Kubernetes quantities (`512Mi`). A Compose
   suffix is always read the Compose way, so `512m` is 512 MiB, not Kubernetes'
   0.512 bytes. Durations accept Compose strings (`1m30s`) or integer seconds.
6. **Unsupported fields are ignored, unsupported values are rejected.** Every
   Compose field is declared in the schema. Fields without a Kubernetes meaning
   (`depends_on`, `networks`, `privileged`…) are accepted and have no effect.
   Supported fields with unsupported values (a bind mount, a branch instead of
   a commit) fail validation. Non-Compose fields (typos) are rejected.
7. **Kubernetes-only settings live under `x-kube-compose`,** at the top level and
   on services, volumes, configs and secrets, using Compose's own extension
   convention. Other `x-*` keys are allowed and ignored, so YAML anchors work.
8. **Document every difference twice:** in the compatibility matrix, and in the
   CRD field `description` so `kubectl explain` shows it.

### 4.3 How the main fields map

The full field-by-field list is in [compatibility.md](compatibility.md).

| `ComposeApp` field | Kubernetes resource | Notes |
|---|---|---|
| `services.<name>` | Deployment `<app>-<name>` | Label `kube-compose.dev/service=<name>` |
| `services.<name>.image` | container `image` | Ignored when `build` is set |
| `services.<name>.build` | `Build` `<app>-<name>` | The Deployment image comes from `Build.status.imageRef` |
| `ports`, `expose` | Service `<name>` (ClusterIP) | Named after the service, so `db:5432` resolves as in Compose |
| `entrypoint` / `command` | container `command` / `args` | Same meaning as Compose: `entrypoint` replaces ENTRYPOINT, `command` replaces CMD |
| `healthcheck` | `readinessProbe` (+ `startupProbe` for `start_period`) | Readiness only: Docker doesn't restart unhealthy containers either |
| `environment` | `env` | Plain values only. Secrets are files, as in Compose |
| `deploy.replicas` | `replicas` | |
| `deploy.resources.limits` / `.reservations` | `resources.limits` / `.requests` | Units converted (rule 5) |
| service `volumes` | `volumeMounts` + PVC or `emptyDir` | A Deployment with a RWO volume uses strategy `Recreate` |
| service `configs` | Key of ConfigMap `<app>`, mounted at `/<name>` or `target` | Section 4.6 |
| service `secrets` | Key of Secret `<app>`, mounted at `/run/secrets/<name>` or `target` | Section 4.6 |
| `x-kube-compose.routes` | HTTPRoute | Requires top-level `x-kube-compose.gateway.parent_ref` |
| top-level `volumes` | PVC `<app>-<name>`, or an existing one with `external: true` | |
| top-level `configs` | Keys of ConfigMap `<app>`. Inline `content` is written by kube-compose | Section 4.6 |
| top-level `secrets` | Keys of Secret `<app>`, supplied by the platform | Section 4.6. Values never go in git |

**Service DNS:** the Kubernetes Service is named exactly after the Compose
service, so connection strings work unchanged. The cost: two `ComposeApp`s in
one namespace must not share service names, and nothing in a CRD can enforce
that across objects (section 12).

### 4.4 Forced departures from Compose

Rule 1 says we only depart where forced. These are the forced cases:

| Compose | kube-compose | What forces it |
|---|---|---|
| Fields accept several shapes | One shape per field (rule 4) | Kubernetes schemas have no "string or object" type |
| `cpus: 0.5` (number) | `cpus: "0.5"` (quoted) | Same: a field can't be a number and a string (`"500m"`) |
| Service names allow `A-Z`, `_`, `.` | `^[a-z]([-a-z0-9]*[a-z0-9])?$` | Kubernetes object names |
| `build.context: ./dir` | Git URL pinned to a 40-character commit SHA | The cluster can't read laptops. Pinning keeps GitOps reproducible |
| Bind mounts (`./x:/y`) | Rejected | No host filesystem |
| `ports: "8080:3000"` publishes on the host | Becomes Service port 8080 → container 3000 | No host ports. External traffic goes through `x-kube-compose.routes` |
| `secrets` / `configs` from `file`, `environment` or `external` | Values come from Secret / ConfigMap `<app>`. The source fields are ignored | No filesystem or shell environment, and secret values can't go in git |
| `healthcheck` | Readiness probe, never a restart | Closest Kubernetes match to Docker's behaviour |
| `depends_on`, `networks`, `privileged`, … | Ignored | kro can't order collection items. The rest is unsafe or meaningless on Kubernetes |
| Top-level `name` | `metadata.name` | Kubernetes object identity |

### 4.5 Declaring ignored fields

Rule 6 needs every Compose field in the schema, including ignored ones whose
Compose shape varies (`depends_on` is a list *or* a map; so are `networks` and
`ulimits`). A structural CRD can only accept "any shape" for a field marked
`x-kubernetes-preserve-unknown-fields` with no type. **Unverified:** whether
kro's SimpleSchema can declare such a field. If it can't:

- **Fallback A:** declare ignored fields in their most common shape (e.g.
  `depends_on` as a list), so the other shape is rejected. List these in the
  compatibility matrix.
- **Fallback B:** generate the CRD's OpenAPI schema ourselves and use the RGD
  only for resources. kro doesn't document a way to supply an external schema,
  so this would need upstream support or a different composition engine.

The same mechanism carries the rule 4 exception: list items of service
`secrets`, service `configs` and `build.secrets` are untyped (string or object),
and CEL validates each item: a string, or an object with `source` and optional
`target`, `mode`, `uid`, `gid`. If SimpleSchema can't declare untyped items
either, those fields fall back to the long form only.

This is spike M0(d).

### 4.6 Secrets and configs

In Compose, a secret or config is **one value delivered as a file**. Services get
it at runtime under `/run/secrets` (configs at `/<name>`). Builds get it only in
`RUN --mount=type=secret` steps. Compose never turns secrets into environment
variables; apps read them through `*_FILE` variables. kube-compose keeps that
model and puts every value of an app into **one object per app**:

| | Secrets | Configs |
|---|---|---|
| Kubernetes object | Secret named **exactly** `<app>` (the `ComposeApp` name) | ConfigMap named exactly `<app>` |
| One Compose entry is | One data key, named like the entry | One data key, named like the entry |
| Who writes the values | The platform or team, outside kube-compose. Values never go in git | kube-compose writes keys that have inline `content`. Other keys can be added by other tools |
| Compose source fields (`file`, `environment`, `external`, `name`) | Accepted and ignored | Accepted and ignored. Only `content` is used |

#### Runtime mounts

| Compose | Kubernetes |
|---|---|
| `secrets: [db_password]` | Volume from Secret `<app>` with only the keys this service lists, mounted at `/run/secrets`. Other services' secrets aren't visible |
| `secrets: [{source: stripe_key, target: stripe.key, mode: 0400}]` | Item `path: stripe.key`, `mode: 0400` in the same volume |
| `secrets: [{source: x, target: /etc/x}]` (absolute) | Extra `subPath` mount at `/etc/x` |
| `configs: [web_config]` | Volume from ConfigMap `<app>`, `subPath` mount at `/web_config` (Compose's default) |
| `configs: [{source: web_config, target: /etc/web/config.yaml, mode: 0440}]` | `subPath` mount at the target, item `mode` |
| `uid`, `gid` | Ignored. Kubernetes can't set per-file owners (`fsGroup` is pod-wide) |

Default file mode is `0444`, as in Compose. Secret keys must be valid Secret key
names (`[-._a-zA-Z0-9]+`), which every Compose secret name already is.

`subPath` mounts don't receive updated values; the `/run/secrets` directory
mount does (within about a minute).

#### Build secrets

`build.secrets` entries (short or long form; long-form `target` is the id the
Dockerfile uses) become `Build.spec.secrets`. For each id, the build controller
reads, in order:

1. the key in Secret `<app>` in the `Build`'s namespace;
2. the key in the **platform build Secret** (`controller.builds.platformSecret`,
   one Secret in the release namespace);
3. otherwise the build fails with reason `BuildSecretMissing`.

Values go to BuildKit through the session and are never written to layers or
the cache. **Git credentials** use BuildKit's own convention: the controller
passes `GIT_AUTH_TOKEN` (and `GIT_AUTH_TOKEN.<host>`) for the git context,
looked up the same way, without the service having to list it. This replaces the
earlier `x-kube-compose.git_credentials_secret`.

#### What kube-compose deliberately doesn't do

- **It doesn't read Secret `<app>` in the RGD.** kro only references it by name,
  so kro needs no access to Secrets. Only the build controller reads it, and only
  for build secrets.
- **It doesn't check that the Secret or its keys exist.** A missing Secret or key
  shows up as a pod stuck in `ContainerCreating` / `CreateContainerConfigError`.
- **It doesn't restart pods when values change.** Rotation is delegated to
  Stakater Reloader or similar; the platform adds its annotations through an RGD
  override.
- **It doesn't expose secrets as environment variables.** Files only, as in
  Compose. Apps that need an env var read the file in their entrypoint.

#### Creating Secret `<app>` with External Secrets

The documented way is an ESO `ExternalSecret` targeting the app's name:

```yaml
apiVersion: external-secrets.io/v1
kind: ExternalSecret
metadata: { name: shop, namespace: team-a }
spec:
  secretStoreRef: { kind: SecretStore, name: team-a-store }
  target: { name: shop }                 # = ComposeApp name
  refreshInterval: 1h
  data:
    - secretKey: db_password             # = Compose secret name
      remoteRef: { key: prod/shop/db, property: password }
    - secretKey: stripe_key
      remoteRef: { key: prod/shop/stripe, property: api_key }
    - secretKey: GIT_AUTH_TOKEN
      remoteRef: { key: shared/github, property: token }
```

**Generated values** (e.g. a database password nobody needs to know) shouldn't
share an `ExternalSecret` with refreshing values. ESO generators produce a new
value on every refresh, and the "generate once" setting (`refreshPolicy:
CreatedOnce` with `target.immutable: true`) applies to the whole Secret.
Options, in order of preference:

1. **Generate once into the secret manager** (ESO `PushSecret` from a
   `Password` generator, or the secret manager's own generator), then read it
   with the `ExternalSecret` above like any other value.
2. **A second `ExternalSecret`** with `creationPolicy: Merge`,
   `refreshPolicy: CreatedOnce` and the `Password` generator, merging only
   `db_password` into Secret `shop`. Caveat: if a GitOps sync deletes and
   recreates that `ExternalSecret`, ESO generates a new value
   (external-secrets#6640), while a database initialised with the old one keeps
   it.

#### Accepted risks

- **A `ComposeApp` can use a same-named Secret it wasn't meant for.** Naming a
  `ComposeApp` after an existing Secret (e.g. `prod-db-creds`) mounts its keys
  and lets a build read them, and a `RUN` step can copy them into the image.
  So permission to create a `ComposeApp` effectively includes reading the Secret
  with the same name in that namespace. There is no ownership-label check.
- **Platform build secrets are readable by every tenant.** Any build can use any
  key in the platform build Secret, and a `RUN` step can copy it into the image.
  Only put shared, low-privilege tokens there (read-only git or package-registry
  tokens).
- **The ConfigMap is shared between kube-compose and other tools.** kro applies
  only the keys from inline `content` and keeps keys written by others, but kro
  owns the ConfigMap when it creates it: deleting the `ComposeApp` deletes the
  whole ConfigMap, including keys other tools added.

## 5. kro ResourceGraphDefinition

### 5.1 Version requirements

- kro ≥ 0.9: `forEach` collections (0.8) and `omit()` for optional fields (0.9).
- Use RGDs, not the alpha `Graph` kind (0.10). We need a new API, which `Graph`
  doesn't create, and `Graph` needs ServiceAccount impersonation.
- Set `spec.schema.group: compose.kube-compose.dev`, so the API isn't under
  `kro.run`.

### 5.2 Shape

```yaml
apiVersion: kro.run/v1alpha1
kind: ResourceGraphDefinition
metadata:
  name: composeapp
spec:
  schema:
    group: compose.kube-compose.dev
    apiVersion: v1alpha1
    kind: ComposeApp
    types:
      Service: { image: string, build: Build, ports: "[]string", environment: "map[string]string", ... }
      # ... Build, Healthcheck, Deploy, Volume, Config, Secret ...
    spec:
      services: "map[string]Service"
      volumes:  "map[string]Volume"
      configs:  "map[string]Config"
      secrets:  "map[string]Secret"
    status:
      images: ${builds.map(b, b.status.imageRef)}

  resources:
    - id: volumes
      forEach:
        - name: ${schema.spec.volumes.filter(k, !has(schema.spec.volumes[k].external)).sort()}
      template: { kind: PersistentVolumeClaim, ... }

    - id: builds
      forEach:
        - name: ${schema.spec.services.filter(k, has(schema.spec.services[k].build)).sort()}
      readyWhen: ["${has(each.status.imageRef)}"]
      template:
        apiVersion: build.kube-compose.dev/v1alpha1
        kind: Build
        metadata:
          name: ${schema.metadata.name + '-' + name}
          labels: { kube-compose.dev/service: "${name}" }
        spec:
          context: ${schema.spec.services[name].build.context}
          # ...

    - id: builtDeployments
      forEach:
        - b: ${builds}
      template:
        kind: Deployment
        # svc := schema.spec.services[b.metadata.labels['kube-compose.dev/service']]
        # image: ${b.status.imageRef}

    - id: prebuiltDeployments
      forEach:
        - name: ${schema.spec.services.filter(k, !has(schema.spec.services[k].build)).sort()}
      template: { kind: Deployment, ... }   # image: ${schema.spec.services[name].image}

    - id: services
      forEach:
        - name: ${schema.spec.services.filter(k, size(schema.spec.services[k].ports) + size(schema.spec.services[k].expose) > 0).sort()}
      template: { kind: Service, ... }

    - id: routes
      forEach:
        - r: ${schema.spec.services.map(k, schema.spec.services[k]['x-kube-compose'].routes.map(rt, {'svc': k, 'route': rt})).flatten()}
      template: { kind: HTTPRoute, ... }
```

Iterating over **sorted map keys** keeps the order stable, so kro doesn't
rewrite labels on every reconcile. Resource names come from the key, never from
the position, so adding or removing a service only touches that service.

### 5.3 Converting Compose syntax in CEL

kro's CEL environment includes the strings, regex, lists and Kubernetes
`quantity` libraries, which is enough to convert Compose syntax inside the RGD:

| Compose input | CEL approach |
|---|---|
| `"80:3000/tcp"` | `split('/')`, then `split(':')`. Validated with a `pattern` on the field first |
| `["CMD-SHELL", "cmd"]` | `t[0] == 'CMD-SHELL' ? ['/bin/sh', '-c', t[1]] : t.slice(1, size(t))` |
| `"512m"` (Compose memory) | Regex on the suffix. Compose suffixes are converted to bytes (× 1024ⁿ). Anything else goes through `quantity()` |
| `"1m30s"` | `duration(x).getSeconds()`, rounded up |
| `"named:/path:ro"` | `split(':')`. Bind sources rejected by a `pattern` |

If an expression becomes unreadable, the hybrid rule (section 5.5) applies.
Candidates to move into Go first: memory conversion and port parsing.

### 5.4 Why there are two Deployment collections

kro treats a `forEach` collection as one node in its dependency graph, and that
node waits until **every** item in any collection it reads is ready. If all
Deployments read from `builds`, an `image: postgres` service would wait for
unrelated builds. Splitting the Deployments in two lets prebuilt services start
straight away. Built services still wait for all builds to finish. This is
acceptable, because they start together anyway.

`builds` counts as ready once every `Build` **has an image**
(`readyWhen: has(each.status.imageRef)`), not once every build has succeeded.
Otherwise a rebuild in progress, or one failed build, would block updates to
every built Deployment. A failed build keeps its previous `imageRef`, so its
service keeps running the last good image (section 6.2).

### 5.5 What kro can't do here, and the fallback

| Gap | Effect | Fallback if it hurts |
|---|---|---|
| No ordering between items of one collection | `depends_on` can't be supported | Accepted (ignored field) |
| A built service waits for every build | Slower first rollout when there are many builds | Per-service RGD chaining, or a small `ComposeApp` controller |
| Hyphenated keys (`x-kube-compose`) in CEL | Unverified whether `obj['x-kube-compose']` works in kro | Spike M0(e). Fall back to `x_kube_compose` |
| Compose syntax conversion in CEL (section 5.3) | Long expressions, slower static checks | Move parsing into Go |
| Expressions are evaluated per instance on every reconcile | CPU cost on clusters with many apps | kro controller tuning, or moving hot paths into Go |

Hybrid rule: anything kro expresses cleanly stays in the RGD. If an expression
needs nested parsing, or needs per-item ordering, it moves into a Go controller.

## 6. `Build` API and controller

### 6.1 API

`Build` is an internal resource: kro creates it, people rarely write it. It
follows Kubernetes conventions (camelCase), but keeps Compose's `context` string
so the RGD copies it unchanged.

```yaml
apiVersion: build.kube-compose.dev/v1alpha1
kind: Build
metadata:
  name: shop-web
  namespace: team-a
spec:
  # Compose git context syntax: URL#<40-char SHA>[:subdir]. Parsed by the controller.
  context: https://github.com/acme/shop.git#3f9c2e1d8b7a6c5d4e3f2a1b0c9d8e7f6a5b4c3d:services/web
  secretName: shop          # the app Secret; build secrets and GIT_AUTH_TOKEN are read from it
  dockerfile: Dockerfile
  target: runtime
  args: { NODE_ENV: production }
  labels: {}
  secrets:                  # RUN --mount=type=secret,id=<id>; value from key <key> (section 4.6)
    - { id: npm_token, key: npm_token }
  platforms: [linux/amd64]
  noCache: false
  pull: false
status:
  phase: Pending | Running | Succeeded | Failed
  observedGeneration: 3
  imageRef: 123456789012.dkr.ecr.eu-west-1.amazonaws.com/kube-compose/team-a/shop-web@sha256:…
  digest: sha256:…
  startedAt / completedAt
  conditions: [Ready, Succeeded]
```

### 6.2 How it reconciles

1. Hash `spec` into a **build key**. If `status.observedGeneration` is current
   and the build key matches the last successful build, do nothing.
2. Resolve every build secret and `GIT_AUTH_TOKEN` / `GIT_AUTH_TOKEN.<host>`:
   first from Secret `spec.secretName` in the `Build`'s own namespace, then from
   the platform build Secret in the release namespace (section 4.6). A listed
   secret found in neither fails the build with reason `BuildSecretMissing`.
   The controller never reads Secrets in other tenant namespaces.
3. Open a BuildKit session with `github.com/moby/buildkit/client`:
   - Split `context` into URL, commit and sub-directory. Frontend
     `dockerfile.v0`, with context and Dockerfile both coming from
     `llb.Git(url, commit)` plus the sub-directory. buildkitd fetches the source
     itself, so the controller never clones anything.
   - Git auth and build secrets go in through the session's `secretsprovider`,
     with BuildKit's standard ids (`GIT_AUTH_TOKEN`, the build secret ids).
   - Registry push credentials come from the push Secret (section 7), read for
     this build and passed through BuildKit's session auth provider. buildkitd
     never stores them.
   - Export type `image`, pushed to `<host>/<prefix>/<namespace>/<build-name>:<sha>`,
     with registry cache import/export at `<host>/<prefix>/<namespace>/<build-name>:cache`.
4. Stream progress into Kubernetes events, rate-limited. Write the digest and
   `imageRef` (`<host>/<prefix>/<namespace>/<build-name>@<digest>`) to status.
5. A failed build leaves the previous `imageRef` in place, so the running
   Deployment isn't disturbed. It sets `Ready=False` with the reason. A push
   rejected because the repository doesn't exist gets reason
   `RepositoryNotCreated`, with a message pointing at the registry's
   create-on-push setup (section 7).

Runs are retried with backoff. Builds are mostly idempotent: rebuilding the
same commit is cheap because the cache hits, though the digest can differ unless
`SOURCE_DATE_EPOCH` is set. The controller sets `SOURCE_DATE_EPOCH` to the
commit time so builds are reproducible where the Dockerfile allows it.

### 6.3 Rebuild triggers

Builds only run when the spec changes. Nothing polls branches. GitOps changes
the SHA, by commit or by a Renovate or CI bot editing the `ComposeApp`. kro
updates the `Build`, the controller builds, kro picks up the new `imageRef`, and
the Deployment rolls out.

### 6.4 Garbage collection

- kube-compose never deletes images. Deleting a `Build` keeps its images,
  because other environments may run the same digest. Cleanup is the registry's
  job: ECR lifecycle policies (set in the repository creation template),
  Artifact Registry cleanup policies, ACR retention plus an `acr purge` task for
  tags, Harbor tag retention.
- buildkitd cache is pruned through the `gc` policy in `buildkitd.toml`,
  bounded by a size limit on its volume.

## 7. Registry

kube-compose doesn't run a registry. It pushes to one the platform team already
has, and **assumes that registry creates repositories on push**. Every service
gets its own repository, and nobody should have to create one per service.

### 7.1 Image names

```
<registry.host>/<registry.repositoryPrefix>/<namespace>/<app>-<service>
```

For example `123456789012.dkr.ecr.eu-west-1.amazonaws.com/kube-compose/team-a/shop-web`.
Images are always deployed by digest. The build cache lives in the same
repository under the tag `cache`.

### 7.2 Registries that work

| Registry | Create on push | One-time setup |
|---|---|---|
| AWS ECR | Yes (since Dec 2025), only where a **repository creation template** matches the prefix | A template for `repositoryPrefix`, applied for `CREATE_ON_PUSH`, holding lifecycle, encryption and tag-mutability settings |
| Google Artifact Registry | Image paths inside a repository, yes. The repository itself, no | A Docker repository named `repositoryPrefix`. Nested image names inside a standard repository are to be confirmed in spike M0(c) |
| Azure Container Registry | Yes, always | None beyond the registry |
| GHCR, Docker Hub, GitLab | Yes, under your org or project | None |
| Harbor | Repositories yes, projects no | A project named `repositoryPrefix` |
| distribution / zot / any self-hosted registry | Yes | Reachable by nodes (DNS and TLS) |

Local clusters (kind, k3d) use a registry container next to the cluster, as in
kind's local-registry guide. That's outside the chart.

### 7.3 Credentials

All credentials are existing Kubernetes Secrets. The chart never creates them,
and values only name them.

**Push** (`registry.push.secretName`): a `kubernetes.io/dockerconfigjson` Secret
in the release namespace, with an entry for `registry.host`. Only the build
controller can read it. It reads the Secret for every build and doesn't cache
it, so rotating the Secret works.

Registries with short-lived tokens (ECR's last 12 hours, Google access tokens 1
hour) need something that keeps the Secret fresh. External Secrets Operator's
`ECRAuthorizationToken`, `GCRAccessToken` and `ACRAccessToken` generators do
this. kube-compose doesn't bundle them.

**Pull: the platform's job.** kube-compose doesn't copy, create or reference
pull Secrets. Clusters already solve pulling from their own registry, typically
with one of:

- **node identity:** EKS node role with ECR read, GKE node service account with
  Artifact Registry Reader, AKS kubelet identity with `AcrPull`;
- **pull secrets on ServiceAccounts,** distributed by External Secrets
  (`ClusterExternalSecret`), a Kyverno generate rule or similar.

The default RGD sets **no** `imagePullSecrets` on purpose. When a pod lists none,
Kubernetes adds its ServiceAccount's pull secrets, and listing any would switch
that off. A platform that needs explicit pull secrets adds them to the
Deployment resources in the RGD (section 11.3).

Whatever the platform uses decides pull isolation between namespaces. With node
identity or one shared pull secret, a pod that knows another team's image
reference can pull it. Image references aren't secret within a cluster, so this
is usually accepted.

### 7.4 What the controller checks

- At startup: `registry.host` is set, and the push Secret exists and has an
  entry for the host. Otherwise the controller reports the problem and stays
  not-ready.
- On push: a "repository not found" or "name unknown" error becomes the
  `RepositoryNotCreated` condition reason, which explains that the registry
  must create repositories on push.

## 8. BuildKit runtime and security

### 8.1 Topology

A shared `buildkitd` StatefulSet in the chart's release namespace, alongside the
controller and kro (section 11.5). It starts with one
replica and its cache lives on a PVC. The controller connects over gRPC with
mTLS. Only the controller's ServiceAccount has the client certificate, so tenants
never talk to buildkitd directly.

Scaling out later: several buildkitd replicas, with the controller
consistent-hashing each build onto a replica by `namespace/name` to keep its
cache warm.

### 8.2 Pod security

Investigated against BuildKit v0.35.1 (released 2026-11-19), the BuildKit
rootless docs and the upstream Kubernetes examples on `master`.

**BuildKit doesn't need `privileged: true`. Rootless mode runs as an ordinary
non-root user.** It still can't pass the Restricted Pod Security level, for two
reasons:

- **Privilege escalation.** rootlesskit sets up its user namespace with the
  setuid program `newuidmap`, which needs `allowPrivilegeEscalation: true`.
  Restricted forbids that.
- **Seccomp.** The runtime's default profile blocks the `unshare` and `mount`
  calls rootless BuildKit makes. Restricted requires `RuntimeDefault` or a
  custom `Localhost` profile. A custom profile could allow those calls, but the
  privilege-escalation rule still fails.

The setups that actually work:

| Setup | Pod settings | Lowest Pod Security level | Isolation between builds |
|---|---|---|---|
| **`rootless`**: rootless BuildKit with `--oci-worker-no-process-sandbox` | `moby/buildkit:<v>-rootless`, UID 1000, `allowPrivilegeEscalation: true`, **no** seccomp/AppArmor fields | **Baseline**, while the kubelet's `seccompDefault` is off | Weaker: a `RUN` step can signal, and depending on seccomp ptrace, processes in the buildkitd container |
| **`userns`**: rootful BuildKit in a user-namespace pod | `hostUsers: false`, `privileged: true` | Privileged (Pod Security counts the `privileged` field) | Strong: each `RUN` step gets its own PID namespace and `/proc`. Root maps to an unprivileged host UID range |
| Rootless, upstream example | UID 1000, `seccomp` + `appArmor: Unconfined` | Privileged (Baseline rejects an explicit `Unconfined`) | Strong. No advantage over `userns`, so not offered |
| Rootless shaped for Restricted, with or without `hostUsers: false` | `allowPrivilegeEscalation: false`, drop ALL, RuntimeDefault | Restricted | **Doesn't work.** Builds fail with `newuidmap: Operation not permitted` |

Evidence: BuildKit's `docs/rootless.md`, the `examples/kubernetes/*.rootless.yaml`
and `*.userns.yaml` manifests, CERN's 2025 write-up, and Hangar ADR-0026 (2026-10-17).
The ADR admitted and ran the `rootless` setup under `enforce: baseline` and
confirmed the Restricted-shaped pod fails.

#### Chart setting: `buildkit.securityMode`

| | `rootless` (default) | `userns` |
|---|---|---|
| Release namespace `enforce` level | `baseline` | `privileged` |
| `warn` / `audit` level | `restricted` | `restricted` |
| Node requirements | `user.max_user_namespaces` > 0 (set it explicitly on Bottlerocket). On Ubuntu 24.04+, `kernel.apparmor_restrict_unprivileged_userns=0`. Kubelet `seccompDefault: false`, or a `Localhost` seccomp profile installed on the nodes | Kubernetes ≥ 1.33 (user namespaces GA in 1.36), Linux ≥ 6.3, containerd ≥ 2.0, runc ≥ 1.2 or crun ≥ 1.9. AL2023's default 6.1 kernel is **not** enough |
| Storage driver | overlayfs on kernel ≥ 5.11, otherwise fuse-overlayfs / native (slower) | overlayfs |
| Fits | All target clusters | Clusters whose nodes meet the requirements, where build-to-build isolation matters more than a Baseline namespace |

Notes on `rootless`:

- **Without process sandboxing, builds aren't isolated from each other.** BuildKit
  documents this, and it matters most on a shared daemon (section 8.3).
- **If a cluster turns on `seccompDefault`,** the pod gets `RuntimeDefault` and
  builds fail. The fix is a `Localhost` seccomp profile allowing `unshare` and
  `mount`, installed on the build nodes (for example with the Security Profiles
  Operator), plus `buildkit.seccompProfile.localhostProfile` in the chart.
  Baseline and Restricted both allow `Localhost` profiles.
- **AppArmor fields:** AL2023 and Bottlerocket use SELinux, not AppArmor, so
  these fields don't matter on EKS. On AppArmor nodes (Ubuntu) the runtime's
  default AppArmor profile may block mounts. If so, use a `Localhost` AppArmor
  profile; `Unconfined` isn't an option because Baseline rejects it.

#### Keeping the rest of the namespace Restricted

Pod Security Admission applies one level per namespace. It can only exempt
individual pods through the API server's admission configuration, and managed
EKS doesn't allow changing that. The chart therefore ships two
ValidatingAdmissionPolicies (GA since Kubernetes 1.30), scoped to the release
namespace:

1. **Pods:** every pod must meet Restricted's rules, written out in CEL:
   - no privileged containers and no privilege escalation;
   - non-root;
   - drop ALL capabilities;
   - seccomp `RuntimeDefault` or `Localhost`;
   - no host namespaces, hostPath volumes or host ports;
   - `hostUsers` only `false` when set.

   The **only** exception is a pod that meets all of these:
   - it was admitted for the StatefulSet controller
     (`system:serviceaccount:kube-system:statefulset-controller`, or
     `system:kube-controller-manager` on distros without per-controller
     credentials). Users can't fake this identity;
   - it uses the `kube-compose-buildkitd` ServiceAccount and carries the
     buildkitd component label;
   - its image comes from the configured BuildKit repository;
   - it uses exactly the settings `buildkit.securityMode` requires, and nothing
     more privileged.
2. **StatefulSets:** only the chart's buildkitd StatefulSet may carry that pod
   template. This closes the gap where anyone who could edit a StatefulSet
   could create pods that pass rule 1's "created by the StatefulSet controller"
   check.

The `warn` and `audit` labels stay at `restricted`, so Pod Security itself still
reports any Restricted violation in kubectl warnings and the audit log. The
policy rules are pinned to a Kubernetes version. Tests apply known-bad pods
(privileged Deployments, pods borrowing the buildkitd ServiceAccount, edited
StatefulSets) and expect rejection.

Clusters running Kyverno can use equivalent Kyverno policies instead
(`buildkit.admissionPolicy.engine: vap | kyverno`).

#### Other hardening

- **RBAC:** only the deploying identity (Argo CD or Helm) may create or update
  pods, StatefulSets and `pods/exec` in the release namespace.
- **buildkitd ServiceAccount:** no Role bindings and
  `automountServiceAccountToken: false`. A compromised buildkitd can't read the
  controller's Secrets, even in the same namespace.
- **Dedicated node pool:** buildkitd runs on a tainted node pool (a Karpenter
  NodePool on EKS), so a container breakout can't reach tenant workloads. This,
  not the namespace, is the real isolation boundary.
- **NetworkPolicy:** buildkitd accepts traffic only from the controller, and can
  only reach `registry.host`, git hosts and base-image registries.

### 8.3 Risks of a shared daemon across tenants

A single shared buildkitd was chosen for its cache and simplicity. What it
costs, and the mitigations:

| Risk | Mitigation |
|---|---|
| One tenant's `RUN` step attacks the daemon and reads another tenant's in-flight secrets or source | In `rootless` mode builds share the daemon's PID namespace, so this risk is **higher**. `userns` mode gives each step its own PID namespace. Both modes: dedicated node pool, secrets passed per session (never written to disk). Residual risk stays and must be accepted explicitly, per mode |
| Cache poisoning across tenants | Cache keys are content-addressed, so a different input can't hit someone else's entry. Registry cache refs are per namespace |
| Noisy neighbour (a long build starves others) | Controller-side concurrency limit per namespace, plus a global queue |
| Git and build credentials leaving their namespace | The controller reads only the `Build`'s app Secret and the platform build Secret, nothing in other tenant namespaces. buildkitd never gets Kubernetes API access. Platform build Secret keys are shared by design (section 4.6) |

If production security review rejects the residual risk, the fallback is one
buildkitd per tenant, selected by `Build` namespace. Section 8.1 already allows
this, because the controller picks the replica.

## 9. Networking

- Each service with `ports` or `expose` gets a ClusterIP Service named after it.
  `"80:3000"` becomes Service port 80 → container port 3000.
- Each entry in a service's `x-kube-compose.routes` becomes an HTTPRoute,
  attached to the top-level `x-kube-compose.gateway.parent_ref`. The platform
  runs the Gateway (shared per cluster). Application authors never create
  Gateways.
- Cross-namespace attachment depends on the Gateway's `allowedRoutes`. That is
  platform policy, not a kube-compose concern.
- TCP/UDP exposure (`TCPRoute`/`UDPRoute`) is out of scope for v1alpha1.

## 10. Operating with GitOps

- Argo CD needs a health check for `ComposeApp` (kro sets a `Ready` condition)
  and for `Build` (`status.phase`). These ship as Lua health scripts in the
  install docs.
- `Build` and the Deployments are children that kro creates. Argo CD shows them
  through owner references, so you don't need to track them in git.
- Rolling back means reverting the SHA in git. Because builds are cached by
  commit, rolling back to a recent commit is near-instant.

## 11. Distribution: the Helm chart

### 11.1 What ships

The released artifact is **one Helm chart**, `kube-compose`, published as an
OCI artifact at `oci://ghcr.io/<org>/charts/kube-compose`. Container images
(the build controller) go to `ghcr.io/<org>/kube-compose-build-controller`.
The chart version and the controller version are the same.

| Part | How it's packaged | Toggle |
|---|---|---|
| kro | Subchart `oci://registry.k8s.io/kro/charts/kro`, version pinned | `kro.enabled` (default `true`) |
| buildkitd | The chart's own templates (StatefulSet, Service, PVC, config) | Always on |
| Build controller | The chart's own templates (Deployment, RBAC, config) | Always on |
| `Build` CRD | The chart's own `templates/`, not `crds/`, with `helm.sh/resource-policy: keep` | Always on |
| RGDs | Rendered from `values.yaml` (section 11.2) | Per entry |

Not bundled, and documented as prerequisites:

- a container registry that creates repositories on push (section 7.2);
- the push Secret (section 7.3);
- pull access to the registry for tenant pods (node identity or ServiceAccount
  pull secrets);
- Gateway API CRDs and a Gateway (or `resources.routes.enabled: false`);
- a StorageClass.

### 11.2 The RGD lives in `values.yaml`

The full ResourceGraphDefinition `spec` is part of the chart's values. A platform
engineer can change anything: the `ComposeApp` schema (fields, validation) and
the resources it creates. There are no separate "platform knobs".

**Platform defaults live in the CEL expressions,** as `orValue(...)` fallbacks
(for example the `1Gi` volume size, `ReadWriteOnce`, and the Gateway
`parent_ref`). They can't be schema `default=` markers: Kubernetes only applies a
field's default when its parent object is present, and the parents here
(`x-kube-compose` blocks) are optional. A platform engineer changes a default by
overriding the expression that holds it.

`rgds` is a map, so several RGDs can run side by side. Each `spec` is kro's RGD
spec with **one difference: `resources` is a map keyed by resource id** instead
of a list:

```yaml
rgds:
  composeapp:                      # ResourceGraphDefinition metadata.name
    enabled: true
    spec:
      schema:                      # exactly kro's schema
        group: compose.kube-compose.dev
        apiVersion: v1alpha1
        kind: ComposeApp
        types:
          Service: { ... }
        spec:
          services: "map[string]Service"
      resources:                   # map: key = kro resource id
        builds:
          forEach:
            - s: ${schema.spec.services.filter(k, has(schema.spec.services[k].build)).sort() ...}
          readyWhen:
            - ${has(each.status.imageRef)}
          template: { ... }        # exactly kro's format
        builtDeployments: { ... }
        routes:
          enabled: true            # chart-only key
          template: { ... }

  # A second API, e.g. to canary an RGD change:
  # composeapp-next:
  #   enabled: true
  #   spec:
  #     schema: { kind: ComposeAppNext, ... }
  #     resources: { ... }
```

`templates/rgds.yaml` renders each enabled entry:

- `resources` becomes kro's list, **sorted by key**. kro infers ordering from the
  expressions, so list order has no meaning. Sorting keeps the output identical
  between renders, so the same values never create a new RGD revision.
- Each entry gets `id` from its key. Entries with `enabled: false` are skipped,
  and the `enabled` key is removed.
- Everything else goes through `toYaml` unchanged. Values are **never** passed
  through Helm's `tpl`, so kro's `${…}` expressions reach the cluster untouched.

### 11.3 Overriding and extending

Helm deep-merges maps from a values file into the chart's defaults and replaces
lists completely. With `schema` and `resources` both maps:

| Change | How |
|---|---|
| Change a schema field or type | Override that key under `spec.schema` |
| Turn off one resource (e.g. no Gateway API on the cluster) | `resources.routes.enabled: false` |
| Change one field of one resource | Override that key, e.g. `resources.builds.readyWhen`, or `resources.builtDeployments.template.spec.template.spec.nodeSelector` |
| Add a resource | Add a key, e.g. `resources.builtPdbs: { forEach: …, template: … }`. It can reference existing ids (`${builtDeployments}`) |
| Change a platform default | Override the resource field whose expression holds the `orValue(...)` |
| Add a second RGD | Add a key under `rgds` |
| Turn off the default RGD | `rgds.composeapp.enabled: false` |

Example: add a PodDisruptionBudget for each built service, without touching
anything else:

```yaml
rgds:
  composeapp:
    spec:
      resources:
        builtPdbs:
          forEach:
            - d: ${builtDeployments}
          template:
            apiVersion: policy/v1
            kind: PodDisruptionBudget
            metadata:
              name: ${d.metadata.name}
            spec:
              maxUnavailable: 1
              selector: ${d.spec.selector}
```

Anything not overridden keeps receiving chart upgrades.

Limits:

- **Lists inside a template are still replaced wholesale.** The one that matters
  is `containers` in the Deployment templates. Changing one container field means
  copying that container entry. Most other list fields (`env`, `ports`,
  `volumes`, `volumeMounts`) are a single CEL string, so overriding them replaces
  one string anyway.
- **The two Deployment collections are separate entries.** A pod-wide change has
  to be made under both `builtDeployments` and `prebuiltDeployments`. The chart's
  `values.yaml` shares their template through YAML anchors, but anchors don't
  work across values files.
- **Use `enabled: false`, not `null`, to remove a resource.** Helm's `null`
  removal works for a top-level chart, but it is unreliable when the chart is
  used as a subchart of an umbrella chart.
- **[compatibility.md](compatibility.md) describes the default RGD only.** A
  customised schema is the platform team's contract with its users.

If container-level overrides turn out to be common, two later options are:
converting `containers` from a map as well (which departs from kro's template
format), or a shared Deployment template that both collections inherit.
Neither is planned.

### 11.4 Keeping RGD edits safe

A broken RGD stops reconciliation for **every** `ComposeApp` of that kind: kro
doesn't fall back to an older revision. Also, kro blocks breaking schema changes
(removed fields, changed types) by default.

The chart ships `values.schema.json` as its safety net:

- `rgds.*.spec.schema` is validated against the RGD CRD's OpenAPI schema. Each
  `rgds.*.spec.resources.*` entry is validated against the schema of one item of
  the RGD's `resources` list, minus `id`, plus an optional boolean `enabled`. The
  schemas are copied from the pinned kro version at chart build time, so wrong
  keys or missing `template`s fail at `helm install` / `helm template`.
- Controller, buildkitd and registry values are validated as usual.

`values.schema.json` can't check CEL expressions or whether referenced kinds
exist. Those errors only appear in the cluster, as `GraphAccepted=False` or
`GraphRevisionsResolved=False` on the RGD. The chart template also `fail`s on:

- two `rgds` entries declaring the same `group` + `kind`;
- a resource key that isn't a valid kro id (`^[a-zA-Z][a-zA-Z0-9]*$`).

`metadata.name` of each RGD is its key in `rgds`.

### 11.5 Namespace

Everything runs in the release namespace (e.g. `kube-compose-system`): the
build controller, kro and buildkitd.

| Setting | `buildkit.securityMode: rootless` (default) | `buildkit.securityMode: userns` |
|---|---|---|
| `pod-security.kubernetes.io/enforce` | `baseline` | `privileged` |
| `pod-security.kubernetes.io/warn`, `audit` | `restricted` | `restricted` |
| Admission policies (section 8.2) | Restricted rules for every pod except the chart's buildkitd StatefulSet | Same |

The chart labels the namespace when it creates it (`namespace.create: true`).
When the namespace already exists (`helm install -n … --create-namespace`, or
created by Argo CD), the chart can't label it: Helm doesn't manage the release
namespace as a resource. In that case the labels go on the namespace through
Argo CD's `managedNamespaceMetadata`, or are applied by hand. The chart's
`NOTES.txt` prints the required labels, and the buildkitd readiness check fails
with a clear message if `enforce` is wrong.

The admission policies are the reason one namespace is safe. If they're
disabled (`buildkit.admissionPolicy.enabled: false`), the whole namespace runs
at buildkitd's level. The chart then prints a warning in `NOTES.txt`.

### 11.6 Install-order and upgrade details

- **CRD order:** kro's CRDs are in its chart's `crds/` directory, so Helm installs
  them before any templates, including our RGDs. kro validates an RGD once its
  controller is running. An RGD applied too early simply becomes Ready
  shortly after.
- **`Build` CRD before the RGD:** kro checks that `Build` exists when it accepts
  the RGD. Both are in the same release, so on first install the RGD may briefly
  show not-Ready until the CRD is registered. No hook is needed.
- **kro CRD upgrades:** `helm upgrade` never updates CRDs in `crds/`. Argo CD
  does apply them, because it renders with `--include-crds`. For plain Helm,
  the upgrade notes must include `kubectl apply --server-side` of kro's CRDs
  for the new pinned version.
- **`kro.enabled: false`:** the cluster must already run a kro version at least
  as new as the pinned one. The chart can't check this reliably: `lookup`
  returns nothing under `helm template` and Argo CD. It is documented, and
  visible as an inactive RGD if wrong.
- **buildkitd mTLS:** cert-manager isn't bundled, and certificates generated by
  Helm would rotate on every Argo CD render. So the build controller creates
  and rotates the CA and certificates itself and stores them in Secrets, as many
  operators do for their webhooks.
- **Schema changes are API changes:** a breaking change to the default
  `ComposeApp` schema needs a major chart version. Prefer shipping it as a new
  kind under a second `rgds` entry, so both can run during migration.

## 12. Open questions

1. **Service name clashes:** Services are named exactly after the Compose
   service (section 4.3), so two `ComposeApp`s in one namespace can collide, and
   kro would fight over the shared Service. Recommend one `ComposeApp` per
   namespace and enforce it with a ValidatingAdmissionPolicy?
2. **API group:** proposed `compose.kube-compose.dev`. Confirm before the first
   release, because kro's `group` can't change afterwards.
3. **The name:** `kube-compose` is already used on GitHub
   (`kube-compose/kube-compose`, inactive) and on PyPI. Rename before going
   public?
4. **Multi-arch:** build only for the nodes' architecture, or always
   `linux/amd64,linux/arm64` (requires QEMU or native builders)?
5. **Supply chain:** SBOM and provenance attestations (BuildKit supports both
   natively, and Compose has `build.sbom` / `build.provenance`), and signing
   (cosign) with admission-time verification. In scope for production?
6. **StatefulSet support:** should a service with RWO volumes become a
   StatefulSet rather than a `Recreate` Deployment?
7. **Ignored fields are invisible:** ignored fields are silent by design. Should
   `status` list them anyway (e.g. `status.ignored_fields`) so people can see
   why `depends_on` had no effect?
8. **GHCR organisation:** which GitHub org publishes the chart and images
   (`ghcr.io/<org>/…`)? Tied to question 3.

## 13. Milestones

| Milestone | Scope | Exit criteria |
|---|---|---|
| M0: Spikes | (a) RGD with map-keyed collections and `Build` → Deployment image wiring, using a fake `Build` CRD on kind; confirm kro tracks collection items by name, not index. (b) BuildKit `rootless` mode under `enforce: baseline` on kind and on EKS AL2023 and Bottlerocket nodes; `userns` mode where the nodes allow it; the admission policies reject known-bad pods and StatefulSets. (c) Push and pull with create on push against ECR (repository creation template, push Secret refreshed by External Secrets, pulls via node identity), Artifact Registry (nested image names in a standard repository) and a local registry on kind (pulls via a ServiceAccount pull secret). (d) Declaring "any shape" fields in SimpleSchema: ignored fields, and the string-or-object items of service `secrets` / `configs` and `build.secrets` (section 4.5). (e) Reading `x-kube-compose` from CEL. (f) Port, memory and healthcheck conversion in CEL (section 5.3). (g) kro keeps ConfigMap `<app>` keys written by other tools when it applies inline `content` (section 4.6) | Each spike has a written result. `buildkit.securityMode` default confirmed. Schema rules 4–6 are confirmed or revised |
| M1: Build controller + chart skeleton | `Build` CRD, Compose git context parsing, BuildKit client, git auth, registry push with the push Secret, status, events, self-managed buildkitd mTLS. Chart with the kro subchart, buildkitd templates for both `securityMode`s, namespace labels, admission policies | `helm install` on kind, then `Build` → digest on kind and nonprod EKS |
| M2: RGD MVP | services, image/build, entrypoint/command, environment, ports/expose → Services, healthcheck, deploy, ignored fields declared | A sample `compose.yaml` deployed by Argo CD from git with only the documented edits |
| M3: State and exposure | volumes, tmpfs, configs, secrets, routes → HTTPRoute | Example app with a DB and a public route |
| M4: Production hardening | node pool isolation, admission policy, NetworkPolicy, metrics, Argo health checks, `values.schema.json` generated from kro's RGD CRD, example values files, chart published to GHCR, security review | Approved for production |

## 14. Repository layout (proposed)

```
kube-compose/
├── api/build/v1alpha1/        # Build CRD types (kubebuilder)
├── cmd/build-controller/
├── internal/controller/       # Build reconciler
├── internal/buildkit/         # BuildKit client wrapper, session attachables
├── internal/registry/         # image naming, push auth from the Secret
├── charts/kube-compose/
│   ├── Chart.yaml             # dependency: kro (kro.enabled)
│   ├── values.yaml            # controller, buildkit, registry, and rgds.* (full RGD specs)
│   ├── values.schema.json     # rgds.*.spec validated against kro's RGD CRD schema
│   ├── templates/             # controller, buildkitd, Build CRD, admission policies, rgds.yaml (range over .Values.rgds)
│   └── examples/values/       # e.g. eks-ecr.yaml, gke-artifact-registry.yaml, kind-local-registry.yaml
├── examples/
└── docs/
```

Go tests use Ginkgo/Gomega. Controller tests use envtest. End-to-end tests run
on kind with kro, buildkitd and a local registry container installed.

## 15. References

- kro collections: https://kro.run/docs/concepts/reconciliation/collections/
- kro Graph (alpha): https://kro.run/docs/concepts/graph/overview
- BuildKit rootless: https://github.com/moby/buildkit/blob/master/docs/rootless.md
- BuildKit releases (v0.35.1 checked): https://github.com/moby/buildkit/releases
- Hangar ADR-0026, rootless BuildKit under Pod Security baseline: https://hangarplatform.dev/docs/glidepath/admin/adr/0026-buildkit-image-builds/
- ValidatingAdmissionPolicy: https://kubernetes.io/docs/reference/access-authn-authz/validating-admission-policy/
- BuildKit userns example: https://github.com/moby/buildkit/blob/master/examples/kubernetes/job.userns.yaml
- Kubernetes user namespaces (GA in 1.36): https://kubernetes.io/docs/concepts/workloads/pods/user-namespaces/
- Pod Security Standards: https://kubernetes.io/docs/concepts/security/pod-security-standards/
- Shipwright BuildKit strategy (prior art): https://shipwright.io/docs/build/buildstrategies
- CERN, rootless builds on Kubernetes: https://kubernetes.web.cern.ch/blog/2025/06/19/rootless-container-builds-on-kubernetes/
- Prior compose-on-Kubernetes tools: kubernetes/kompose, evolutics/comkube, kube-compose/kube-compose

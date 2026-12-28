---
title: Kubernetes with Helm
description: Install strazad on your cluster with the Helm chart, set the values that decide its shape, and know the way to upgrade and roll back.
summary: >-
  The Helm chart runs two stateless strazad pods under the enterprise profile, with a bundled
  Postgres and NATS unless you name your own, and mounts every secret from a Secret you create.
  It refuses to render shapes that boot green and misbehave. A rollback runs `strazad migrate
  --to` with the newer image before the older one starts.
pagetype: how-to
weight: 30
draft: false
tested:
  version: v1.1.0-117-g106081a8
  platform: Helm 3.16.4 rendering and linting chart 1.1.0 from the repository on a Linux host with no cluster, for the render and its object list, the trimmed Deployment, the values tables, the chart's release notes and the render refusals. The Secrets, the install, the port-forward, the upgrade and the rollback were not run for want of a cluster, the /readyz body is the one a standalone strazad at the same build returned, and the rollback's pod was built offline from the rendered Deployment with the page's jq program. On 2026-11-01 the render of the trimmed Deployment ran again with chart 2.0.0, Helm 3.16.4, and only its image tag had changed
  except: the Secrets, install, port-forward, upgrade and rollback, for want of a cluster
  date: 2026-10-06
applies_to: enterprise
who: Operator of the cluster
where: Terminal with helm and kubectl against your cluster
steps: true
keywords: kubernetes helm chart values pvc emptydir
---


You install strazad on Kubernetes with the Helm chart at `deploy/helm/straza`, as the operator of the cluster. You need `helm` and `kubectl` against a cluster with Kubernetes 1.30 or later, `openssl` and `jq`, and a clone of the repository, because every command reads the chart from `deploy/helm/straza`. At the end two strazad pods answer ready behind one Service, with every secret mounted from a Secret you created.

strazad pods are stateless on the request path, so the chart runs two of them by default. Under the enterprise profile it bundles a single-node Postgres and a NATS server with JetStream as StatefulSets, unless you point it at your own. The chart refuses to render the shapes that boot green and misbehave silently, such as several replicas that each run their own event bus.

## Create the secrets and render


Four values make the smallest real install:

- the URL your clients dial
- your identity provider's issuer
- a Secret holding a 32-byte key-encryption key at the data key `kek`
- a `kubernetes.io/tls` Secret for the listener


At the identity provider, Straza's client, `oidc.clientId`, takes two redirects. The console and the self-service page return to the address people open the console at, normally `publicUrl`, followed by `/console/signin`. `straza enroll` returns to `http://127.0.0.1/callback` on a port each sign-in picks, or on the port `oidc.loopbackPort` fixes for a provider that matches ports exactly. [Entra ID login]({{< relref "guides/connect-identity/entra-login.md" >}}), [Okta login]({{< relref "guides/connect-identity/okta-login.md" >}}) and [Keycloak login]({{< relref "guides/connect-identity/keycloak-login.md" >}}) show where each provider takes them.


The chart takes those two as the values `oidc.clientId`, `straza` by default, and `oidc.loopbackPort`, 0 by default, beside `oidc.issuer`. `oidc.jitProvision` has no chart value, and the enterprise profile, the chart's default, already sets it to false, so put it in `configYaml` only to state it.

The key-encryption key seals strazad's signing keys and every stored credential, and every replica needs the same one, so the chart mounts it at `/etc/straza/secret.key`. The chart refuses to render the enterprise profile without it, because a key a pod made for itself would be lost at the next restart, and strazad would then refuse to start. Create the namespace and three Secrets first, the third holding the password of the bundled database at the data key `password`.

{{< command terminal="Terminal" purpose="kubectl against the cluster" >}}
```sh
kubectl create namespace straza
head -c 32 /dev/urandom > kek.bin
kubectl -n straza create secret generic straza-kek --from-file=kek=kek.bin
kubectl -n straza create secret tls straza-tls --cert=tls.crt --key=tls.key
kubectl -n straza create secret generic straza-db-password --from-literal=password="$(openssl rand -hex 24)"
```
{{< /command >}}

`tls.crt` and `tls.key` are your certificate and its key for the name in `publicUrl`. strazad refuses to start on a key-encryption key of any length other than 32 bytes.

{{< now title="Keep a copy of kek.bin, then delete it here" >}}Keep the copy somewhere other than the database backups, because a backup that holds both the database and the key protects nothing. Then delete it from the working directory. No stored credential can be opened without the key, and once the store holds signing keys strazad does not start without it.{{< /now >}}


When the key Secret is gone or holds other bytes, a new pod does not start, and the pods that already run keep serving until they restart.

{{< fails >}}
`MountVolume.SetUp failed for volume "kek" : secret "straza-kek" not found`
: The Secret is gone. `kubectl describe pod` shows this event, the pod stays in `ContainerCreating`, and `kubectl logs` only says that the container is waiting to start. Create the Secret again from your copy of `kek.bin`, and the pods start without another command.

`does not open: it was sealed under another secret.key or changed in the database`
: The Secret holds other bytes than the key this database was sealed with, the pod restarts in a loop, and strazad has changed nothing. Put the right bytes back with `kubectl -n straza create secret generic straza-kek --from-file=kek=kek.bin --dry-run=client -o yaml | kubectl -n straza apply -f -`, then run `kubectl -n straza rollout restart deployment/straza-straza`. The restart is faster than waiting: in a test on kind, a pod in its restart loop picked up the right bytes only 106 seconds after the fix.

`must be exactly 32 bytes`
: The Secret holds text, such as the base64 form of a key. Put the key's 32 raw bytes in it with `--from-file`, as above.
{{< /fails >}}

The password is hex because the chart writes it into the database address, where some other characters would need escaping. The chart can also generate the password, but a Secret you created survives `helm uninstall`, which deletes a generated one.

Render first and read what you are about to apply. The command names the password Secret you created, so the render is the same on every run.

{{< command terminal="Terminal" purpose="helm, render only" >}}
```sh
helm template straza deploy/helm/straza --namespace straza \
  --set publicUrl=https://straza.example.com \
  --set oidc.issuer=https://idp.example.com/realms/prod \
  --set secrets.kekExistingSecret=straza-kek \
  --set tls.existingSecret=straza-tls \
  --set postgres.passwordSecret=straza-db-password | grep '^kind:'
```
{{< /command >}}

```text
kind: NetworkPolicy
kind: NetworkPolicy
kind: Service
kind: Service
kind: Service
kind: Deployment
kind: StatefulSet
kind: StatefulSet
```


{{< see >}}Eight objects: a NetworkPolicy for each bundled backend that narrows its ingress to the strazad pods, a Service each for NATS, Postgres and strazad, the Deployment, and the two StatefulSets.{{< /see >}}

To apply the same values, replace `template` with `install` and drop the `grep`. Bring-your-own always wins. Setting `postgres.dsn` or `postgres.existingSecret` suppresses the bundled database, `nats.url` suppresses the bundled broker, and their NetworkPolicies vanish with them.


On a first install the strazad pods start beside the bundled Postgres and NATS. Each pod waits up to 60 seconds for the database and then up to 60 seconds for NATS, and logs a line such as `strazad cannot reach its database at straza-straza-postgres:5432 yet` while it waits. A pod whose backend does not answer within that time stops, and Kubernetes starts it again. [Read the server log]({{< relref "guides/operate/doctor-and-logs.md#read-the-server-log" >}}) lists every line of that wait.

## Read the pod the chart runs


The Deployment is where the runtime footprint is decided. Trimmed to the lines that matter, the render reads:

```text
      terminationGracePeriodSeconds: 30
      securityContext:
        runAsNonRoot: true
        runAsUser: 65532
      containers:
        - name: strazad
          image: ghcr.io/strazahq/straza:2.6.0
          args: ["serve", "--profile", "enterprise", "--listen", "0.0.0.0:8420"]
          env:
            - name: STRAZA_PUBLIC_URL
              value: "https://straza.example.com"
            - name: STRAZA_STORE_DSN
              value: postgres://straza:$(STRAZA_PG_PASSWORD)@straza-straza-postgres:5432/straza?sslmode=disable
            - name: STRAZA_EVENTS_URL
              value: "nats://straza-straza-nats:4222"
            - name: STRAZA_SECRETS_KEK_FILE
              value: /etc/straza/secret.key
            - name: STRAZA_TLS_CERT_FILE
              value: /etc/straza/tls/tls.crt
            - name: STRAZA_APPROVAL_PUSH_RELAY_ENABLED
              value: "true"
            - name: STRAZA_APPROVAL_PUSH_RELAY_TOKEN_FILE
              value: /var/lib/straza/push-relay-token
          volumeMounts:
            - name: data
              mountPath: /var/lib/straza
          readinessProbe:
            httpGet: { path: /readyz, port: http, scheme: HTTPS }
          securityContext:
            readOnlyRootFilesystem: true
      volumes:
        - name: data
          emptyDir: {}
```


The pod runs as user 65532 with a read-only root filesystem and every capability dropped. Its data directory `/var/lib/straza` is an emptyDir on purpose. Under the enterprise profile the store is Postgres and the event stream is NATS, so the directory holds only two things: the apps directory and the push relay token strazad mints at each start.

- The persistent volume claims belong to the bundled backends, 5Gi for NATS and 20Gi for Postgres by default.
- Until you pin `image.tag`, the image tag is the chart's `appVersion`, the release the chart ships with.
- The database password never lands in the manifest. The DSN references it through a variable the kubelet expands from the Secret.
- The pod gets 30 seconds to stop, which is enough for strazad to finish requests and write its last audit records.

During a database outage in the enterprise profile, each server decision can wait up to 25 seconds for room in the audit queue, and each waiting decision holds memory. The default memory limit of 512 MiB covers about 250 decisions per second, so raise `resources.limits.memory` if your peak rate is higher.


strazad reads that limit at start and sets Go's memory limit to four fifths of it, so `resources.limits.memory` is the one value you change. Half of that Go limit, 204 MiB under the default 512Mi, is the [memory budget for requests in flight]({{< relref "reference/requirements-and-sizing.md#requests-in-flight" >}}) on the MCP gateway with the answers of its servers, on `POST /v1/decide`, on the drafts routes and on the import of an OpenAPI file. A request that does not fit is told to retry, and an answer that does not fit is dropped. Raise `resources.limits.memory` when `straza_memory_refused_total` keeps rising. The bundled NATS pod has a limit of 512Mi and runs with `GOMEMLIMIT=400MiB`. [Requirements and sizing]({{< relref "reference/requirements-and-sizing.md#enterprise" >}}) says what both mean for large audit records.

## Set the values that change behavior


| Value | What it does | Default |
|---|---|---|
| `publicUrl` | The issuer inside every session token and the base of every link strazad hands out. Set it to the name clients dial as soon as anything outside the cluster connects. Left empty, the chart derives the ingress host or the in-cluster Service name, and never the loopback default. | empty |
| `configYaml` | The settings that have no environment variable, such as sinks and delegated admin areas, rendered into a ConfigMap and wired through `STRAZA_CONFIG`. A change to it rolls the pods through a checksum annotation. | empty |
| `webpush.existingSecret` | Mounts the WebPush signing key from a Secret, because a key minted into the emptyDir would change on every restart and strand every browser subscription. | empty, so WebPush is off |
| `pushRelay.enabled` | Sends each approval request to the approver app on iOS and Android through the Straza relay, with no Apple or Firebase account on your side. The relay token lives in the emptyDir, so every pod start registers again, and the relay allows five registrations per hour from one address. [Push delivery and connectivity]({{< relref "guides/approve/push-and-connectivity.md#the-hosted-relay" >}}) says what the relay sees. | `true` |
| `apns.existingSecret` | Mounts your own APNs key for iOS. A render that sets it while `pushRelay.enabled` is true is refused, because strazad refuses two senders for one platform at boot. | empty |
| `ingress.enabled` | Renders one rule for the whole surface at one host. That is right only for a host that is already restricted, because the unauthenticated `/metrics` endpoint answers there too. | `false` |

### Values that set the shape of the install


| Value | What it does |
|---|---|
| `replicaCount` | How many strazad pods run. The standalone profile allows one. The default is `2`. |
| `postgres.enabled` | Runs the bundled single-node Postgres under the enterprise profile. Setting `postgres.dsn` or `postgres.existingSecret` replaces it, whatever this says. The default is `true`. |
| `postgres.storage` | The size of the bundled database's volume claim. The default is `20Gi`. |
| `nats.enabled` | Runs the bundled NATS server with JetStream under the enterprise profile, and setting `nats.url` replaces it. With neither, each pod runs its own bus, so the chart refuses more than one replica. The default is `true`. |
| `nats.storage` | The size of the bundled broker's volume claim. The default is `5Gi`. |
| `networkPolicy.enabled` | Renders a NetworkPolicy for each bundled backend that admits the strazad pods alone. While `demoTools.enabled` is on, it renders one more with the same rule for the demo MCP server. Your network plugin must enforce NetworkPolicy, and a cluster that runs flannel alone accepts the objects and ignores them. The default is `true`. |
| `approverTLS.enabled` | Runs the dedicated approver listener on `approverTLS.port`, 8443, with its own Service port. The render fails unless `approverTLS.existingSecret` and `approverTLS.publicUrl` are set too. The default is `false`. |
| `pushRelay.url` | The relay strazad registers with. Empty means the Straza relay at `https://push.straza.ai`, so set it only for a relay you run. Empty by default. |
| `service.type` | The type of the strazad Service. The default is `ClusterIP`. |
| `autoscaling.enabled` | Renders a HorizontalPodAutoscaler between `autoscaling.minReplicas` and `autoscaling.maxReplicas`, which scales on CPU at `autoscaling.targetCPUUtilizationPercentage`. It is off by default, with 2, 10 and 70 as the other three values. |
| `ingress.className` | The ingress class of the rule that `ingress.enabled` renders. Empty by default. |
| `ingress.annotations` | Annotations of the Ingress, a map that goes onto it as it stands. Your ingress controller reads its size limit and its time limits there. Write a number in quotes. Empty by default. |
| `ingress.host` | The host of that rule. While `ingress.enabled` is on and `publicUrl` is empty, the chart builds `publicUrl` from it, with https when `ingress.tls` is on. The default is `straza.example.com`. |
| `ingress.tls` | Adds TLS to the rule with the certificate in the Secret `<release>-straza-tls`, which you or cert-manager create. The default is `false`. |
| `demoTools.enabled` | Runs the demo MCP server of the demo stack as its own pod, so a fresh install has a server to register. While `networkPolicy.enabled` is on, a NetworkPolicy admits only the strazad pods to it, if your network plugin enforces NetworkPolicy. With `networkPolicy.enabled` set to false, every pod in the cluster can reach it. Leave it off in a real deployment. The default is `false`. |
| `demoTools.package` | The npm package and version the demo pod fetches at every start, so the node needs to reach npm. The default is `@modelcontextprotocol/server-everything@2026.7.4`. |


Two of the chart's render guards cover replicas. Scaling the standalone profile past one replica fails, because each pod would own its own SQLite store. An enterprise render with more than one replica and no shared NATS fails too.

An enterprise render without `secrets.kekExistingSecret` fails at any replica count, because a key a pod made for itself would be lost at its next restart. Its message starts `straza: profile=enterprise needs secrets.kekExistingSecret, a Secret with a 32-byte key at the data key kek.` and ends with the commands that create the Secret.

The chart publishes no approver listener by default. Turning it on requires your own certificate Secret and the public URL the phone dials, because the chart never mints the pair, as [TLS and exposure]({{< relref "guides/operate/tls-and-exposure.md" >}}) explains. On a cluster with an ingress that serves `/v1/approver/*` under a publicly trusted certificate, set `server.approverPublicUrl` in `configYaml` instead.


Under the standalone profile, also set `server.approverTLS.autoMint: false` in `configYaml`. Otherwise strazad mints an approver listener inside the pod for the pod's own address, that address wins over the ingress, and a phone's QR code is refused with a sentence that starts `strazad runs in a container and guessed the address`.

Running a guard yourself shows the wording:

{{< command terminal="Terminal" purpose="helm, render only" >}}
```sh
helm template straza deploy/helm/straza --set profile=standalone --set replicaCount=2
```
{{< /command >}}

```text
Error: execution error at (straza/templates/deployment.yaml:4:4): straza: profile=standalone cannot scale past one replica: each pod would run its own sqlite store and embedded events. Set replicaCount=1 (and autoscaling ceilings), or use profile=enterprise.
```

### An ingress for files {#an-ingress-for-files}


When a tool [sends a file]({{< relref "guides/serve-mcp-apps/send-a-file.md" >}}), all files of the call pass your ingress in one request. The NGINX ingress refuses a request body over 1 MB by default. An agent then reads that a proxy in front of the Straza server refused the file because of its size.

The chart puts the map `ingress.annotations` onto its Ingress as it stands. Add these to your values file:

```yaml
ingress:
  annotations:
    nginx.ingress.kubernetes.io/proxy-body-size: 200m
    nginx.ingress.kubernetes.io/proxy-request-buffering: "off"
    nginx.ingress.kubernetes.io/proxy-read-timeout: "300"
    nginx.ingress.kubernetes.io/proxy-send-timeout: "300"
```

Write a number in quotes, because Kubernetes takes only text there, and `off` too, because YAML reads it as false. Then run `helm upgrade` with the file. Each annotation does this:

| Annotation | Default | What it does here |
|---|---|---|
| `proxy-body-size` | `1m` | The largest request. `200m` fits a call with one file of 200 MB. One request carries all files of a call, so add them up. |
| `proxy-request-buffering` | `on` | With `off`, the file goes to strazad as it arrives. Otherwise the ingress takes in the whole file first and can write it to its disk. |
| `proxy-read-timeout` | 60 | The seconds the ingress waits for strazad to answer. A held call is quiet for up to 120 seconds. |
| `proxy-send-timeout` | 60 | The seconds between two writes to strazad. |

Both timeouts count only the time in which nothing moves, so a slow upload does not reach them while its bytes flow.

These annotations are for the NGINX ingress of the Kubernetes project. It has had no maintenance since March 2026, so take them as an example and not as a recommendation. The NGINX Ingress Controller of F5 is another product, and its annotations have other names, which begin with `nginx.org/`.

Traefik sets no size limit and passes the file on as it arrives, unless you attach its Buffering middleware. Its limit is the time: an entry point reads a whole request, body included, for at most 60 seconds, and then the upload breaks off. The agent then reads that a proxy in front of the Straza server broke it off. Raise that limit in Traefik's static configuration, here for an entry point named `websecure`:

```yaml
entryPoints:
  websecure:
    transport:
      respondingTimeouts:
        readTimeout: 600s
```

A file of 200 MB arrives within 600 seconds at 2.7 Mbit a second or faster. The value `0` removes the limit, and then a client that stalls can hold a connection to Traefik open.

## Verify


After `helm install`, the release notes print a health check against `publicUrl`. Before DNS points at the cluster, forward the Service port in one terminal and ask `/readyz` from a second one. It reports the store, the event bus, the audit relay and the audit chain. The readiness probe asks `/readyz` and the liveness probe asks `/healthz`, both on the container port, over HTTPS when `tls.existingSecret` is set. When a pod's audit relay has failed for 30 seconds without getting an audit record through, its `/readyz` answers 503 with `relay` as `unavailable`, and the Service sends that pod no calls until audit records flow again. The lines in the pod's log that start with `relay: drain` tell you why. The same holds for `chain` when the worker that writes the audit chain has failed for 30 seconds without writing a record, and there the lines that start with `audit: append batch`, `The audit consumer stopped` or `The audit consumer cannot start` tell you why.

{{< command terminal="Terminal 1" purpose="port-forward, keep it running" >}}
```sh
kubectl -n straza port-forward svc/straza-straza 8420:8420
```
{{< /command >}}

{{< command terminal="Terminal 2" purpose="check" >}}
```sh
curl -sk https://localhost:8420/readyz
```
{{< /command >}}

{{< see >}}`{"status":"ok","components":{"bus":"ok","chain":"ok","relay":"ok","store":"ok"}}`, the same body the standalone server returns.{{< /see >}}


Two replicas, the default, can start together on a new database or on a database that an earlier release migrated. When one is migrating as the other starts, the other logs `another strazad is migrating this database, so this one waits for it` and goes on when the first is done. The store keeps one active signing key for sessions and one for policy snapshots between them.


A pod's log is gone after a redeploy, so send it to a log store if you want to look back. Each line names its pod in the field `pod`.

## Upgrade and roll back {.nostep}


`helm upgrade` with a newer chart or `image.tag` rolls the Deployment, and each new pod migrates the store at start, as [Backup and upgrade]({{< relref "guides/operate/backup-and-upgrade.md" >}}) describes. A pod that starts while another one migrates waits for it, because both take one lock in the database. A pod of an earlier release takes the same lock, so an old pod and a new pod never migrate at the same time. The chart keeps the default rolling update, so for a moment an old pod and a new pod serve side by side. The upgrade from 2.2.0 to 2.3.0 is the exception. A 2.2.0 pod crashes on the signing keys a 2.3.0 pod has sealed, so stop every 2.2.0 pod before the first 2.3.0 pod starts, as [its upgrade steps]({{< relref "guides/operate/backup-and-upgrade.md#upgrade-from-220-to-230" >}}) say.

For the upgrade from 2.5.0 to 2.6.0, follow [its upgrade steps]({{< relref "guides/operate/backup-and-upgrade.md#upgrade-from-250-to-260" >}}). The 2.6.0 chart names a newer NATS image and gives NATS more memory. For the upgrade from 2.4.0 to 2.5.0, follow [its upgrade steps]({{< relref "guides/operate/backup-and-upgrade.md#upgrade-from-240-to-250" >}}). A 2.4.0 pod does not start a REST API server, and the way back deletes data. For the upgrade from 2.3.0 to 2.4.0, follow [its upgrade steps]({{< relref "guides/operate/backup-and-upgrade.md#upgrade-from-230-to-240" >}}), because its first start can take minutes and the 2.4.0 chart gives a starting pod one hour.

Run these commands from a clone of the release you upgrade to, with the values of your install. The first two commands scale the Deployment to zero and wait until its pods are gone, and only the upgrade from 2.2.0 to 2.3.0 needs them. For every other upgrade, run `helm upgrade` and `kubectl rollout status` alone.


{{< command terminal="Terminal" purpose="kubectl and helm against the cluster" >}}
```sh
kubectl -n straza scale deployment/straza-straza --replicas=0
kubectl -n straza wait --for=delete pod -l app.kubernetes.io/name=straza,app.kubernetes.io/instance=straza --timeout=2m
helm upgrade straza deploy/helm/straza --namespace straza \
  --set publicUrl=https://straza.example.com \
  --set oidc.issuer=https://idp.example.com/realms/prod \
  --set secrets.kekExistingSecret=straza-kek \
  --set tls.existingSecret=straza-tls \
  --set postgres.passwordSecret=straza-db-password
kubectl -n straza rollout status deployment/straza-straza --timeout=3m
```
{{< /command >}}

{{< see >}}`deployment "straza-straza" successfully rolled out`. After the scale to zero, no pod answers until the first new pod is ready, 12 seconds in a test with two replicas. Without the scale to zero, the pods roll one at a time and keep serving calls.{{< /see >}}

`helm upgrade` sets the replica count back from `replicaCount`. With `autoscaling.enabled` the Deployment carries no replica count, so it stays at zero, and the autoscaler does not scale up a Deployment at zero. Scale it back to `autoscaling.minReplicas` yourself, with `kubectl -n straza scale deployment/straza-straza --replicas=2` for the default of two.

A plain `helm upgrade` without the scale to zero also ends with a sealed database and the same keys. Each 2.2.0 pod that is still running at its next key reload, which comes every 30 seconds, crashes with `panic: ed25519: bad seed length`, and the rollout finishes by itself. In three such upgrades with two replicas, clients saw between 0 and 6 seconds of refused connections. More replicas were not tested.


A rollback moves the schema down with the newer image before the older one starts, because an older strazad refuses a database that a newer one migrated. This release carries migrations 37 to 60. Each step down gives up what its migration added, and [Backup and upgrade]({{< relref "guides/operate/backup-and-upgrade.md#roll-back" >}}) lists every step. These are the steps back to 2.3.0:

| Step | What strazad forgets |
|---|---|
| 60 to 59 | The index that finds a user by a name in any upper and lower case. No row changes. |
| 59 to 58 | The Overview's approved calls by tool, until the next upgrade. |
| 58 to 57 | The conversations of the Transcripts page. The next upgrade builds them again from the sessions, the recorded text and the audit log, which stay. |
| 57 to 56 | Each approver device that still waits for its confirmation on a phone or was denied. The person sets it up again. |
| 56 to 55 | The conversation of each session and the subagent of each recorded turn. When a bucket keeps the recorded text, the older server can report text recorded since the upgrade as missing. |
| 55 to 54 | The kind `service_token` and the limit of one stored secret for each owner. Only a server's and a role's secrets change: one stored for a kind its server's manifest no longer names is deleted, and every other `service_token` secret becomes `static` again. |
| 54 to 53 | Every REST API server, deleted with its stored secrets, its roles, their memberships and access rows. With an image newer than 2.5.0, the audit record of the step names the servers and the roles. |
| 53 to 52 | A pending approval request with a newer twin under another policy set. It is marked expired, and its call asks again. |
| 52 to 51 | The Overview's hourly counts, until the next upgrade. |
| 51 to 50 | The type of each audit record. The next upgrade writes it into every record again. |
| 50 to 49 | Which approver token each device's current one replaced. A replaced token that was still accepted is refused. |
| 49 to 48 | Each phone's app version and build. |
| 48 to 47 | Which approver token is each device's current one. A token that a renewal replaced works again until it expires. |

A release older than migration 37 comes back only through a restore of the database.

The commands set two shell variables. `NEW_IMAGE` is the image you upgraded to. `REVISION` is the Helm revision that ran the release you return to. The example's 1 is right only for an install that began with that release. `helm -n straza history straza` lists the revisions, and `helm -n straza get values straza --revision 1` shows the values of one, `image.tag` included when you set it. The loop names each migration to step down to, newest first. From 2.6.0 back to 2.5.0, those are 59, 58, 57, 56 and 55. To go on back to 2.4.0, add 54, 53 and 52 at the end of the list, for 2.3.0 add 51, 50, 49, 48 and 47 after them, and for 2.2.0 also 46, 45, 44, 43 and 42.

Take three steps:

1. Scale the Deployment to zero. `strazad migrate` cannot see other pods. A pod left running can keep serving from memory what a step down deleted, until a change made on another pod makes it reload. A pod that restarts migrates the database up again.
2. Run `strazad migrate --to` once per migration in a pod built from the release's own pod spec, so that it reads the same database settings and passes the same NetworkPolicy. With an image newer than 2.5.0, each run leaves a `database.step-down` record of what it deleted, which reaches the audit log when strazad starts again.
3. Roll the release back to the named revision.

{{< command terminal="Terminal" purpose="kubectl against the cluster" >}}
```sh
NEW_IMAGE=ghcr.io/strazahq/straza:2.6.0
kubectl -n straza scale deployment/straza-straza --replicas=0
kubectl -n straza wait --for=delete pod -l app.kubernetes.io/name=straza,app.kubernetes.io/instance=straza --timeout=2m
for TARGET in 59 58 57 56 55; do
  kubectl -n straza get deployment straza-straza -o json \
    | jq --arg to "$TARGET" --arg image "$NEW_IMAGE" '{apiVersion: "v1", kind: "Pod",
           metadata: {name: "straza-migrate", labels: .spec.template.metadata.labels},
           spec: (.spec.template.spec | .restartPolicy = "Never"
             | .containers[0].image = $image
             | .containers[0].args = ["migrate", "--to", $to, "--profile", "enterprise"]
             | del(.containers[0].readinessProbe, .containers[0].livenessProbe))}' \
    | kubectl -n straza apply -f -
  kubectl -n straza wait --for=jsonpath='{.status.phase}'=Succeeded pod/straza-migrate --timeout=2m || break
  kubectl -n straza logs pod/straza-migrate
  kubectl -n straza delete pod straza-migrate
done
```
{{< /command >}}

{{< see >}}Two log lines per run: the migration it undoes, and a sentence that names the migration the database is at now, the next step back and the release to start. A run to 46 adds a line that starts `Opened` and counts the signing keys it stored unsealed for the older server.{{< /see >}}

When the last run says that the database is at the migration you want, roll the release back:

{{< command terminal="Terminal" purpose="helm against the cluster" >}}
```sh
REVISION=1
helm -n straza rollback straza "$REVISION"
```
{{< /command >}}

`NEW_IMAGE` goes into the pod itself, because after a `helm rollback` that ran too early the Deployment holds the older image, whose migrate refuses with `knows migrations up to 55`. `REVISION` goes into the rollback, because `helm rollback` without one returns to the previous revision, and after any later `helm upgrade` that is a revision of the newer image, whose pods migrate the database back up and seal the keys again.

The scale returns before the old pods exit, so the first `wait` holds the migrate pod back until no strazad pod serves. Its label selector matches the strazad pods only, since the bundled backends carry the names `straza-nats` and `straza-postgres`. The pod carries the template's labels, which the NetworkPolicy admits, and no ReplicaSet adopts it, because it lacks the hash label a ReplicaSet selects on.

When a run refuses, the pod fails, `kubectl wait` runs out of time and the loop stops with the pod in place. `kubectl -n straza logs pod/straza-migrate` then names what to fix. Delete the pod, fix the cause, and run the loop again with its list starting at the migration the log names.

Rolling back to the named revision brings back the older image, the replica count and the older chart's NATS image and memory limit. When those differ, the bundled NATS pod restarts as well. With `autoscaling.enabled` the Deployment carries no replica count, and the autoscaler does not scale a Deployment at zero. Scale it back to `autoscaling.minReplicas` yourself, with `kubectl -n straza scale deployment/straza-straza --replicas=2` for the default of two. [Backup and upgrade]({{< relref "guides/operate/backup-and-upgrade.md" >}}) compares this way back with a restore.

{{< fails >}}
`the database is at migration 60, and this strazad knows migrations up to 55, so it did not start`
: A 2.5.0 pod started on a database that 2.6.0 migrated, usually because `helm rollback` ran before the migrate pods. Take the three steps above, which move the database down to 55 with the 2.6.0 image and then roll back. The loop names the newer image, so it works while the Deployment holds the older one.

`strazad: store: migrate up: no migration found for version 52: read down for version 52 migrations/postgres: file does not exist`
: A 2.3.0 pod started on a database above its newest migration, 47. 2.3.0 does not check the database's migration itself, so the line comes from its migration library and names the migration the database is at. Run the loop down to 47 with the newer image, then roll back.
{{< /fails >}}

## Replace the key-encryption key {.nostep}


The replacement on [Keys, certificates and tokens]({{< relref "security/keys-certificates-and-tokens.md#back-up-and-rotate-by-procedure" >}}) moves the signing keys to a new key with `strazad reseal-signing-keys` while no replica runs. On Kubernetes that command runs in a pod built from the Deployment's own pod spec, with the old key at its usual path and the new key from a second Secret beside it.

{{< command terminal="Terminal" purpose="kubectl against the cluster" >}}
```sh
kubectl -n straza scale deployment/straza-straza --replicas=0
kubectl -n straza wait --for=delete pod -l app.kubernetes.io/name=straza,app.kubernetes.io/instance=straza --timeout=2m
head -c 32 /dev/urandom > kek-new.bin
kubectl -n straza create secret generic straza-kek-new --from-file=kek=kek-new.bin
kubectl -n straza get deployment straza-straza -o json \
  | jq '{apiVersion: "v1", kind: "Pod",
         metadata: {name: "straza-reseal", labels: .spec.template.metadata.labels},
         spec: (.spec.template.spec | .restartPolicy = "Never"
           | .containers[0].args = ["reseal-signing-keys", "--new-kek-file", "/etc/straza/secret.key.new", "--profile", "enterprise"]
           | .containers[0].volumeMounts += [{name: "kek-new", mountPath: "/etc/straza/secret.key.new", subPath: "kek", readOnly: true}]
           | .volumes += [{name: "kek-new", secret: {secretName: "straza-kek-new"}}]
           | del(.containers[0].readinessProbe, .containers[0].livenessProbe))}' \
  | kubectl -n straza apply -f -
kubectl -n straza wait --for=jsonpath='{.status.phase}'=Succeeded pod/straza-reseal --timeout=2m
kubectl -n straza logs pod/straza-reseal
kubectl -n straza delete pod straza-reseal
```
{{< /command >}}

```text
Sealed 2 signing keys under the key in /etc/straza/secret.key.new.
Put that file in place of /etc/straza/secret.key on every replica, then start strazad.
```

{{< see >}}Both lines. The count is every signing key a start opens, two on a database without a client assertion key.{{< /see >}}

Then put the new key into the same Secret, delete the second one and start the replicas. The same Secret name keeps every Helm revision pointing at the key the database is sealed with, so a later `helm rollback` cannot mount an old key.

{{< command terminal="Terminal" purpose="kubectl against the cluster" >}}
```sh
kubectl -n straza create secret generic straza-kek --from-file=kek=kek-new.bin --dry-run=client -o yaml | kubectl -n straza apply -f -
kubectl -n straza delete secret straza-kek-new
kubectl -n straza scale deployment/straza-straza --replicas=2
kubectl -n straza rollout status deployment/straza-straza --timeout=3m
```
{{< /command >}}

`kubectl apply` warns that the Secret is missing the `kubectl.kubernetes.io/last-applied-configuration` annotation, because `kubectl create` made it, and adds the annotation. Scale to your own `replicaCount`, or to `autoscaling.minReplicas` with the autoscaler on. The pods start on the same signing keys, so `/.well-known/straza/jwks.json` and `/.well-known/straza/snapshot-keys.json` serve the same documents as before, and in a test with two replicas no pod served for 17 seconds. Keep a copy of `kek-new.bin` apart from the database backups, delete it here, and set every stored secret again, as steps 6 and 7 of that procedure say.

## Undo {.nostep}


`helm -n straza uninstall straza` removes the Deployment, the Services and the StatefulSets and keeps their persistent volume claims. The namespace and the three Secrets you created stay as well, so a reinstall over the old data finds the same database password and the same key-encryption key. `kubectl delete namespace straza` removes all of it, the claims included. The shape these pods run is [The enterprise shape]({{< relref "guides/operate/enterprise-shape.md" >}}).

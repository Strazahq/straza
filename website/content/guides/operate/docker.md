---
title: Docker
description: Run a standalone strazad in a container, with all of its state on one named volume you can back up.
summary: >-
  The release image holds `strazad` and `strazactl`, runs as user 65532 and keeps all its state
  in `/var/lib/straza`, which you mount as one named volume owned by that user. Its default
  command is the enterprise profile, so a standalone container passes `serve --profile
  standalone`. Back up that volume and you hold the whole standalone server.
pagetype: how-to
weight: 20
draft: false
tested:
  version: v1.1.0-117-g106081a8
  platform: Linux with Docker Engine 29.4.0 ran the inspect command and a listing of the image's files against an image built from deploy/Dockerfile, the volume ownership step and the volume removal with busybox:1.36 on a scratch volume, and docker compose config on the enterprise compose file. The permission-denied line and the list of what the data directory holds come from strazad at the tested version in an Alpine 3.20 container. Docker Desktop on a Mac ran the phone steps against an image built from this repository. Those are the loopback-only command with its refusal of a phone QR, the command with the URL on a fresh volume with its QR and certificate read from the host, the URL set after the first start with the certificate refusal and the start warning, the busybox clear, --network host, and the way back in this page's order. The address lookup ran on an Ubuntu 26.04 virtual machine. The pull, the run, the log, the verify block and the container removal did not run against the release image
  except: the release image itself, the enterprise compose file, a Linux Docker host and a phone scan
  date: 2026-10-06
applies_to: both
who: Operator of the Docker host
where: Terminal with Docker Engine
steps: true
keywords: docker container volume image uid
---


You run a standalone strazad in a container on a Docker host, with its state on one named volume. You need Docker Engine, and `jq` for one check. At the end the server answers on `127.0.0.1:8420` as an unprivileged user, and everything it wrote sits on the volume.

The image is built from scratch and holds the `strazad` and `strazactl` binaries, a bundle of public certificate authorities, and the license and notice files under `/licenses/`. It has no shell and no package manager. The process keeps everything it writes in one directory that you mount as a volume.

{{< note title="This page starts one standalone server" >}}The image defaults to the enterprise profile, so the run command below passes `serve --profile standalone`. For Postgres, NATS and an external identity provider, read [Run the enterprise profile](#run-the-enterprise-profile).{{< /note >}}

## Know the image


The release image is `ghcr.io/strazahq/straza`, built from `deploy/Dockerfile` in the repository and tagged with each release version and `latest`. Pull the release and inspect it before running it.

{{< command terminal="Terminal" purpose="on the Docker host" >}}
```sh
docker pull ghcr.io/strazahq/straza:2.6.0
docker inspect --format 'user={{.Config.User}} entrypoint={{json .Config.Entrypoint}} cmd={{json .Config.Cmd}} volumes={{json .Config.Volumes}} exposed={{json .Config.ExposedPorts}} env={{json .Config.Env}}' ghcr.io/strazahq/straza:2.6.0
```
{{< /command >}}


The answer shows four facts that shape every deployment:

| Fact | What it means for you |
|---|---|
| The user and group are `65532`, the id the distroless images call nonroot. | The volume must belong to 65532 before the first start. |
| The data directory is `/var/lib/straza`, set through `STRAZA_DATA_DIR` and declared as a volume. | Mount your named volume there. |
| The default command is `serve --profile enterprise --listen 0.0.0.0:8420`, the enterprise profile on every interface of the container. | A standalone container passes its own `serve` arguments. |
| Only port 8420 is exposed. | A phone reaches the approver listener on 8443 only when you publish that port and set its address before strazad mints its certificate, as [Pair phones with this server](#pair-phones-with-this-server) shows. |

## Hand the volume to the runtime user


Docker creates a named volume owned by root, and a process running as 65532 cannot write into it. Create the volume and change its owner once with a throwaway container, the same step the compose file in the repository runs as an init service.

{{< command terminal="Terminal" purpose="on the Docker host" >}}
```sh
docker volume create straza-data
docker run --rm -v straza-data:/var/lib/straza busybox:1.36 chown -R 65532:65532 /var/lib/straza
```
{{< /command >}}

{{< see >}}The `chown` prints nothing when it succeeds.{{< /see >}}

## Run the standalone profile


Start the container with the volume, the port published on the loopback address of the host, and the standalone profile. Two flags matter:

- `--listen 0.0.0.0:8420`, because the profile's default binds the container's own loopback address, which nothing outside the container reaches.
- `--stop-timeout 30`, so strazad can finish requests and write its last audit records, which Docker's default of 10 seconds can cut short.

This command serves the console and the API on the host only. If phones are to pair with this server, use the command in [Pair phones with this server](#pair-phones-with-this-server) instead, because the address the phones dial must be set before strazad mints its certificate at the first start.

{{< command terminal="Terminal" purpose="on the Docker host" >}}
```sh
docker run -d --stop-timeout 30 --name straza -v straza-data:/var/lib/straza -p 127.0.0.1:8420:8420 ghcr.io/strazahq/straza:2.6.0 serve --profile standalone --listen 0.0.0.0:8420
docker logs straza
```
{{< /command >}}

{{< see >}}The last line of the log is `strazad serving` with the profile `standalone` and the public URL `http://127.0.0.1:8420`.{{< /see >}}


The log is one JSON object per line. On a first boot it records these lines, among others:

- the approver TLS pair minted under `/var/lib/straza/approver-tls`
- `store ready` with the driver `sqlite`
- the password of the bootstrap admin `admin` and of the emergency account `break-glass`
- `event bus ready` with `embedded` set to true
- the approver listener on port 8443

{{< now title="Save both passwords from your log now" >}}Neither password is shown again.{{< /now >}}

If you publish another host port, also set `-e STRAZA_PUBLIC_URL=http://127.0.0.1:PORT` with that port, because clients on this host use that address. The approver URL in the log is the container's own address on Docker's network, which a phone cannot dial.


{{< fails >}}
`strazad: strazad cannot take the lock file straza.db.strazad.lock in the data folder /var/lib/straza (permission denied), so it did not start.`
: The volume still belongs to root, so the container stopped at once, and the sentence goes on with what the user strazad runs as must be able to do. Run the `chown` of [Hand the volume to the runtime user](#hand-the-volume-to-the-runtime-user), then `docker rm straza` and start it again.

`strazad: another strazad process is running on the data folder /var/lib/straza, so this one did not start. Stop the other process, or give this one a data folder of its own with --data-dir`
: One database takes one strazad, and by default the database sits in the volume. While a strazad runs, it holds a lock on `straza.db.strazad.lock` beside the database. Stop the other container that uses the volume, or give this one a volume of its own.
{{< /fails >}}

## Verify


Ask the server from the host, then confirm which user owns the process and what landed in the volume.

{{< command terminal="Terminal" purpose="on the Docker host" >}}
```sh
curl -s http://127.0.0.1:8420/version | jq -c '{version, profile}'
docker top straza -o uid,pid,cmd
docker run --rm -v straza-data:/v:ro busybox:1.36 ls -ln /v
```
{{< /command >}}


{{< see >}}The image's version with the profile `standalone`, the process running as UID 65532, and every entry of the volume owned by 65532.{{< /see >}}

The volume holds `approver-tls`, `apps`, `nats`, `secret.key`, and `straza.db` with its `-shm` and `-wal` files, its `-tmp` folder and its lock file `straza.db.strazad.lock`. Those are the approver certificate pair, the empty apps directory, the embedded event bus's storage, the key-encryption key for stored credentials, and the SQLite store with its write-ahead log, a folder for its temporary files and its lock file. Back up the volume as a whole and you have the standalone server, as [Backup and upgrade]({{< relref "guides/operate/backup-and-upgrade.md" >}}) shows.

## Pair phones with this server {.nostep}


A phone dials the approver listener on port 8443 at the address in its [QR code]({{< relref "guides/approve/phone.md" >}}). The app accepts only a certificate that names that address. strazad mints that certificate at its first start, for the URL it has then. In a container on Docker's default network it can only guess an address on that network, so you set the URL yourself before the first start.

On a Linux Docker host, put the host's address on your network in a shell variable. The `ip route get` line asks which source address the host would use to reach an outside address. It sends nothing.

{{< command terminal="Terminal" purpose="on the Docker host" >}}
```sh
HOST_IP=$(ip -4 route get 1.1.1.1 | awk '{for (i = 1; i < NF; i++) if ($i == "src") print $(i + 1)}')
echo "$HOST_IP"
```
{{< /command >}}

{{< see >}}One IPv4 address, such as `192.168.5.15`. Phones on the same network must reach it.{{< /see >}}

With Docker Desktop on a Mac, `HOST_IP=$(ipconfig getifaddr en0)` puts the Mac's address on its first network port in the variable, such as `192.168.100.137`, the address of the examples below. If it prints nothing, try `en1`.

Start the container on a fresh volume that belongs to 65532. This command publishes port 8443 on the host's addresses and sets the URL. The console and the API stay on loopback.

{{< command terminal="Terminal" purpose="on the Docker host" >}}
```sh
docker run -d --stop-timeout 30 --name straza -v straza-data:/var/lib/straza -p 127.0.0.1:8420:8420 -p 8443:8443 -e STRAZA_APPROVER_TLS_PUBLIC_URL="https://$HOST_IP:8443" ghcr.io/strazahq/straza:2.6.0 serve --profile standalone --listen 0.0.0.0:8420
docker logs straza
```
{{< /command >}}

{{< see >}}`approver TLS pair minted`, then `approver surface serving` with `publicUrl` set to your address, such as `https://192.168.100.137:8443`.{{< /see >}}

A phone's QR code now carries that address. If you run the container with `--network host`, strazad still refuses the address it guesses, so set `STRAZA_APPROVER_TLS_PUBLIC_URL` there too.

{{< fails >}}
`strazad runs in a container and guessed the address 172.17.0.2, which a phone outside the container cannot dial. Set server.approverTLS.publicUrl (env STRAZA_APPROVER_TLS_PUBLIC_URL) to an https URL the phone reaches, publish that port, restart strazad, and mint again`
: The container started without the URL, so strazad refuses to create a phone's QR code until you follow [Set the address after the first start](#set-the-address-after-the-first-start).
{{< /fails >}}

### Set the address after the first start


A container that started without the URL keeps the certificate it minted then. That certificate does not name your address. Remove the container and clear the certificate folder on the volume. The image has no shell, so a throwaway container clears the folder. Then create the container again with the port and the URL. The last `docker run` uses `HOST_IP` from the step above.

{{< command terminal="Terminal" purpose="on the Docker host" >}}
```sh
docker stop straza
docker rm straza
docker run --rm -v straza-data:/var/lib/straza busybox:1.36 rm -rf /var/lib/straza/approver-tls
docker run -d --stop-timeout 30 --name straza -v straza-data:/var/lib/straza -p 127.0.0.1:8420:8420 -p 8443:8443 -e STRAZA_APPROVER_TLS_PUBLIC_URL="https://$HOST_IP:8443" ghcr.io/strazahq/straza:2.6.0 serve --profile standalone --listen 0.0.0.0:8420
docker logs straza
```
{{< /command >}}

{{< see >}}`approver TLS pair minted`, then `approver surface serving` with your address and a new `pin`.{{< /see >}}

Clearing the folder does not touch the store, the accounts or their passwords. A phone that enrolled with this server before must [be revoked and enroll again]({{< relref "guides/operate/tls-and-exposure.md#replace-the-approver-certificate" >}}), because the new certificate has a new pin.

{{< fails >}}
`the auto-minted approver TLS certificate does not name 192.168.100.137, the address this QR advertises, so the phone app would refuse the TLS handshake right after scanning. Delete the approver-tls directory under the server data dir and restart strazad to mint a certificate that names it; enrolled approver devices must then re-enroll`
: Your container has the URL, but the old certificate is still on the volume. Its start log has the warning `persisted approver TLS certificate does not name the advertised host; the phone app refuses that handshake after scanning the QR`. Run the `busybox` line above, then `docker restart straza`. strazad then mints a certificate that names your address.
{{< /fails >}}

## Run the enterprise profile {.nostep}


The enterprise profile keeps its store in a Postgres database, signs people in through an external login provider and, once it runs more than one replica, shares a NATS server with JetStream between them. Each is named through environment variables.

A minimal working example is the compose file at `deploy/compose/docker-compose.yaml` in the repository. It holds:

- a `postgres:16` service
- a `nats:2.15.4` service started with JetStream on a volume
- the ownership init step from above
- strazad with `STRAZA_STORE_DRIVER=postgres`, `STRAZA_STORE_DSN` pointing at the database and `STRAZA_EVENTS_URL=nats://nats:4222`

Before `docker compose up`, set `STRAZA_OIDC_ISSUER` and `STRAZA_OIDC_CLIENT_ID`, which the file has commented out, to your identity provider. Add `STRAZA_PUBLIC_URL` with the address clients dial, because the default `http://127.0.0.1:8420` works only on the host itself. Then set up [the first admin]({{< relref "evaluate/identity-and-your-iga.md#the-first-admin-on-enterprise" >}}).

{{< details summary="When Postgres or NATS is not up yet" >}}

In that file, strazad starts once Postgres reports healthy, and not after NATS. While NATS is not up yet, strazad logs `strazad cannot reach NATS at nats://nats:4222 yet` and tries again every 2 seconds for up to 60 seconds. A compose file without the health check gets the same wait for Postgres. When a backend stays silent for 60 seconds, strazad stops with a sentence that names it, and Docker starts it again. [Read the server log]({{< relref "guides/operate/doctor-and-logs.md#read-the-server-log" >}}) lists each line of the wait.

strazad, `postgres` and `nats` run with `restart: unless-stopped`, so Docker starts them again when they stop on an error or are killed for memory, and after a restart of Docker or of the host.
{{< /details >}}


At the identity provider, Straza's client takes two redirects. The console and the self-service page return to the address people open the console at, followed by `/console/signin`, such as `https://straza.example.com/console/signin`. `straza enroll` returns to `http://127.0.0.1/callback` on a port each sign-in picks, or on the port `STRAZA_OIDC_LOOPBACK_PORT` fixes for a provider that matches ports exactly. [Entra ID login]({{< relref "guides/connect-identity/entra-login.md" >}}), [Okta login]({{< relref "guides/connect-identity/okta-login.md" >}}) and [Keycloak login]({{< relref "guides/connect-identity/keycloak-login.md" >}}) show where each provider takes them.

With the store and the event stream in their own services, the data volume keeps only what strazad mints at first boot: the key-encryption key unless you mount one, the empty apps directory and, in the repository compose file, the push relay token and the WebPush key. Back up the volume with the database.


Settings without an environment variable, such as sinks and delegated admin areas, ride a config file: mount it read-only and point `STRAZA_CONFIG` at it, as the Helm chart does with `/etc/straza/straza.yaml`. Environment variables still win over the file. The shape with several replicas, one database and one event bus is [The enterprise shape]({{< relref "guides/operate/enterprise-shape.md" >}}).

## Undo {.nostep}


Stop and remove the container. If you want nothing left, remove the volume as well.

{{< command terminal="Terminal" purpose="on the Docker host" >}}
```sh
docker rm -f straza
docker volume rm straza-data
```
{{< /command >}}

Removing the volume deletes the approver certificate with the rest, so every phone that enrolled against this container enrolls again after the next first boot.

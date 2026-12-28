---
title: Backup and upgrade
description: Take a backup that restores the whole server, restore it and rehearse the restore, upgrade strazad without logging anyone out, and know the way back.
summary: >-
  A backup is the store, SQLite or Postgres, plus three key files beside it: the key-encryption
  key, the approver TLS pair and the WebPush key. An upgrade restarts on the newer binary, which
  migrates the store at boot, and `strazad migrate --to` or a restore is the way back. Only an
  upgrade from 1.1.2 to 2.0.0 makes people enroll again.
pagetype: how-to
weight: 70
draft: false
tested:
  version: v1.0.0-1500-g0cd3e356
  platform: Alpine 3.20 containers in the standalone profile, laid out as the standalone host guide describes. One container ran the backup, two restores that left out secret.key and approver-tls, a restore without secret.key over a store that held a client assertion key, the restore steps, the Verify list with a governed tool call and straza doctor on a client enrolled before the backup, the upgrade block with a copy of the same build standing in for the new binary because no later release exists, the migrate refusal and the refusal of a store set to version 30. A second container ran the drill, where a form post with the admin password stood in for the browser sign-in. The pg_dump and pg_restore commands and dropdb ran against a Postgres 16 container with strazad in the standalone profile on that database. The enterprise profile, Kubernetes, the WebPush key, the apps export and the console sentences were not run. On 2026-10-21 the two straza doctor outputs were captured again in a third Alpine container with a working tree of the background service as v1.0.0-1570-gaf326165-dirty, where straza service ran with STRAZA_HOME, alice enrolled and started a session before a copy of the data directory was put back, and admin enrolled and started one session after it. That container also put a copy of a service's state directory back and saw the next session start refused as a copied machine. The upgrade text for older clients was not run, and the section Upgrade from 1.1.2 to 2.0.0 was written from the code on 2026-11-01 and not walked. The Windows sentences were written from the code on 2026-10-22 and 2026-10-23 and not run by these steps. On 2026-10-26 a test script installed MSIs built from the source tree at v1.0.0-1600-g3c02a286 on a Windows 10 machine, upgraded one while hooks ran, saw an older one refused, and uninstalled and purged them. The macOS sentences were written from the code on 2026-10-26. An unsigned package built from the source tree was upgraded in place, uninstalled, installed again and purged in a macOS 26.6.2 virtual machine on 2026-10-26 at v1.0.0-1610-g366fac50, by a test script and not by these steps. On 2026-10-27 the same script did the same with a pkg built at v1.0.0-1615-g272946e5, signed with the Developer ID and notarized by Apple
  except: the enterprise, Kubernetes and Windows steps, the WebPush key, the console, and the upgrade from 1.1.2 to 2.0.0, written from the code
  date: 2026-10-07
applies_to: both
who: Whoever is on call for the server
where: Terminal on the strazad host, or your Postgres and Kubernetes tooling
steps: true
keywords: backup upgrade migration migrate restore rollback vapid kek drill pg_dump pg_restore disaster recovery package remove purge decommission macos pkg uninstall major release 2.0.0 1.1.2 redirect re-enroll
---


You back up the state strazad depends on and upgrade the binary, as whoever is on call for the server. You work in a terminal on the strazad host, or with your Postgres and Kubernetes tooling. At the end the new build runs on the same store, nobody had to log in again, and you hold a backup that restores the whole server. The upgrade from 1.1.2 to 2.0.0 is the exception, because every machine gets a new client and every person enrolls again, as [Upgrade from 1.1.2 to 2.0.0](#upgrade-from-112-to-200) shows.

The store is the record, a SQLite file in the standalone profile and a Postgres database in the enterprise profile. Users, roles, policy, sessions, the signing keys and the hash-chained audit log all live in it. Three files outside the store matter as much, the key-encryption key and two key pairs that clients pinned. After a restore that brings the store back without them, strazad cannot open the stored credentials, and the clients that pinned the pairs are stranded.

An upgrade is a restart on a newer binary, which migrates the store forward at boot. The way back is `strazad migrate --to`, run with the newer binary before the older one starts, or a restore of the backup you took before the upgrade. A strazad newer than 2.5.0 records each step of `strazad migrate --to` back in the audit log, with what the step deleted. Rehearse that restore on a spare host, so the steps are known before an outage needs them.

## Know what to back up


Up to six things make up a deployment, and each fails differently when it is missing after a restore:

| What | Where it lives | What breaks without it |
|---|---|---|
| the store | `straza.db` in the data directory, or your Postgres database | everything: identities, policy, sessions, signing keys and the audit chain are gone |
| the key-encryption key | `secret.key` in the data directory, or `secrets.kekFile` | strazad refuses to start, because it cannot open its signing keys, and no stored credential can be opened |
| the approver TLS pair | `approver-tls/` in the data directory, or your own pair | the Straza approver app's pin no longer matches and every approver enrolls again |
| the WebPush signing key | wherever `approval.push.webpush.vapidKeyFile` points: the data volume in the repository compose file, a Secret on the chart | every browser push subscription is bound to the old key and stops receiving |
| the config file | wherever you put `straza.yaml` | the server boots with defaults, or refuses to boot when it named a missing file |
| the recorded text | the bucket in `capture.bodyStore`, when its `type` is `s3` | Straza reports the text of recorded prompts and replies as missing |


The two key pairs are the ones people forget. Both are secrets, and each is also an identity that clients pinned, so a new pair is a rotation with a cost measured in re-enrollments. Treat them like the store and never like something a fresh boot can regenerate for free.


The agent machines hold none of the server's state. On each of them `straza service`, the Straza background service, keeps every enrolled user's key and enrollment in its state directory: `/var/lib/straza-service` for the system service on Linux, `/var/db/straza-service` on macOS, `C:\ProgramData\straza-service` for the Windows service, or `$STRAZA_HOME/service` for a service started with `STRAZA_HOME` set. A person's enrollment carries a check-in counter, and a copy restored from a backup is behind the counter the server stored, so its first check-in makes the server revoke the device as a copy. Leave those directories out of the server's backup, and enroll a machine whose state is lost again with `straza enroll`. The Straza package for macOS keeps Time Machine from backing up its directory. Removing the `straza` package can delete that state, as [Remove Straza from a client machine](#remove-straza-from-a-client-machine) shows.


The manifests of your MCP servers are rows in the store, so the store backup holds them. `strazactl apps export` is no substitute, because it prints every environment value and every value that looks like a secret as `[REDACTED]`, and a file in the apps directory that still holds such a mask is refused.

## Back up a standalone server


The SQLite store runs in write-ahead-log mode, so a copy taken while the server writes can catch the database and its log at different moments. Stop the server, wait until it has exited, copy the whole data directory and the config file, and start it again.

The commands use the layout from [Standalone host]({{< relref "guides/operate/standalone-host.md" >}}), with the data directory at `/var/lib/straza` and the config file in `/srv/straza`. Name the copy after the day you take it, as the example does with 2026-09-19.

{{< command terminal="Terminal" purpose="on the strazad host" >}}
```sh
kill "$(pidof strazad)"
while pidof strazad >/dev/null; do sleep 1; done
mkdir -p /var/backups
cp -a /var/lib/straza /var/backups/straza-2026-09-19
cp /srv/straza/straza.yaml /var/backups/straza-2026-09-19.straza.yaml
du -sh /var/backups/straza-2026-09-19
ls /var/backups/straza-2026-09-19 /var/backups/straza-2026-09-19/approver-tls
```
{{< /command >}}

```text
788.0K	/var/backups/straza-2026-09-19
/var/backups/straza-2026-09-19:
approver-tls
apps
nats
secret.key
straza.db
straza.db.strazad.lock

/var/backups/straza-2026-09-19/approver-tls:
cert.pem
key.pem
```


{{< see >}}`secret.key`, `straza.db` and `approver-tls` with both of its files in the copy.{{< /see >}}

The copy holds the store, the key-encryption key and the approver pair, and its `nats` directory is the embedded event bus's storage, which comes along with the rest. A copy that holds the store and the key-encryption key together opens every key in the store, so guard it as you guard the server. The WebPush key is in the copy only when `approval.push.webpush.vapidKeyFile` points into the data directory. Start the server again with `cd /srv/straza && strazad serve`.

### Or back up an enterprise deployment


Dump the Postgres database with the tooling you already run for it, and back up the three key files: the key-encryption key, the approver TLS pair you brought, and the WebPush key. Where those files live depends on how you deploy:

- On Kubernetes all three are Secrets you created, `secrets.kekExistingSecret`, `approverTLS.existingSecret` and `webpush.existingSecret`, so a backup of the namespace's Secrets covers them.
- With the repository compose file, the key-encryption key and the WebPush key sit in the data volume, so back up the volume as well.

The signing keys for sessions and snapshots are rows in the database, sealed under the key-encryption key, so a dump opens them only together with that key. Keep the copy of the key somewhere other than the database dumps.


If you have no database backup tooling yet, `pg_dump` takes a consistent copy while strazad keeps serving. Point the Postgres client tools at your server with the usual libpq variables, such as `PGHOST` and `PGUSER`, as the role that owns the database. The example names the database `straza`, as the repository compose file does.

{{< command terminal="Terminal" purpose="with the Postgres client tools" >}}
```sh
pg_dump --format=custom --file=straza-2026-09-19.dump straza
```
{{< /command >}}

{{< see >}}No output, and the file `straza-2026-09-19.dump` in the current directory.{{< /see >}}

The custom format is the one `pg_restore` reads in [Or restore an enterprise database](#or-restore-an-enterprise-database).

## Check for secrets stored twice {#check-for-secrets-stored-twice}


Before you upgrade from 2.4.0 or an earlier release, look for stored secrets that the database holds twice. Those releases could store a secret twice when two writes of it came at the same moment, as with a double submit or a retried request. A Replace or a Remove then changed one copy, and calls went on using the other. It can happen to any stored secret.

On the standalone host, run the query with `sqlite3` against `straza.db` in the data directory:

{{< command terminal="Terminal" purpose="on the strazad host" >}}
```sh
sqlite3 /var/lib/straza/straza.db 'SELECT a.name, c.scope, c.owner_id, count(*) FROM credentials c JOIN apps a ON a.id = c.app_id GROUP BY a.name, c.scope, c.owner_id HAVING count(*) > 1;'
```
{{< /command >}}

The query only reads, so strazad can keep running. Run the query as the user that runs strazad, or as root, because only that user may open `straza.db`.

In a container, the image holds no `sqlite3`, and `straza.db` sits in the volume. Stop the container, copy the file out and run the query on the copy. If the container was killed or crashed, start it once more first, because only a clean stop writes every change into `straza.db`:

{{< command terminal="Terminal" purpose="on the Docker host" >}}
```sh
docker stop straza
docker cp straza:/var/lib/straza/straza.db straza-check.db
sqlite3 straza-check.db 'SELECT a.name, c.scope, c.owner_id, count(*) FROM credentials c JOIN apps a ON a.id = c.app_id GROUP BY a.name, c.scope, c.owner_id HAVING count(*) > 1;'
rm -f straza-check.db straza-check.db-shm straza-check.db-wal
```
{{< /command >}}

The last line deletes the copy and the two files that `sqlite3` can leave beside it. The copy holds every stored secret in encrypted form. Then start the container again, or go on with the upgrade.

On Postgres, run the same query with `psql`, as the role that owns the database and with the libpq variables of [Or back up an enterprise deployment](#or-back-up-an-enterprise-deployment):

{{< command terminal="Terminal" purpose="with the Postgres client tools" >}}
```sh
psql --dbname=straza --command='SELECT a.name, c.scope, c.owner_id, count(*) FROM credentials c JOIN apps a ON a.id = c.app_id GROUP BY a.name, c.scope, c.owner_id HAVING count(*) > 1;'
```
{{< /command >}}

{{< see >}}No row when no secret is stored twice. `sqlite3` then prints nothing, and `psql` prints the column names and `(0 rows)`.{{< /see >}}

Each row names the server, the scope, the owner's id and the number of copies. For each row, calls may have gone on using the old value after you replaced or removed it, so replace that secret. Do it after the upgrade, because on the old release a Replace can again change the copy that calls do not use. The scope says which secret it is and what you do:

| Scope | Secret | Fix |
|---|---|---|
| `app` | The server's own secret. | Make a new secret at the provider, store it, and revoke the old one there. |
| `role` | A role's own secret, with the role's id as the owner. | Make a new secret at the provider, store it for the role, and revoke the old one there. |
| `user` | A person's pasted token or sign-in, with the person's id as the owner. | The person pastes a new token or signs in again, and revokes the old token at the provider. |
| `listing` | The server's listing credential. | Change the value in the MCP server's own configuration, then store the new one. |

[Credentials]({{< relref "guides/serve-mcp-apps/credentials.md" >}}) shows how to store a server's secret, a role's secret and the [listing credential]({{< relref "guides/serve-mcp-apps/credentials.md#listing-credential" >}}), and [Each caller's own credential]({{< relref "guides/serve-mcp-apps/caller-credentials.md" >}}) shows how a person stores their own.

At the first start of the new release, migration 55 keeps the copy that was written last for each owner and deletes the others. From then on the database refuses a second copy, so a secret cannot be stored twice again.

When you removed a secret that was stored twice, one copy stayed, and the query cannot show a single copy. So after the upgrade, look again at each secret you removed earlier. A server's or a role's secret shows on the server's Server authentication card, and the listing credential reads `Stored` on its row there. A person's token or sign-in shows as `Your token` or `Your sign-in` under **MCP servers** on that person's self-service page. Remove each one that is still there, and revoke its value at the provider.

## Upgrade


An upgrade is a restart on the new binary. At boot, before the line `store ready`, the server applies every embedded migration the store has not seen, so an upgrade needs no separate migration step. Take a backup first.

strazad applies each migration and records its version in one transaction, and it logs a line at `info` for each, such as `applying migration 53 of 55`. You can stop strazad at any point of the migrations. When you stop it, it finishes the migration that is running and exits. When you kill it, that migration is rolled back. Either way the next start goes on from where the database stands. A migration that fails is rolled back as well, and strazad stops with a sentence that names the migration the database is at.


On SQLite one database takes one strazad. While it runs, strazad holds a lock on a file beside the database, `straza.db.strazad.lock` in the data directory by default. A second `strazad serve` on the same database does not start, also when it reaches the file through a symbolic link. The lock ends when the process ends, also after a crash, and the file stays. The folder must be on a file system that supports file locks. A strazad of release 2.4 or older takes no lock, so stop it before the first start of a newer one, as the commands below do.


strazad sends its table of harness tool names to every machine with the policy, and a client reads it for a tool it does not know itself. A client of release 2.5 or older ignores the table. After the upgrade a tool that was denied as unclassified can be allowed by a rule you already have for its kind, and a tool that ran as unclassified can be denied or held by one. A rule that denies the tool by name still denies it on every 2.x client. A rule that denies all unclassified tools stops matching a tool once the client itself knows it.

Releases after 2.5 know five more tools of Codex: `collaborationspawn_agent`, `webrun`, `write_stdin`, `list_mcp_resources` and `read_mcp_resource`. To keep one of them denied, add a deny by name before you upgrade the clients. A rule that asks before every shell command also asks when Codex types into or reads from a running shell. A client of release 2.5 or older keeps sending these tools as unclassified, and strazad refuses a new rule that allows them by name, so publish such a rule before the upgrade or upgrade the client.


Upgrade every strazad before the first client. A strazad of release 2.5 or older does not bind an approval of `write_stdin` to its shell, so a newer client beside it could type the approved text into another shell. After you roll strazad back, the clients keep the newer table until the next policy publish.

For the upgrade from 2.5.0 to 2.6.0, follow [Upgrade from 2.5.0 to 2.6.0](#upgrade-from-250-to-260), because that release migrates the database, corrects how `paths` rules match and adds tools that an older client cannot use.

For the upgrade from 2.4.0 to 2.5.0, follow [Upgrade from 2.4.0 to 2.5.0](#upgrade-from-240-to-250), because that release migrates the database, deletes the extra copies of a secret stored twice and refuses a Postgres address as a SQLite store.

The upgrade from 2.3.0 to 2.4.0 has its own steps in [Upgrade from 2.3.0 to 2.4.0](#upgrade-from-230-to-240), because that release migrates the database, files every audit record at its first start and refuses older approver apps.

The upgrade from 2.2.0 to 2.3.0 has its own steps in [Upgrade from 2.2.0 to 2.3.0](#upgrade-from-220-to-230), because that release migrates the database, seals the signing keys and needs every replica stopped first.

To upgrade from 2.1.0 to 2.2.0, follow [Upgrade from 2.1.0 to 2.2.0](#upgrade-from-210-to-220), because that release migrates the database and the order of the steps matters.

To upgrade from 1.1.2 to 2.0.0, follow [Upgrade from 1.1.2 to 2.0.0](#upgrade-from-112-to-200) first, because that release also changes every governed machine and the order of the steps matters.

On the standalone host, download and verify the new release as [Install]({{< relref "guides/operate/install.md" >}}) describes. Then, from the directory that holds the new `strazad` and as the user that owns the installed one, stop the server, put the new binary in place of the old one and start it again.

{{< command terminal="Terminal" purpose="on the strazad host" >}}
```sh
kill "$(pidof strazad)"
while pidof strazad >/dev/null; do sleep 1; done
install -m 0755 strazad "$(command -v strazad)"
cd /srv/straza && strazad serve
```
{{< /command >}}

{{< see >}}The `strazad serving` line names the new version, and the `project identity` line names the same project as before the upgrade. That is the sign that the new binary found its store.{{< /see >}}


A console tab that stays open during the upgrade reloads itself once, when somebody opens another screen in it. If it cannot, it shows `Straza was upgraded while this page was open. Reload the page.` and a **Reload** button.


A later release upgrades the `straza` package the way [Install]({{< relref "guides/operate/install.md#install-the-package-on-linux" >}}) installs it, from the new release's file. The upgrade restarts `straza service` on the new binary while systemd keeps its socket open, and the service reloads the sessions it saved, so harness windows that are open keep their sessions.


On Windows a later release upgrades through its MSI, installed the way [Install]({{< relref "guides/operate/install.md#install-the-service-on-windows" >}}) installs it, while harness windows stay open. The upgrade stops `straza service` while it replaces `straza.exe` in place, then starts the service on the new binary, and the service reloads the sessions it saved. A hook that runs while the service is stopped is refused with the sentence that the background service isn't running, and the tool call does not go through. An exit code of `3010` means the upgrade succeeded and a restart finishes removing an old file that was in use. An older MSI than the installed one refuses to install.


On a Mac a later version upgrades through a new Straza package for macOS, the pkg of a later release or a package built from the source tree, installed the way [Install]({{< relref "guides/operate/install.md#install-the-service-on-macos" >}}) shows, while harness windows stay open. Every check except the one of the service's folders runs before any file lands. When a check refuses the upgrade, the old service keeps running. Otherwise the Installer replaces `/opt/straza/bin/straza`, the package then stops the old service and starts the new one, and the service reloads the sessions it saved. An upgrade from a package that kept the service's log in `/var/log/straza-service` moves the log to `/opt/straza/log`. A hook that runs while the service is stopped is refused with the sentence that the background service isn't running, and the tool call does not go through.


This release's migrations start at version 37. Only a build from before the first public release can have made a store below that version.

{{< fails >}}
`the database is at migration 30, and this strazad's migrations start at 37, so it cannot upgrade it. Upgrade the database with an earlier strazad release whose migrations reach 37, then start this one`
: 30 stands for your store's version. Start that store once on an earlier build whose migrations reach 37, wait for its `store ready` line, and stop it. Then start this release on the same store.
{{< /fails >}}


{{< fails >}}
`migration 53 failed and was rolled back, so the database is at migration 52:`
: The error follows the colon, and the sentence ends `Start strazad or run the command again when the cause is gone. If the error stays, restore the backup taken before the upgrade`. Nothing of migration 53 stayed in the database.

`the database moved to another migration while this run worked, so migration 53 was rolled back, and nothing is half done. Another strazad or another strazad migrate works on this database. Stop it, then start strazad or run the command again`
: Something else moved the database while this strazad migrated it, such as a strazad of an earlier release that still runs, or a change by hand. Nothing of migration 53 stayed. Stop the other process and start strazad again.

`the connection to the database broke while migration 53 was committed`
: This sentence comes on Postgres only. The reason follows in parentheses, and the sentence goes on to say that the database is at migration 52 or 53 and that nothing is half done. Start strazad again when Postgres is back. It goes on from where the database stands.

`the database is marked dirty at migration 51, and its tables match none of the migrations 50 to 60, so strazad did not start. Restore the backup taken before the upgrade`
: An earlier release left the mark when it was stopped or failed while it applied migration 51 or undid migration 52, or when two of its processes started together on one SQLite database. strazad compares the tables with what each migration from 50 to the newest builds. When they match exactly one, it records that migration, logs a `warn` line that starts `an earlier strazad left the database marked dirty at migration 51` and goes on. A table of your own in the database does not change the result. When they match none, as here, restore the backup you took before the upgrade.

`the table schema_migrations does not hold one migration version: it holds 2 rows, with the versions 51 and 52, so strazad cannot tell where the database stands and did not start. Restore the backup taken before the upgrade`
: Only a hand edit of `schema_migrations` leaves the table like this. Restore the backup you took before the upgrade.

`the database is marked dirty at migration 47, and its tables fit migrations 46 and 47 alike, because the step between them changes only rows, so strazad cannot tell where the database stands and did not start. Restore the backup taken before the upgrade`
: Migration 47 changes rows and no table, so the tables cannot show whether it ran. Restore the backup you took before the upgrade.

`the database is marked dirty at migration 51, and strazad could not build the tables of the migrations 50 to 60 to compare with it`
: The reason follows in parentheses. On Postgres strazad builds those tables in a schema named `straza_migration_probe`, inside a transaction that it rolls back, so its database user needs the right to create a schema in the database. Give the user that right and start strazad again, or restore the backup you took before the upgrade.

`another strazad process is running on the data folder /var/lib/straza, so this one did not start. Stop the other process, or give this one a data folder of its own with --data-dir`
: A strazad still runs on the same SQLite database. Stop it and wait until it has exited, then start the new one. When `store.dsn` names the database file, the sentence names the database instead of the data folder.

`strazad cannot take the lock file straza.db.strazad.lock in the data folder /var/lib/straza`
: The operating system's reason follows in parentheses. Make sure that the user strazad runs as can create and write that file, and that the folder is on a file system that supports file locks, then start strazad again.
{{< /fails >}}


In a container, remove the container and start it again from the new image with the same volume and the same arguments, as [Docker]({{< relref "guides/operate/docker.md" >}}) shows. On Kubernetes, `helm upgrade` with the new `image.tag` rolls the pods, as [Kubernetes with Helm]({{< relref "guides/operate/kubernetes-with-helm.md" >}}) shows. In the enterprise shape a replica that does not know a session reads it from the database once, so a rolling restart ends no session, as [The enterprise shape]({{< relref "guides/operate/enterprise-shape.md" >}}) explains. During the upgrade from 2.3.0 to 2.4.0, a pod that still runs 2.3.0 can answer a session with a 401, because 2.3.0 does not read a session from the database. The client then checks in again with the same token. The upgrade from 2.2.0 to 2.3.0 is the exception, because every replica stops before the first 2.3.0 replica starts.


While replicas of 2.5.0 and of a newer release run side by side, change no roles. A role change in that time can make the MCP calls of a running agent fail with Unauthorized until all replicas are replaced. In that time a 2.5.0 replica also logs `The hourly decision count stopped this pass at a store error` every 5 seconds. The newer replica does that count, so there is nothing to do.

## Verify


Four checks close an upgrade:

1. `/version` or `strazactl status` reports the new build, or `dev` for a strazad built by the repository's compose file.
2. `strazactl audit verify` re-hashes the chain and reports it intact.
3. A governed session's next tool call decides normally.
4. `straza doctor` on a client machine shows the server line green with the new version.

strazactl reads the server's address from `STRAZA_SERVER` or `--server`. The example uses the address of the standalone host. `strazactl audit verify` also needs an admin API token that holds `audit:read`, which you mint in the console as [Mint an admin API token]({{< relref "guides/console/settings.md#mint-an-admin-api-token" >}}) shows. `read -rs` reads the token you paste without showing it and keeps it out of the shell history.

{{< command terminal="Terminal" purpose="administration" >}}
```sh
export STRAZA_SERVER=http://127.0.0.1:8420
read -rs STRAZA_API_TOKEN && export STRAZA_API_TOKEN
strazactl status
strazactl audit verify
```
{{< /command >}}

{{< see >}}`strazactl status` names the new build and reports `ok` on its last line, `status`. `strazactl audit verify` answers `audit chain intact` with the number of records it checked.{{< /see >}}


In the console, the foot of the sidebar names the profile and the strazad build, and its tooltip adds the commit. The Overview card re-hashes the 25 newest records in your browser, and the Audit screen re-hashes every record it has loaded, starting with the newest 200. Only `strazactl audit verify` checks the whole chain.

## Upgrade from 2.5.0 to 2.6.0 {#upgrade-from-250-to-260 .nostep}


Straza 2.6.0 is a minor release that migrates the database. It corrects how `paths` rules match, treats a username as one name in any upper and lower case, and lets a tool send a file. Do the steps in this order.

1. Take a backup, as [Back up a standalone server](#back-up-a-standalone-server) or [Or back up an enterprise deployment](#or-back-up-an-enterprise-deployment) shows. Migrations 56 to 60 run at the first start of strazad 2.6.0.
2. If you run your own NATS server, upgrade it first, to 2.14.4 or newer, or on the 2.12 line to 2.12.14 or newer. Stop it the normal way before you upgrade it. An older one can run out of memory when strazad deletes old copies of recorded text, and after a hard kill it may not start again.
3. The Helm chart now names the image `nats:2.15.4` and gives NATS 512Mi of memory. If your values set `nats.image`, change it. If you pull from a registry of your own, copy the image there. Check that a memory quota of the namespace has room. `helm upgrade` restarts the bundled NATS pod once. Pull `nats:2.15.4` onto the nodes first, because a slow pull makes the restart longer. While NATS restarts, `/readyz` answers 503 with `"bus":"unavailable"`, and each 2.5.0 pod logs that its audit consumer and its conversation consumer stopped at an error and are started again. In a test with two replicas and the image already on the node, that took about 2 seconds and every call was served. The repository's compose file names `nats:2.15.4` too, so `docker compose up -d --build` replaces NATS together with strazad.
4. If an event sink receives recorded prompts and replies, let it catch up, and replay its parked events. strazad 2.6.0 deletes the copies that are older than `governance.captureRetention`, even those that the sink has not received.
5. If you registered the hash of a client binary with `strazactl attestation add --artifact self`, register the 2.6.0 client as well, without `--harness`, before any machine gets it. A server that requires `managed` refuses a client whose hash does not match the entries. An entry with `--harness` applies only to a client under that harness name. An entry without it applies to every client on its platform, so register the binaries of people's machines without `--harness` as well.
6. Upgrade every strazad, all replicas in one go. As long as a 2.5.0 replica runs, it lets a new approver device approve before its person allowed it, and that device stays allowed. Such a replica can also log `The hourly decision count stopped this pass at a store error` every 5 seconds. The database is fine, and the line ends with that replica. When you are done, check in `strazactl approvers list` that people know every device under their name.
7. Read the log of the first start for `several users have the same username`. The line lists usernames that differ only in upper and lower case. Delete the one that nobody uses. Until then both keep working, but a sign-in whose spelling matches neither is refused.
8. Look in the same log for `a live policy set has a key that covers more than it names`. The set it names keeps deciding as before, but Straza refuses its next activation until you correct the key.
9. Read your policy rules that hold a `paths` list, and try each with **Test a call** on the Policies page. For a path inside the folder an agent works in, run `strazactl policy simulate --event-json` with that folder as `workspace` in the event, because the page sends no folder. Such a path now also matches by its full name, a Windows pattern may use either slash, and a pattern may hold letters such as `ž`. A deny that missed a file starts to block it, and an allow starts to allow it.
10. Once a client is upgraded, a rule that denies all unclassified tools no longer covers the five Codex tools that [Upgrade](#upgrade) lists. Before you upgrade the clients, add a deny by name for each one that you want to keep denied.
11. Upgrade the clients. A client decides calls on files itself, so the corrected `paths` rules hold on a machine only from then on. If a person runs an MCP server of their own under the name `straza`, give it another name first, because the new client denies its tools. Let a machine that was offline for long connect once before you upgrade its client. A backlog of audit records that an older client left is dropped as a whole when it is over 32 MiB.
12. Before you publish the first tool that sends a file, upgrade every client that uses it, and raise the limit for request bodies in a proxy in front of strazad. A client of 2.5.0 gets a refusal that says to update it. Publish a server that signs its own token, or that names a `subject` or `audience`, only when no 2.5.0 replica runs any more. That release refuses every call of the first kind, and it asks for the token of the second without the two values.
13. Check that `/version` names 2.6.0, or `dev` for a strazad built by the repository's compose file, and that the log of the first start holds `applying migration 56 of 60` to `applying migration 60 of 60`, then go through [Verify](#verify). Ask everyone to reload their open Straza pages, because a browser cannot answer an approval from a page opened before the upgrade.

strazad 2.5.0 does not start on a database at migration 56 or newer. To go back to 2.5.0, stop every 2.6.0 replica and run `strazad migrate --to` with the 2.6.0 binary for 59, 58, 57, 56 and 55, as [Roll back](#roll-back) shows. The step from 57 to 56 deletes each approver device that still waits to be allowed. With `capture.bodyStore.type: s3`, 2.5.0 reports the text recorded since the upgrade as missing, and a later upgrade does not find it again.

## Upgrade from 2.4.0 to 2.5.0 {#upgrade-from-240-to-250 .nostep}


Straza 2.5.0 is a minor release that migrates the database. It keeps one stored secret for each owner, locks a file beside a SQLite database, and refuses a Postgres address as the path of a SQLite store. Do the steps in this order.

1. Run the query of [Check for secrets stored twice](#check-for-secrets-stored-twice), and save the rows it returns. Migration 55 keeps the copy of each secret that was written last and deletes the others, so the query cannot show them after the upgrade.
2. Take a backup, as [Back up a standalone server](#back-up-a-standalone-server) or [Or back up an enterprise deployment](#or-back-up-an-enterprise-deployment) shows. Migrations 53 to 55 run at the first start of strazad 2.5.0.
3. Check the store settings of a standalone install. When `store.dsn`, `STRAZA_STORE_DSN` or `--store-dsn` holds a Postgres address and `store.driver` is not `postgres`, strazad 2.5.0 does not start. Release 2.4.0 ran such an install on SQLite. Its database is one file under the folder strazad started in, inside folders named after the address. For `postgres://u:p@db.invalid:5432/straza` the folders are `postgres:` and `u:p@db.invalid:5432`, and the file is `straza`. The backup of step 2 does not hold this file, so copy it as well.
4. To keep the data of such an install, stop strazad 2.4.0 the normal way and check that no file ending in `-wal` sits beside the database file. If one does, it holds data that is not in the file yet, so start 2.4.0 once more and stop it the normal way before you move anything. Then move the file into the data directory as `straza.db`, remove the setting wherever it is set, and delete the emptied folders, because their names hold the address's user and password. Set `store.driver` to `postgres` only when the install should start on the Postgres database, which holds none of this data.
5. On SQLite, check that the data directory is on a file system that supports file locks. strazad 2.5.0 locks the file `straza.db.strazad.lock` beside the database at start, and it does not start when it cannot. The file stays when strazad stops.
6. On Postgres, run `SELECT version, dirty FROM schema_migrations;` as the role that owns the database. When `dirty` reads `t`, an earlier strazad left the database marked dirty, and strazad 2.5.0 compares the tables with its migrations at start. It builds the tables it compares with in a schema named `straza_migration_probe`, inside a transaction that it rolls back. So let strazad's database user create a schema.
7. If your SIEM reads fields of the audit stream as fixed lists, add `none` to `probe` of `straza.identity.updated`, `memory_full` to `errorClass` of `straza.audit.mcp`, `decide-refused` to `phase` of `straza.audit.approval`, and `approver-token` to `actorVia` and `sign-in` to `origin` of `straza.audit.admin`. A token pasted for a REST API server records `probe: none`, and an answer dropped because the memory budget was full records `memory_full`.
8. On SQLite, stop the strazad of 2.4.0 and wait until it has exited before you start 2.5.0, as the commands of [Upgrade](#upgrade) do. A 2.4.0 strazad takes no lock, so 2.5.0 cannot see that it still runs. On Kubernetes, run a plain `helm upgrade` without the scale to zero. It rolls the pods while they keep serving calls, as [Kubernetes with Helm]({{< relref "guides/operate/kubernetes-with-helm.md#upgrade-and-roll-back" >}}) shows.
9. Upgrade every strazad replica before you add the first REST API server. A 2.4.0 replica does not start such a server and logs `manager: a server changed on another replica did not start on this one`, with `err` set to `manager: unknown runtime kind "rest"`. A request to add a REST API server that reaches a 2.4.0 replica is refused with 422.
10. After the upgrade, replace each secret that the query of step 1 listed, as its table in [Check for secrets stored twice](#check-for-secrets-stored-twice) shows. Then look at the stored secrets of each server where you removed one earlier, and remove and revoke each one that is still there.
11. Expect a call to ask for approval again after you rename a policy set or move its rule to another set. From this release an approval, a pending request and a denial count only in the policy set of the rule that raised them, so a record under the old name no longer matches the next call.
12. Check that `/version` names 2.5.0, or `dev` for a strazad built by the repository's compose file, and that the log of the first start holds `applying migration 53 of 55` to `applying migration 55 of 55`, then go through [Verify](#verify).

{{< fails >}}
`store.dsn is a Postgres address, but store.driver is not postgres, so strazad would create a SQLite file under that name. Set store.driver to postgres, or set store.dsn to a file path. An earlier strazad that ran with these settings kept its data in such a file, and "Upgrade from 2.4.0 to 2.5.0" in the upgrade guide says how to keep it.`
: strazad did not start, and the sentence quotes no part of the address. Do what steps 3 and 4 say.
{{< /fails >}}

strazad 2.4.0 does not start on a database at migration 53, 54 or 55. To go back to 2.4.0, take these steps, because the steps down delete or expire data. The 2.5.0 binary writes no audit record of a step down, so nothing in the audit log shows it:

1. Revoke at the provider each secret that the Server authentication card marks `other type`. The step from migration 55 to 54 deletes each server's or role's secret saved for a credential type its server no longer uses.
2. Export each REST API server with `strazactl apps export`, write down its application roles and who holds them, and keep its secrets where you can set them again, because the export holds none of the three. The step from 54 to 53 deletes every such server with its secrets, roles, assignments and access.
3. Let approvers decide the pending approval requests. The step from 53 to 52 marks a pending request expired when a newer one for the same call waits under another policy set, and its call asks again.
4. Stop every 2.5.0 replica, and run `strazad migrate --to` with the 2.5.0 binary for 54, 53 and 52, as [Roll back](#roll-back) shows.

## Upgrade from 2.3.0 to 2.4.0 {#upgrade-from-230-to-240 .nostep}


Straza 2.4.0 is a minor release that migrates the database. Before strazad listens, it writes a type into every existing audit record. It also refuses approver app builds below 29. Do the steps in this order.

1. Update every approver's phone to the Straza approver app 0.1.30, build 38, from the App Store or Google Play. strazad 2.4.0 answers builds below 29 with `app_outdated`, and such a phone cannot show or decide a request.
2. Take a backup, as [Back up a standalone server](#back-up-a-standalone-server) or [Or back up an enterprise deployment](#or-back-up-an-enterprise-deployment) shows. Migrations 48 to 52 run at the first start of strazad 2.4.0.
3. Check that strazad's database user may run UPDATE on the `audit_log` table. Without that right, the first start stops with `filing the audit records under their type failed`.
4. Expect a long first start, and leave room on disk. After the line `store ready`, strazad writes the type into every audit record, and it listens only when that is done. When this takes longer than 5 seconds, it logs a line that starts `Filing the existing audit records under their type`. At the end it logs `Filed <count> audit records under their type in <duration>.` On Postgres, half a million records took 38 to 50 seconds and 5.1 million took 3 minutes 12 seconds. The audit table about doubled in size until vacuum reused the space.
5. Do not stop strazad before it logs `store ready`, because migration 51 runs until then. A stop during migration 51 leaves the database marked dirty, and the next start refuses with the first message below. You can stop strazad safely while it writes the types, because the next start finishes the records that are left.
6. On Kubernetes, upgrade the chart and the image together with a plain `helm upgrade`, as [Kubernetes with Helm]({{< relref "guides/operate/kubernetes-with-helm.md#upgrade-and-roll-back" >}}) shows. The 2.4.0 chart needs Kubernetes 1.30 or later and gives a starting pod one hour. The liveness probe of the 2.3.0 chart stops a pod whose first start takes longer than about 45 seconds. With the chart's two replicas, the upgrade replaces one pod at a time, and the 2.3.0 pods keep serving while the first 2.4.0 pod migrates. Until the last 2.3.0 pod is gone, that pod can answer a session with a 401. An audit list filtered by type can also miss the newest records until later writes fill in their type. The 2.3.0 pods stop without the 5-second pause that 2.4.0 pods take before they stop, so a few requests get no answer as each of them stops. With four or more replicas, Kubernetes replaces more than one pod at a time. In a test with two replicas and about 3,000 records, the rollout took 22 seconds and the audit chain stayed intact. On a single host or with Docker Compose, strazad is down from the stop until the new strazad listens.
7. Expect the bundled NATS pod to restart once on Kubernetes, because the chart now sets its `GOMEMLIMIT`. A strazad pod that starts during that restart exits once with `events: connect nats://<host>:4222: ... i/o timeout`, and Kubernetes starts it again about 2 seconds later. For those seconds, `/readyz` answers 503 with `"bus":"unavailable"`. A `helm rollback` restarts NATS the same way.
8. Set `GOMEMLIMIT` for strazad on a large host without a container memory limit. Without a limit, the memory budget for requests in flight is a fixed 204 MiB. strazad then logs `strazad found no memory limit, so its memory budget for requests in flight is 204 MiB, the budget of a 512 MiB pod. Set GOMEMLIMIT to raise it.` at start.
9. Upgrade the `straza` client on each machine after strazad. A 2.3.0 client does not retry a 429, and it reports a 413 as a lost session. A client older than 2.2.0 is denied every held file, web fetch and subagent call. The reason starts `Straza: this call needs an approval, but the Straza client on this machine is older than 2.2.0`.
10. Check that `/version` names 2.4.0 and that the log of the first start holds the `Filed` line. On Kubernetes, when the pod restarted once as step 7 describes, read that line with `kubectl logs --previous`. Until strazad has counted the last 62 days, the console's Overview says "Counting older records". strazad does not wait for that count before it listens.

{{< fails >}}
`the database is marked dirty at migration 51, because a migration was stopped or failed part way`
: strazad does not start. Restore the backup you took in step 2. Or look up in the migration files of this release which migration the schema really reached, and set it by hand with the `UPDATE schema_migrations` statement in the message. Then start strazad again. A strazad release after 2.4.0 checks the tables at its start and clears such a mark when they show where the database stands, as [Upgrade](#upgrade) shows.

`filing the audit records under their type failed`
: strazad did not start, because its database user may not update `audit_log` or the database is not reachable. Give the user UPDATE on `audit_log`, then start strazad again.
{{< /fails >}}

strazad 2.3.0 does not start on a database at migration 52. To go back to 2.3.0, stop every 2.4.0 replica, and then run `strazad migrate --to` with the 2.4.0 binary once for each migration from 51 down to 47, as [Roll back](#roll-back) shows.

## Upgrade from 2.2.0 to 2.3.0 {#upgrade-from-220-to-230 .nostep}


Straza 2.3.0 is a minor release that migrates the database and seals the session and snapshot signing keys under the key-encryption key, `secret.key`. Do the steps in this order.

1. Take a backup, as [Back up a standalone server](#back-up-a-standalone-server) or [Or back up an enterprise deployment](#or-back-up-an-enterprise-deployment) shows. Migrations 43 to 47 run at the first start of strazad 2.3.0.
2. Check that every replica mounts the same `secret.key`. On Kubernetes the chart refuses to render the enterprise profile without `secrets.kekExistingSecret`, as [Kubernetes with Helm]({{< relref "guides/operate/kubernetes-with-helm.md" >}}) shows.
3. Compare the rate at which your agents call each remote MCP server with two new limits. A server whose manifest sets no `straza.limits.rps` is now limited to 20 calls a second for each session, and all sessions of one user together get five times a server's rate, which is 100 calls a second with the default. Set a higher `straza.limits.rps` for a server that needs more, as [Runtimes, limits and timeouts]({{< relref "guides/serve-mcp-apps/add-a-server.md#runtimes-limits-and-timeouts" >}}) shows. A value of 0 no longer means no limit for a remote server.
4. Test each MCP client of your own that calls the gateway. A request whose `MCP-Protocol-Version` header names a version other than `2025-06-18`, `2025-03-26` or `2024-11-05` now gets 400, and a request that a web page at another address than Straza's sends gets 403. A client that keeps the version the gateway answers at `initialize` is not affected.
5. Remove `strazactl packs` and calls to the routes under `/v1/admin/packs` from your scripts. Knowledge packs are gone, and those routes answer 410.
6. Stop every strazad replica before the first 2.3.0 replica starts. A 2.2.0 replica cannot read a sealed signing key and crashes at its next key reload, at most 30 seconds after the first 2.3.0 start. On Kubernetes that means scaling the Deployment to zero before `helm upgrade`, because a rolling update starts new pods beside old ones, and [Kubernetes with Helm]({{< relref "guides/operate/kubernetes-with-helm.md#upgrade-and-roll-back" >}}) has the commands. With `autoscaling.enabled`, `helm upgrade` leaves the Deployment at zero and the autoscaler does not scale it up from there, so scale it back to `autoscaling.minReplicas` yourself.
7. Start strazad 2.3.0. Its first start seals both signing keys where they sit. They stay the same keys, so no session ends and no workstation enrolls again.
8. Upgrade strazactl after strazad.

From this release on strazad does not start without the `secret.key` its database was sealed with, so keep a copy of that file, and keep it somewhere other than the database backups. A backup taken before this upgrade still holds both signing keys unsealed, and so does a file-level or point-in-time backup that spans the upgrade. Delete them once you no longer need the way back, or guard them as you guard a key. `strazactl signing-keys rotate session` replaces the session key, and the snapshot key has no rotation.

To go back to 2.2.0, move the database down to migration 42 with the 2.3.0 binary first, one `strazad migrate --to` run per migration, as [Roll back](#roll-back) shows. The first run, to migration 46, opens the signing keys again for the older server and needs `secret.key` in place.

## Upgrade from 2.1.0 to 2.2.0 {#upgrade-from-210-to-220 .nostep}


Straza 2.2.0 is a minor release that migrates the database, and from this release on strazad is upgraded before strazactl. Do the steps in this order.

1. Take a backup, as [Back up a standalone server](#back-up-a-standalone-server) or [Or back up an enterprise deployment](#or-back-up-an-enterprise-deployment) shows. Migration 42 runs at the first start of strazad 2.2.0.
2. Check the scripts that call the admin API. A request body with a field the route does not take now gets a 400 that names the field, where strazad used to drop the field.
3. Review every policy rule that uses `interpreters`. A command that starts with `eval` now counts as an interpreter, so a rule that denies interpreters also denies `eval "$(ssh-agent -s)"`.
4. Look for policy rules that send shell commands to the classifier. It now denies the Homebrew install command, which runs a download as the payload of `bash -c`.
5. In the config that strazad 2.2.0 starts with, give each audit sink that must not hold secrets a `subjects` list without `straza.audit.tool`, as [Events]({{< relref "reference/events.md" >}}) shows. A tool's audit record now keeps the tool's input unmasked.
6. Upgrade every strazad replica, as [Upgrade](#upgrade) shows. During a rolling upgrade a 2.2.0 replica answers 401 to an older replica's session token for an agent that holds an Entra agent identity, and the client checks in again by itself.
7. Upgrade strazactl after strazad.
8. Install the 2.2.0 `straza` client on each machine whose person enrolls through Microsoft Entra.

Two things wait until every replica runs 2.2.0. Add `entraBlueprint` to the config only then, because an older replica refuses to start with it. Rotate the client assertion key only then, and after each `strazactl signing-keys rotate client_assertion` run `strazactl signing-keys promote client_assertion <kid>`, or the new key never signs.

To go back to 2.1.0, run `strazad migrate --to 41` with the 2.2.0 binary first, as [Roll back](#roll-back) shows. That step drops every agent's Entra agent identity.

## Upgrade from 1.1.2 to 2.0.0 {#upgrade-from-112-to-200 .nostep}


Straza 2.0.0 is a major release. strazad 2.0.0 refuses the machines that a 1.1.x `straza` client enrolled and the sign-in of a 1.1.x `strazactl`, so every governed machine gets a new client and every person enrolls again. People sign in through their browser in the console, on the self-service page and in `straza enroll`, and strazactl runs on an admin API token alone. Take the steps in this order:

1. Take a backup, as [Back up a standalone server](#back-up-a-standalone-server) or [Or back up an enterprise deployment](#or-back-up-an-enterprise-deployment) shows.
2. Register the browser sign-in at your identity provider.
3. Upgrade strazad, then put strazactl 2.0.0 on an admin API token.
4. Install the new client on every governed machine and run the managed install again.
5. Have every person enroll each machine again.
6. Give each AI agent a new key or a new client secret.
7. Move approver enrollment, scripts and custom harnesses off what 2.0.0 removed.

### Register the browser sign-in first


Skip this step when people sign in at strazad's built-in issuer, which needs nothing. At an external identity provider, register two addresses for Straza's client before strazad 2.0.0 starts. From then on the console, the self-service page and `straza enroll` sign in through the browser, and the provider sends each sign-in back to one of them.

- The address people open the console at, normally your strazad public URL, followed by `/console/signin`, such as `https://straza.example.com/console/signin`. Register one for each address people open the console at. On Entra ID it is a redirect of the platform Single-page application. On Keycloak it is a valid redirect URI, and its origin goes under Web origins. On Okta it is a sign-in redirect URI, and its origin is a trusted origin with CORS.
- `http://127.0.0.1/callback`, which `straza enroll` uses on a port each sign-in picks. On Entra ID it is a redirect of the platform Mobile and desktop applications. A provider that matches the port exactly needs a fixed one, such as `http://127.0.0.1:8765/callback` with `oidc.loopbackPort` set to `8765`.

[Entra ID login]({{< relref "guides/connect-identity/entra-login.md" >}}), [Okta login]({{< relref "guides/connect-identity/okta-login.md" >}}) and [Keycloak login]({{< relref "guides/connect-identity/keycloak-login.md" >}}) walk each provider, together with what else it needs, such as the `auth_time` claim on Entra ID.

The browser runs the sign-in only on a page served over HTTPS or opened at 127.0.0.1. Serve the console over HTTPS before the upgrade if people open it at another address over plain HTTP.

{{< fails >}}
`This page is served over plain HTTP from a network address, so the browser will not run the sign-in. Serve Straza over HTTPS, or open it at 127.0.0.1 on the strazad host.`
: The console or the self-service page was opened over plain HTTP at an address other than 127.0.0.1. Serve strazad over HTTPS, as [TLS and exposure]({{< relref "guides/operate/tls-and-exposure.md" >}}) shows.
{{< /fails >}}

### Upgrade the server before the machines


Upgrade strazad, or the Helm chart, to 2.0.0 as [Upgrade](#upgrade) shows. Its first start applies migrations 38 to 41. Upgrade the server before any machine, because on Linux and macOS a managed install of the 2.0.0 client refuses the hook wiring a 1.1.2 server serves. That wiring runs `/usr/local/bin/straza`, where the 1.1.2 managed install copied its binary, and the 2.0.0 client runs from its package.

{{< fails >}}
``The Straza server at https://straza.example.com renders claude-code hooks that run /usr/local/bin/straza, but this machine's Straza is /usr/bin/straza, so those hooks would never run. Upgrade the Straza server first, then run `straza install --managed` again.``
: The managed install reached a server older than the client. Upgrade strazad, then run the managed install again.
{{< /fails >}}

Once strazad 2.0.0 runs, it refuses each machine that a 1.1.x client enrolled, at the machine's next check-in and at its next refresh, so the sessions of those machines end within five minutes. Each refusal is one login failure on the audit chain with the reason `the client's bearer device credential is retired`. Plan the server upgrade for a time when the machines can follow soon after.

{{< fails >}}
``This Straza client is older than the server's sign-in rules, which now need the Straza background service on this machine. Update Straza from your software portal, then run `straza enroll`.``
: The machine still runs a straza client from before 2.0.0. Install the new client and enroll again, as the next two steps show.
{{< /fails >}}


strazactl has no sign-in in 2.0.0. A strazactl 1.1.x that signed in before the upgrade is refused at its next call, and the login it kept in `~/.straza/credentials.json` works nowhere and can be deleted. Put strazactl 2.0.0 from the release archive in its place. Mint an admin API token in the console under **Settings**, **API tokens**, as [Mint an admin API token]({{< relref "guides/console/settings.md#mint-an-admin-api-token" >}}) shows, and run strazactl with `STRAZA_API_TOKEN` set to it.

{{< fails >}}
`strazactl no longer signs in, because its sign-in kept an administrator credential in a file that any program running as you could copy. Mint an admin API token in the console under Settings, API tokens, and run strazactl with STRAZA_API_TOKEN set to it.`
: strazad answers this to an older strazactl's sign-in and to every credential that sign-in kept. Each refusal is one login failure on the audit chain, with the reason `strazactl no longer signs in`. Delete the old login file and run strazactl on a token.
{{< /fails >}}

### Install the new client on every machine


1.1.2 shipped archives only, and 2.0.0 brings the client in packages that also install `straza service`, the background service that holds each machine's keys and sessions. On each governed machine, an administrator installs the package and then runs the managed install again with the new binary, so the hooks run it. The managed install no longer copies a binary, and it refuses to run until the package is installed.

- Install the deb or rpm package on Linux as [Install the package on Linux]({{< relref "guides/operate/install.md#install-the-package-on-linux" >}}) shows. Run the managed install by the package's full path, `sudo /usr/bin/straza install --managed --server <server-url> claude-code`, with each harness the machine governs. The full path matters, because `/usr/local/bin` comes before `/usr/bin` on the usual PATH and still holds the 1.1.2 binary. Then delete `/usr/local/bin/straza`, which the 1.1.2 archive or its managed install left, so that `straza` on the PATH is the package's.
- On Windows, install the MSI and run the managed install with its `straza.exe`, as [Install the service on Windows]({{< relref "guides/operate/install.md#install-the-service-on-windows" >}}) shows.
- A Mac gets the pkg, and then an administrator runs `sudo /opt/straza/bin/straza install --managed --server <server-url> claude-code`, as [Install the service on macOS]({{< relref "guides/operate/install.md#install-the-service-on-macos" >}}) shows. The pkg replaces the `/usr/local/bin/straza` that a 1.1.2 managed install copied there with a link to its own binary.

A machine without a managed install, where a person wired their own harness with `straza install`, runs `straza install claude-code` again as that person with the new binary, because the old wiring runs the old binary. [Deploy with Intune]({{< relref "guides/govern-an-agent/deploy-with-intune.md" >}}) and [Deploy with Jamf Pro]({{< relref "guides/govern-an-agent/deploy-with-jamf.md" >}}) roll the MSI and the pkg out to a fleet.

### Have every person enroll again


The enrollment a 1.1.x client made works nowhere, so each person runs `straza enroll` again on each of their machines, in a desktop session, where it opens the browser to sign in. On a machine with a managed install, `straza enroll` alone enrolls at the server the managed configuration names, as [Enroll a machine]({{< relref "guides/govern-an-agent/enroll-a-machine.md#sign-in-and-enroll" >}}) shows. The background service then holds that machine's key.

A machine with no display enrolls with `straza enroll --use-device-code`. Under the enterprise profile `governance.minSignIn` defaults to `browser`, which refuses a sign-in code, because a code cannot show which machine it was approved for. A deployment whose people must enroll such machines sets `STRAZA_MIN_SIGN_IN=code`, which accepts a sign-in code on every machine.

{{< fails >}}
``Straza refused this sign-in because your Straza admin requires a browser sign-in, and a sign-in code cannot show which machine it was approved for. Run `straza enroll --server https://straza.example.com` in a desktop session on this machine.``
: The person enrolled with `--use-device-code` on a server that requires the browser sign-in. Run `straza enroll` in a desktop session on that machine.
{{< /fails >}}

### Give each AI agent a new key or secret


A 1.1.x client kept an AI agent's key in a file in the agent's own home, or its client secret in the agent's environment, where the agent itself could read it. A standalone server still accepts that agent's check-in without a proof from its key. An enterprise server refuses it with a sentence that starts `Straza refused this session because the user`. Once the agent's machine runs the 2.0.0 client, give the agent a credential that only the background service reads, in one of two ways.

- An agent that signs in at strazad's built-in issuer with a key runs `straza keygen --user <agent>` as its own OS account, and the background service makes the new key. An administrator runs the `strazactl users nhi-key set` line that keygen prints, which replaces the old key, and the agent runs `straza enroll --headless` again. [Headless agents]({{< relref "guides/govern-an-agent/headless-agents.md#generate-the-agents-key" >}}) shows each command.
- For an agent that signs in at your identity provider with a client secret, rotate that secret at the provider, because the old one sat where the agent could read it. An administrator puts the client id and the new secret in the file that only the service reads, as [Protect the key]({{< relref "guides/govern-an-agent/headless-agents.md#protect-the-key" >}}) shows.

### Move off what 2.0.0 removed


Approver phones and browsers that people enrolled before the upgrade keep working. From 2.0.0 a person enrolls a new phone or browser only on the self-service page, signed in as themselves, with **Add a phone**, which needs `straza-enroll-mobile`, or **Use this browser**, which needs `straza-enroll-browser`. Assign those roles in your IGA tool, or under Roles in the console when no IGA tool feeds Straza. The admin route that minted an enroll code for another person refuses every caller now, and a code it minted before the upgrade no longer enrolls anything. [Phone]({{< relref "guides/approve/phone.md" >}}) walks the enrollment.


`straza daemon` and `straza drain` are gone, because `straza service` does their work. Remove every systemd unit, launchd job, scheduled task or script that runs either of them. `straza connect --allow-agents` is gone too. A person lets their agents use a connection with the switch **My agents may use it** under **MCP servers** on the self-service page.


These strazactl verbs moved to a person, because an admin API token is not a person. Each still answers, exits with status 2 and names what replaced it.

| strazactl 1.1.x | In 2.0.0 |
|---|---|
| `login`, `logout` | An admin API token in `STRAZA_API_TOKEN`. |
| `approvals approve`, `approvals deny` | A person decides in the console under Approvals, on the self-service page or on the phone. |
| `approvals enroll-token` | The person enrolls their own phone or browser on the self-service page. |
| `drafts publish`, `drafts contact` | A person publishes or contacts in the console under Drafts. |


A check-in whose harness name, harness version or client version is longer than 256 bytes is refused with a sentence that names the field, its length and the limit, and starts no session. A straza client sends a few dozen bytes in each, so only a custom harness or a program of your own that checks in meets the limit. Shorten its name or version before the upgrade.

To go back to 1.1.2, run `strazad migrate --to` with the 2.0.0 binary four times, down to migration 37, as [Roll back](#roll-back) shows. The step from 40 to 39 revokes every machine that enrolled with a key, so each machine goes back to the 1.1.2 client and enrolls again.

## Roll back {.nostep}


You can roll back in two ways:

| Way back | What it keeps |
|---|---|
| `strazad migrate --to`, with the newer binary | Moves the schema down one migration per run and keeps what was written since the upgrade, except what each undone migration added. |
| A restore of the backup | Puts the backup back and loses what was written since. |

An older strazad refuses to start on a database a newer one migrated, and only the newer binary carries the step that undoes its own migration. The command therefore runs before the older binary starts. Stop strazad before you run it. On SQLite the command refuses while strazad runs on the same database, with `strazad is running on the data folder /var/lib/straza, and this command moves the database only while strazad is stopped. Stop strazad, then run the command again`. On Postgres it cannot see other replicas, so stop every replica first. A replica left running can keep serving from memory what a step down deleted, such as a REST API server and its secret, until a change made on another replica makes it reload. A replica that restarts migrates the database up again. On a database at migration 55, a 2.6.0 replica left running also answers every new check-in with 500 `could not create session`, while `/readyz` still says `ok`. When an earlier release left the database marked dirty, the command first reads its tables to find where it stands, as [Upgrade](#upgrade) describes, and moves nothing before that. Give the command the same `--config`, `--profile`, `--data-dir` and `--store-dsn` that `strazad serve` runs with, from the same directory.

This release carries migrations 37 to 60. Each step down gives up what its migration added. The audit record of a step, which three rows name, comes from a strazad newer than 2.5.0. The 2.5.0 binary and older ones write none:

| Step | What the older server no longer has |
|---|---|
| 60 to 59 | The index that finds a user by a name in any upper and lower case. No row changes. |
| 59 to 58 | How many requests for each tool a person approved, which the Overview lists. The other counts stay, and the next upgrade counts the last 62 days again. |
| 58 to 57 | The conversations that the Transcripts page lists, with the calls of each. The sessions, the recorded text and the audit log stay, and the next upgrade builds the list from them again. |
| 57 to 56 | The confirmation of a new approver device on a phone. The step deletes each device that still waits for it or was denied, because the older server would take such a device for one that may approve. The person sets it up again. The audit record of the step counts these devices. |
| 56 to 55 | Which conversation each session belongs to, which subagent a recorded turn belongs to, and where the final answer in its text begins. When a bucket keeps the recorded text, the older server can also report text recorded since the upgrade as missing, and a later upgrade does not find it again. |
| 55 to 54 | The kind `service_token` of stored secrets, and the limit of one stored secret for each owner. A server's or a role's secret stored for a kind that its server's manifest no longer names is deleted: a `service_token` secret on a server of another kind, and a `static` secret on a `service_token` server. This build sends neither, so no secret in use is lost. Every other `service_token` secret becomes `static` again. A role's secret stays the role's, and each person's `token` and `oauth` secrets stay as they are. The older server can store a secret twice for one owner again. |
| 54 to 53 | Every REST API server, a removed one included. The step deletes each one with its stored secrets, its access rows, its object list, its admin role and the roles it owns, with their memberships and access rows. The audit record of the step names the servers and the roles, and counts the rows of each table. |
| 53 to 52 | Pending approval requests for the same call under different policy sets. A pending request with a newer twin under another policy set is marked expired, and its call asks again. The audit record of the step lists the ids of these requests. No request gets an expiry record of its own. |
| 52 to 51 | The hourly counts behind the Overview. The next upgrade counts them again. |
| 51 to 50 | The type of each audit record, with the column and the two indexes that hold it. The next upgrade writes the type into every record again. The hashes of the records stay the same. |
| 50 to 49 | Which approver token each device's current one replaced. A replaced token that was still accepted is refused, so a device that never got its new token renews with its key. |
| 49 to 48 | Each approver phone's app version and build, which the phone reports again after the next upgrade. |
| 48 to 47 | The current token of each approver phone or browser. A token that a renewal replaced works again until it expires. After the next upgrade, each device accepts any of its tokens until its next renewal. |
| 47 to 46 | The origin `admin-disable` of the revocation a disable in Straza writes. Each becomes `admin` again, so a user who is disabled stays disabled, and the older server's enable lifts every revocation of the user, a lock included. The seal on the session and snapshot signing keys goes too: the command opens each with `secret.key` and stores it the way the older server reads it, so run this step with that file in place. |
| 46 to 45 | What Microsoft Entra ID says about each agent it owns: whether its agent identity and its agent user are enabled, and the sponsors Entra lists while the agent has no single sponsor. The agents stay, and the sync stores that state again when it next reads them after the next upgrade. |
| 45 to 44 | The origin `entra` of every person and agent that Microsoft Entra ID owns. Each such person becomes a local user and keeps the Entra object ID as its `externalId`, and each such agent keeps its Entra agent ID. After the next upgrade the sync takes each of them over again when it next reads them. |
| 44 to 43 | Every role assignment that came from a role group in Entra, the link of each role to its group, and the leases that keep a background job on one replica. The members stay in the groups in Entra, and the sync assigns them their roles again after the next upgrade. |
| 43 to 42 | The machine and the folder recorded on each session. |
| 42 to 41 | Every AI agent's Entra agent identity. Set each one again after the next upgrade. |
| 41 to 40 | The commit of the client build recorded on each session. |
| 40 to 39 | Every device enrolled with a key. The step writes a device revocation for each one and deletes its row, so each such machine installs the straza client of the release you return to and enrolls again. A device enrolled without a key keeps its row. |
| 39 to 38 | Every covers line. Each role then reaches every object its tools reach on its server, so a role that covered some objects reaches all of them. Moving up again leaves each role on a server that pins an object type covering every object until you narrow it again. |
| 38 to 37 | The object list of every server and the credential each listing used. Every other credential stays. |

{{< fails >}}
`this strazad has no migration 36. Its migrations run from 37 to 60, so name one of those`
: This build cannot move the database below migration 37. For a release older than that, restore the backup you took before the upgrade.

`but its signing keys are still sealed, and a strazad for migration 46 or below cannot read them`
: The schema moved to migration 46, and the command found no `secret.key` or one that does not open the keys. Put the `secret.key` of this database back where `secrets.kekFile` or the data directory points, and run the loop below again with its list starting at the target that failed. Start no older strazad before that.

`a strazad still writes to this database. Stop every replica, then run the command again`
: This comes on Postgres only, from a strazad newer than 2.5.0. A replica that still runs got in the way of the step, so the step was rolled back. Stop every replica, and run the loop below again with its list starting at the target that failed.
{{< /fails >}}


For a target more than one step down, the command undoes nothing. It refuses and names the step to run first. So run it once for each step, down to the newest migration of the release you return to, which is 55 for 2.5.0, 52 for 2.4.0, 47 for 2.3.0 and 42 for 2.2.0. A target above the database's migration moves the database up, through several migrations in one run, as a start does.

On the standalone host, stop strazad once, wait until it has exited, and let a loop run one step for each target. The loop goes from this release back to 2.5.0. For 2.4.0, add 54, 53 and 52 at the end of its list, and for 2.3.0 also 51, 50, 49, 48 and 47. If the strazad you roll back is 2.5.0, start the list at 54.

{{< command terminal="Terminal" purpose="on the strazad host" >}}
```sh
kill "$(pidof strazad)"
while pidof strazad >/dev/null; do sleep 1; done
cd /srv/straza
for TARGET in 59 58 57 56 55; do
  strazad migrate --to "$TARGET" || break
done
```
{{< /command >}}

Each run logs the migration it undoes on standard error, in the log format of `strazad serve`, such as `undoing migration 60` for the run to 59. On Postgres, when another strazad is migrating the same database, the command first logs that it waits. On standard output each run prints the migration the database is at now, the next step back and the release to start, such as `The database is at migration 59 now. To go further back, run strazad migrate --to 58. To stay here, start the strazad release whose newest migration is 59.` After the last run, install the older release's strazad again, as you installed this one, and start it the way you started it before the upgrade.


With a strazad newer than 2.5.0, each step down also leaves one `database.step-down` record. It holds the two migrations and the number of rows that went from each table. It names the MCP servers and the roles that went, and it lists the ids of the approval requests that were pending before the step and are not after it. Each of the three lists stops at 100 entries. The number for each table is always complete, and `approvalsEnded` counts all of those requests. The record names no person, because the command signs nobody in. It waits in the database until a strazad starts there, also one of the older release, and then reaches the audit log and your sinks.


A step that fails is rolled back and leaves no record, and the command names the migration the database is at, in a sentence that starts `the undo of migration 55 failed and was rolled back, so the database is at migration 55:` followed by the database's error. Once the cause is gone, run the loop again with its list starting at the target that failed. A restore is the way back from anything the command cannot undo. Stop the new binary, restore the backup you took before the upgrade as [Restore a backup](#restore-a-backup) shows, and put the older binary back before you start the server. Anything written between the upgrade and the rollback is lost with the restore, which is the reason the backup and the upgrade belong in the same change window.

### Or roll back with Docker Compose


With Docker Compose, you run each step in a one-off container of the strazad service, built from the checkout you upgraded to. Give `strazad migrate` the same flags that your compose file passes to `strazad serve`. The compose file in the repository uses the image's default command, so the example passes `--profile enterprise`. The loop goes back to 2.5.0. For another release, change its list as on the standalone host.

{{< command terminal="Terminal" purpose="in the directory of the compose file" >}}
```sh
docker compose stop strazad
for TARGET in 59 58 57 56 55; do
  docker compose run --rm strazad migrate --to "$TARGET" --profile enterprise || break
done
```
{{< /command >}}

{{< see >}}Each run logs the migration it undoes and then prints one line, such as `The database is at migration 55 now. To go further back, run strazad migrate --to 54. To stay here, start the strazad release whose newest migration is 55.`{{< /see >}}

Then build and start strazad from a checkout of the release you returned to. Commit or set aside your edits to the compose file first, because git refuses the checkout while the file holds an edit. The `&&` keeps the build from running after a refused checkout, which would start the newer strazad again and migrate the database up. The example returns to 2.5.0. For an older release, check out its tag instead.

{{< command terminal="Terminal" purpose="in the directory of the compose file" >}}
```sh
git checkout v2.5.0 && docker compose up -d --build
```
{{< /command >}}

The 2.5.0 compose file names `nats:2`, so this command also puts NATS back on the version that your Docker host holds under that tag. In a test, NATS 2.15.0 read the data that 2.15.4 had written.

A strazad built by the repository's compose file answers `"version":"dev"` at `/version` for every release, because the compose file passes no version to the build. Run `git describe --tags` in the checkout to see the release it builds.

## Restore a backup {.nostep}


A restore puts the server back to the moment of the backup. Everything written since then is gone, the audit records included. Restore the store and the three key files from the same backup, because [Know what to back up](#know-what-to-back-up) shows what breaks when one of them is missing.

### Restore a standalone server


Run the steps on the strazad host. Run the first two as root, so that `cp -a` keeps the owner of every file, and start the server as the user that runs it. The steps restore the copy that [Back up a standalone server](#back-up-a-standalone-server) made, with the same paths.

1. Stop the server and wait until it has exited.

{{< command terminal="Terminal 1" purpose="on the strazad host, as root" >}}
```sh
kill "$(pidof strazad)"
while pidof strazad >/dev/null; do sleep 1; done
```
{{< /command >}}

2. Move the data directory and the config file aside, copy the backup into their place, and list what came back. Keep the moved copies until the restored server passes its checks.

{{< command terminal="Terminal 1" purpose="on the strazad host, as root" >}}
```sh
mv /var/lib/straza /var/lib/straza.before-restore
mv /srv/straza/straza.yaml /srv/straza/straza.yaml.before-restore
cp -a /var/backups/straza-2026-09-19 /var/lib/straza
cp /var/backups/straza-2026-09-19.straza.yaml /srv/straza/straza.yaml
ls /var/lib/straza /var/lib/straza/approver-tls
```
{{< /command >}}

```text
/var/lib/straza:
approver-tls
apps
nats
secret.key
straza.db
straza.db.strazad.lock

/var/lib/straza/approver-tls:
cert.pem
key.pem
```

{{< see >}}`secret.key`, `straza.db` and `approver-tls` with both of its files.{{< /see >}}


Look for `secret.key` before you go on. When it is missing, strazad refuses to start and makes no new key, because the store holds signing keys that only that file opens. When the WebPush key lives outside the data directory, put it back from its own backup now.

3. Start the server.

{{< command terminal="Terminal 1" purpose="on the strazad host" >}}
```sh
cd /srv/straza && strazad serve
```
{{< /command >}}

{{< see >}}`approver TLS pair loaded` rather than `minted`. The `project identity` line names the same project as before the backup.{{< /see >}}

```text
time=2026-10-07T15:28:24.180Z level=INFO msg="approver TLS pair loaded" cert=/var/lib/straza/approver-tls/cert.pem expires=2029-01-04T15:27:36Z
time=2026-10-07T15:28:24.186Z level=INFO msg="store ready" driver=sqlite
time=2026-10-07T15:28:24.190Z level=INFO msg="project identity" id=prj_01a116fa-2d02-78c9-a564-e237dfb19d7c name=straza-9d7c
time=2026-10-07T15:28:24.218Z level=INFO msg="strazad serving" addr=127.0.0.1:8420 profile=standalone publicUrl=http://127.0.0.1:8420 tls=false version=v1.0.0-1500-g0cd3e356
```

The output is trimmed to the four lines that show the restore.


{{< fails >}}
`approver TLS pair minted`
: The backup's approver pair did not come back, so the server made a new one, and every phone would have to enroll again. Stop the server, replace `/var/lib/straza/approver-tls` with the folder from the backup, and start it again. The server loads a pair it finds and never replaces it, so the phones that pinned the old pair reach the server again. When the old pair is lost for good, keep the new one, list the devices with `strazactl approvers list` and revoke each person's old phone with `strazactl approvers revoke` and its id. Then each person pairs their phone again. Without the revoke the new pairing waits, because a phone with build 39 or later of the Straza approver app still counts as the one that allows its person's new devices, although it can no longer answer. [Replace the approver certificate]({{< relref "guides/operate/tls-and-exposure.md#replace-the-approver-certificate" >}}) has the steps.

`is missing, and this database already holds signing keys, so strazad makes no new key and does not start`
: The `secret.key` from the backup did not come back. strazad has already exited and created nothing. Copy `secret.key` from the backup into the data directory, then start it again.

`does not open: it was sealed under another secret.key or changed in the database`
: A `secret.key` is in place, and it is not the one this database was sealed with. The refusal line names the signing key that does not open, and strazad has changed nothing. Copy `secret.key` from the backup over it, then start strazad again.
{{< /fails >}}

4. In a second terminal, run the checks of [Verify](#verify).

{{< command terminal="Terminal 2" purpose="administration" >}}
```sh
strazactl status
strazactl audit verify
```
{{< /command >}}

```text
server     http://127.0.0.1:8420
strazad    v1.0.0-1500-g0cd3e356 (commit 0cd3e356, profile standalone)
bus        ok
store      ok
status     ok
audit chain intact: 4 records verified
```

{{< see >}}`ok` on the last line of the status, and `audit chain intact`. The count is the number of records the chain held when the backup was taken, so it can be lower than the count you saw before the restore.{{< /see >}}

5. On a machine that enrolled before the backup, run `straza doctor`.

{{< command terminal="Terminal 3" purpose="a client machine" >}}
```sh
straza doctor
```
{{< /command >}}

```text
[ ok ] service     straza service v1.0.0-1570-gaf326165-dirty answers at /home/alice/.straza/service.sock and keeps keys in user custody
[ ok ] enrollment  alice (device 01a15d8f-71e0-7253-8ad3-ea221f0bb6ae) at http://127.0.0.1:8420, key YHgcjJs1HFVw, straza v1.0.0-1570-gaf326165-dirty
[ ok ] server      http://127.0.0.1:8420 healthy (strazad v1.0.0-1570-gaf326165-dirty, standalone profile)
[ ok ] session     claude-code 01a15d8f-7298-732f-9720-f4dbb0b9076f as alice (token valid 4m54s)
```

{{< see >}}The `server` line names the restored server's build, and the `session` line shows a live session. The machine needs no new enrollment, because its device row came back with the store and its key stayed on the machine.{{< /see >}}

The output is trimmed to four of its lines.

### Or restore an enterprise database


Stop every strazad replica first, because Postgres refuses to rename a database while a connection holds it. Then move the current database aside under a new name, create an empty one under the old name, and restore the dump into it. Run the commands with the variables from [Or back up an enterprise deployment](#or-back-up-an-enterprise-deployment), as a role that may create databases.

{{< command terminal="Terminal" purpose="with the Postgres client tools" >}}
```sh
psql --dbname=postgres --command='ALTER DATABASE straza RENAME TO straza_before_restore'
psql --dbname=postgres --command='CREATE DATABASE straza OWNER straza'
pg_restore --dbname=straza --exit-on-error straza-2026-09-19.dump
```
{{< /command >}}

```text
ALTER DATABASE
CREATE DATABASE
```

{{< see >}}`ALTER DATABASE` and `CREATE DATABASE`, and nothing from `pg_restore`.{{< /see >}}

{{< fails >}}
`ERROR:  database "straza" is being accessed by other users`
: A strazad replica, or another client, still holds a connection. Stop every replica, wait until it has exited, and run the commands again.
{{< /fails >}}

Put the three key files back from the same backup: the Secrets on Kubernetes, or the data volume with the repository compose file. Then start the replicas. Each one logs `store ready` with the driver `postgres`, and a `project identity` line that names the same project as before. Run the checks of [Verify](#verify), and when they pass, remove the database you moved aside.

{{< command terminal="Terminal" purpose="with the Postgres client tools" >}}
```sh
dropdb straza_before_restore
```
{{< /command >}}

### Rehearse the restore


A backup is proven only by a restore. Rehearse one with the newest backup on a spare host, never on the production host, and do it again after each upgrade. The commands use the layout and the default listener `127.0.0.1:8420` of [Standalone host]({{< relref "guides/operate/standalone-host.md" >}}), and the sign-ins open in a browser on the spare host.

1. Copy the backup directory and its config file to `/var/backups` on the spare host, with the tool you use to move backups. If the config file sets `events`, `sinks`, `approval.channels.slack`, `approval.push`, `oauth` or `identity.entra`, delete those keys from the spare host's copy, so the drill sends nothing to the systems production uses. With `identity.entra` left in, the drill would write production's role groups in Microsoft Entra. Also delete `server.listen`, `server.publicUrl` and `server.tls`, so the server listens on `127.0.0.1:8420` and its sign-in links stay on the spare host. Run the drill on a host with no route to your remote MCP servers, because strazad checks every server in the store with its stored credential.

2. Put the backup in place as root, and start the server.

{{< command terminal="Terminal 1" purpose="on the spare host, as root" >}}
```sh
mkdir -p /srv/straza
cp -a /var/backups/straza-2026-09-19 /var/lib/straza
cp /var/backups/straza-2026-09-19.straza.yaml /srv/straza/straza.yaml
cd /srv/straza && strazad serve
```
{{< /command >}}

{{< see >}}`approver TLS pair loaded`, and the production server's project in the `project identity` line.{{< /see >}}

3. In a browser on the spare host, sign in to the console at `http://127.0.0.1:8420/console/` as `admin` with the password that was current when the backup was taken. Mint an admin API token there that holds `audit:read`, under **Settings**, **API tokens**, and check the audit chain on it in a second terminal. `read -rs` reads the token you paste without showing it and keeps it out of the shell history.

{{< command terminal="Terminal 2" purpose="on the spare host" >}}
```sh
export STRAZA_SERVER=http://127.0.0.1:8420
read -rs STRAZA_API_TOKEN && export STRAZA_API_TOKEN
strazactl audit verify
```
{{< /command >}}

{{< see >}}`audit chain intact` with the number of records it checked.{{< /see >}}

4. Enroll the spare host as a client, start one session the way a harness does when it opens, and run doctor. The client needs `straza service`, so start one in a third terminal and leave it running. With `STRAZA_HOME` set it runs as you and keeps its socket and state inside that directory, and the second terminal sets the same value. This works only on a machine with no system service and no managed install, because on a machine with either one, every `straza` command ignores `STRAZA_HOME` and reaches the system service.

{{< command terminal="Terminal 3" purpose="the background service on the spare host, keep it running" >}}
```sh
export STRAZA_HOME="$HOME/.straza"
straza service
```
{{< /command >}}

{{< command terminal="Terminal 2" purpose="on the spare host" >}}
```sh
export STRAZA_HOME="$HOME/.straza"
straza enroll --server http://127.0.0.1:8420
echo '{"hook_event_name":"SessionStart","session_id":"restore-drill"}' | straza hook --harness claude-code >/dev/null
straza doctor
```
{{< /command >}}

```text
[ ok ] service     straza service v1.0.0-1570-gaf326165-dirty answers at /home/admin/.straza/service.sock and keeps keys in user custody
[ ok ] server      http://127.0.0.1:8420 healthy (strazad v1.0.0-1570-gaf326165-dirty, standalone profile)
[ ok ] session     claude-code 01a15d8f-8de7-7c64-8534-554c8300fde4 as admin (token valid 4m59s)
[WARN] wiring      no harness has Straza hooks wired
```

The output is trimmed to the lines the drill checks, without the hint under each warning.

{{< see >}}The `service`, `server` and `session` lines are `ok`. The `wiring` line warns because no harness runs on the spare host.{{< /see >}}

5. Stop the server and the service, and wipe the spare host's copy and its `STRAZA_HOME` when the drill ends, because the copy holds the same store and keys as production.

## Remove Straza from a client machine {.nostep}


On a Linux machine with the `straza` package, the package manager removes Straza, and the command you choose decides what happens to the keys in `/var/lib/straza-service`.

| Command | What it does |
|---|---|
| `sudo apt remove straza` | Stops `straza service` and its socket, and keeps the keys, so a reinstall resumes every enrollment on the machine. |
| `sudo apt purge straza` | Stops them and deletes the keys. |
| `sudo dnf remove straza` | Stops them and deletes the keys. |

The straza-service OS account stays in every case. No removal revokes anything at the server. After a purge or an erase, each person's enrollment on the machine stops working because its key is gone, and the device stays on that person's list until an admin revokes it, though the server refuses it past its sign-in deadline, 7 days by default. An AI agent's registered key stays registered until an admin unsets it.

To retire a machine, take three steps in order:

1. Remove the managed hook wiring while the package's binary is still there, with `sudo straza uninstall --managed claude-code`, and name each harness the managed install wired.
2. Purge or erase the package, with `sudo apt purge straza` or `sudo dnf remove straza`.
3. Revoke each person's device of that machine, on the **Devices and keys** tab of the person's page in the console or with `strazactl devices list alice` and `strazactl devices revoke alice DEVICE-ID`, as [Cut one machine]({{< relref "guides/operate/kill-switch-runbook.md#cut-one-machine" >}}) shows. For an AI agent that ran there, run `strazactl users nhi-key unset build-bot`.

Revoking closes the time in which a copy of the machine's keys, such as one in a disk image, could still start a session.

If the package goes before step 1, the wiring stays and names a binary that is gone. Where the Claude Code wiring carries `onFailure`, which `grep onFailure` on its managed file shows, Claude Code 2.1.295 and later then blocks every tool call. Older Claude Code wiring, Codex CLI and Gemini CLI run their calls unchecked. Install the package again and take step 1, or delete Straza's entries from each harness's managed file by hand.


On a Windows machine, an administrator removes the Straza MSI in an elevated PowerShell, opened in the folder that holds the MSI of the installed version. Set `$msi` again as [its step]({{< relref "guides/operate/install.md#install-the-service-on-windows" >}}) shows, then run the step's install command with `/x` in place of `/i`. The `PURGE` property decides what happens to the keys in `C:\ProgramData\straza-service`.

| Uninstall | What it does |
|---|---|
| `/x` with `/qn` | Removes the managed wiring of Claude Code, Codex CLI and Gemini CLI, stops and removes `straza service`, and removes `straza.exe` with its copy `git-remote-straza.exe` and the MSI's entry in the machine PATH. Keeps the keys, so the MSI installed again resumes every enrollment on the machine. |
| `/x` with `/qn PURGE=1` | Does the same and deletes the keys. |

The wiring and the keys go only once the rest of the uninstall has succeeded. An uninstall that fails is undone by Windows and leaves the wiring and the keys as they were, so the harnesses stay governed by the service it put back.

Both keep `C:\ProgramData\straza\config.yaml` and the codex shim `straza-hook-codex.cmd` beside the binary, which the managed install wrote, until an administrator deletes them. The uninstall runs as the Windows SYSTEM account, so it also keeps the Straza MCP registration in each person's codex `config.toml`, and a person who had one deletes the `[mcp_servers.straza]` table from their own file. To retire a Windows machine, uninstall with `PURGE=1`, then revoke the devices as step 3 above shows. The wiring step is part of the uninstall there, so it needs no command of its own.


A macOS package has no uninstall of its own, so on a Mac an administrator removes the Straza package for macOS with the hidden command `straza installer uninstall`, run by its full path. The `--purge` flag decides what happens to the keys in `/var/db/straza-service`.

| Command | What it does |
|---|---|
| `sudo /opt/straza/bin/straza installer uninstall` | Stops `straza service` and removes its launchd definition, the managed wiring of Claude Code, Codex CLI and Gemini CLI, the socket folder `/opt/straza/run`, the log rotation rule, the package receipt, the two links in `/usr/local/bin`, the binary and the license files. Keeps the keys and the _straza-service account, so the package installed again resumes every enrollment on the Mac, and keeps the service's log in `/opt/straza/log`. |
| `sudo /opt/straza/bin/straza installer uninstall --purge` | Does the same and also deletes the keys and sessions, the service's log with any log an earlier package left in `/var/log/straza-service`, and the _straza-service account and its group. |

The command stops the service before it unwires the harnesses, so a failure never leaves a running service beside unwired harnesses. Each step skips what is already gone, and the binary goes last, so the same command run again after a failure finishes the job. It keeps a link in `/usr/local/bin` that points somewhere else, and `/etc/straza/config.yaml`, which the managed install wrote, until an administrator deletes it. Run as root outside sudo, as a device management tool runs it, it keeps the Straza MCP registration in each person's codex `config.toml`, and a person who had one deletes the `[mcp_servers.straza]` table from their own file. To retire a Mac, uninstall with `--purge`, then revoke the devices as step 3 above shows.

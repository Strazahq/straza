---
title: The apps directory
description: A manifest file you keep under version control proposes a draft, a person publishes it, and deleting the file proposes the server's removal.
summary: >-
  strazad watches one directory of MCP server manifests. A file that appears or changes becomes
  a draft, and a file that goes becomes a draft that removes its server. A person publishes or
  discards each draft, so a file never changes a server by itself, and Straza never writes to
  the directory.
pagetype: how-to
weight: 40
draft: false
tested:
  version: v1.1.0
  platform: Linux container, standalone profile, for where the directory lives and the log line that names it. The steps that propose, publish and remove a server through a draft, and the refused file, ran on the enterprise demo stack with the file copied into its strazad container and a server name of its own in place of gitops-tools. strazactl no longer publishes or discards a draft the directory proposed, so a person now does both in the console. The ghapp git sentences were read from ghapp's code on 2026-11-01
  except: the ghapp git sentences, read from ghapp's code
  date: 2026-09-28
applies_to: both
keywords: gitops apps directory manifest
who: Operator, and a person who publishes
where: Terminal, your repository, and the console
steps: true
modes: [console, cli]
mode_default: cli
---


strazad watches one directory. When a manifest file appears there, or changes, it becomes a draft. A file that goes becomes a draft that removes its server. Each draft waits for a person, who publishes or discards it, so a file never installs, changes or removes a server by itself, and Straza never writes, moves or deletes a file in the directory. strazad reads the directory once a second and compares each file by the fingerprint of its content. Polling works on every filesystem and with every editor, including where change notifications fail.

## Before you start {.nostep}


- Write access to the directory, on the machine or volume strazad reads it from.
- A login of a person who may install MCP servers, such as a holder of `straza-admin` or `straza-global-mcp-admin`. Only a person publishes a draft, and an admin API token cannot.

## Find the directory


`apps.dir` in the config file, or `STRAZA_APPS_DIR` in the environment, names the directory. By default it is `apps` under the data directory, and strazad creates it at boot. The watcher runs on every boot and cannot be turned off, so a deployment that does not use it keeps an empty directory. The boot log names the resolved path. With the data directory left at its default of `data`, the path is relative to the server's working directory:

```text
{"time":"2026-09-28T20:08:26.198971261Z","level":"INFO","msg":"apps GitOps watcher ready","dir":"data/apps"}
```

The container image `ghcr.io/strazahq/straza` sets the data directory to `/var/lib/straza`, so there the directory is `/var/lib/straza/apps`. With at least one entry under `apps.manifests`, the Helm chart mounts the directory at `/etc/straza/apps`. Only files ending in `.yaml` or `.yml` directly in the directory are read, and subdirectories and other files are ignored.

## Write a manifest


{{< only form="cli" >}}The file and its checks live in your repository and your terminal.{{< /only >}}

The file name is yours, and the server's name comes from `metadata.name`. Replace the address with your MCP server's. On the [demo stack]({{< relref "evaluate/try-it-on-the-demo-stack.md" >}}), `http://demo-tools:3001/mcp` reaches its demo server. Validate the file where you write it, and in your repository's checks, with the same parser strazad runs:

{{< command terminal="Terminal" purpose="your repository" >}}
```sh
cat > gitops-tools.yaml <<'EOF'
apiVersion: straza.dev/v1beta1
kind: App
metadata:
  name: gitops-tools
  description: MCP server kept in git and proposed from the apps directory
server:
  name: gitops-tools
  version: "1"
straza:
  runtime:
    kind: remote
    remote:
      url: https://mcp.example.com/mcp
  exposure:
    tools: ["*"]
EOF
strazactl spec validate app -f gitops-tools.yaml
```
{{< /command >}}

{{< see >}}`gitops-tools.yaml: app OK`{{< /see >}}


Keep secrets out of the file. A file that holds a secret-shaped value is refused, and the server's secret belongs in a stored credential, as [Credentials]({{< relref "guides/serve-mcp-apps/credentials.md" >}}) shows. `strazactl drafts check -f gitops-tools.yaml` sends the file to strazad and prints a draft's verdict, storing nothing. For a live server, it can accept a `[REDACTED]` mask from an export, which the apps directory refuses.

## Copy it into the directory


{{< only form="cli" >}}A file reaches the directory from a shell, a container command or the Helm chart.{{< /only >}}

On a host install, copy the file into the directory that the boot log named. strazad runs as its own user, so the file must be readable by that user:

```sh
cp gitops-tools.yaml /path/to/apps/
```

The container image has no shell and runs strazad as the unprivileged user 65532. `docker cp` writes the file as root and keeps its mode, so make it readable by everyone first. The demo stack names its strazad container `straza-eval-strazad-1`. Put your own container's name in its place:

```sh
chmod 644 gitops-tools.yaml
docker cp gitops-tools.yaml straza-eval-strazad-1:/var/lib/straza/apps/gitops-tools.yaml
```


With the Helm chart, you copy nothing. The chart's `apps.manifests` value takes one entry per file, with the file name as the key and the manifest as the value. The chart renders them into a ConfigMap, mounts it read-only at `/etc/straza/apps` and points `STRAZA_APPS_DIR` there. A `helm install` or `helm upgrade` therefore leaves drafts to publish, not live servers, and removing an entry proposes the removal of its server.

## Read and publish the draft


Within a second or two a new draft waits. Its proposer is `strazad`, it came in through the apps directory, and its title starts with the file's name, as in `gitops-tools.yaml: Add server gitops-tools`. Straza has checked it against live state, and nothing is installed yet.

{{< console >}}
{{< clicks "Drafts" "Waiting" "gitops-tools.yaml: Add server gitops-tools" "Publish…" "Publish" >}}

{{< shot name="draft-gitops" caption="The draft's **Checks**, where the server's address is not contacted yet and **Contact it now** reads its tools." >}}

The draft's page shows In short, What changes and Checks. The publish dialog lists the server's new address and every other line that widens access, and **Publish** stays off until nothing is open.
{{< /console >}}

{{< cli >}}

`strazactl drafts list` shows it with the PROPOSER `strazad` and the DOOR `apps directory`. Read it with the id the list printed:

{{< command terminal="Terminal" purpose="administration" >}}
```sh
strazactl drafts list
strazactl drafts show <id>
```
{{< /command >}}

strazactl runs on an admin API token, and only a person publishes a draft, so publish it in the console as its form of this step shows. Publishing asks you to confirm the lines of the check that widen access, one block per kind.
{{< /cli >}}


Straza does not dial an address that only a draft names. Until a person asks, the check lists among what it could not check `Straza has not contacted mcp.example.com yet, so the tool names of gitops-tools are unknown. It contacts an address in a draft only when a person asks.` To read the tool names before you publish, press **Contact it now** on the draft's page. strazactl cannot, because it runs on an admin API token. strazad dials the address once, with no credential, follows no redirect, starts nothing, and keeps the tool names on the draft for its check. The audit chain records who asked. [Propose and publish a change]({{< relref "guides/changes/propose-and-publish.md" >}}) walks the whole life of a draft.

Publishing installs the server on every replica and writes `apps.install` with you as its actor. `strazactl apps list` shows `gitops` in the SOURCE column of a server whose last change was published from a file. The new server gives nobody access, so give a role access to it next, as [Access per role]({{< relref "guides/serve-mcp-apps/catalogs-per-role.md" >}}) shows.

## Change a manifest


Editing the file proposes a draft for the new revision. The earlier draft of the same file is discarded with the reason "a newer revision of the file replaced it", unless a person revised that draft, in which case it stays open. A file whose manifest equals the live server proposes nothing. When a file goes back to a revision someone published or discarded, Straza does not propose it again.


A file that does not parse, names an OAuth provider strazad does not know, holds a secret or holds a masked value becomes a draft with no items, titled with the file's name and `Does not read`. Its check refuses it with `file.refused`, whose sentence names the file and says why, and whose fix ends with `Straza proposes it again once it is saved`. Such a draft never publishes, and it keeps none of the file's bytes, so a secret pasted into a file never lands in a draft.

## Pin objects in a file {#objects .nostep}


A server that reaches many repositories, projects or databases with one credential can mark them in its tool list, and a manifest pins those marks under `straza.objects`. The block names the type, the tool that lists every object of that type with the attributes Straza keeps, and how each tool reaches an object: through a named argument, through its credential, every object at once, or none. This is the block of ghapp, a GitHub App server with its git endpoint off, as its marks declare it, under the `straza` key of its manifest file:

```yaml
straza:
  objects:
    type: repo
    list:
      tool: repo_list
      attributes:
        - { name: team, setBy: org }
    tools:
      branch_list: { argument: repo }
      file_get: { argument: repo }
      issue_comment: { argument: repo }
      issue_create: { argument: repo }
      issue_get: { argument: repo }
      issue_list: { argument: repo }
      pr_comment: { argument: repo }
      pr_create: { argument: repo }
      pr_get: { argument: repo }
      pr_list: { argument: repo }
      pr_merge: { argument: repo }
      repo_get: { argument: repo }
      repo_list: all
      search_code: { argument: repo }
      search_issues: { argument: repo }
```

Every tool but `repo_list` names its repository in the argument `repo`, the searches included, because ghapp searches one repository per call. `repo_list` lists every repository, so it reaches them all. With `GHAPP_PUBLIC_URL` and `GHAPP_GIT_GRANT_ISSUER` set, ghapp's git endpoint is on, and its git tools take `repo` as well: `git_fetch`, and `git_push` unless `GHAPP_MCP_READ_ONLY` is true. They hand out no ticket. They check the repository and answer with the plain git command for it, and git runs through Straza's git grants once the file also carries a `straza.git` block, as [Git through Straza]({{< relref "guides/serve-mcp-apps/git-through-straza.md" >}}) shows. ghapp reports the GitHub custom properties its `GHAPP_MCP_ATTRIBUTES` names, here `team`. It decides `setBy` when it starts: `org` when every organization that defines the property lets only its owners set the values, and `object` otherwise, also when it cannot read the property's schema.


While a running server pins nothing, `strazactl apps objects <server>` prints the block its marks declare, so you can copy it into the file instead of writing it by hand. Publish the file without the block first, and add the block in a later revision once the server runs. Publishing a change that touches only `straza.objects` keeps the server running, and Straza lists the objects within about 15 seconds after it. A file that adds a server and pins its objects in one publish can meet a server that is still starting, and that first listing then fails and runs again in about a minute. For ghapp the first listing after the pin fails either way with `ghapp has no listing credential, so Straza cannot list its repos. Set one on its server page under Server authentication, or with strazactl apps secret set ghapp --listing. Then press List again on its repos tab, or run strazactl apps objects refresh ghapp.`, because its listing credential can be stored only once the pin is published, and storing it starts a listing at once. The first publish that pins a server gives every role on it `covers: every`, so no role loses or gains a repository. From then on Straza refuses a call whose `repo` argument it cannot read, for every role, and an approval or ticket given before the pin, for a tool that names its repository, is asked for again, because the approval then carries the repository. The listing credential Straza lists with never goes in the file: set it once the pin is published, with `strazactl apps secret set <server> --listing`, as [Add a server]({{< relref "guides/serve-mcp-apps/add-a-server.md#objects" >}}) shows. Taking the block out of the file proposes an unpin, and its check names each role that loses its list, as in `Removing ghapp's pinned repos makes every role on ghapp reach every repo again: ghapp-write-payments loses its list of repos.` Only a global admin may publish an unpin while a role names repositories.


The apps directory reads App manifests and nothing else. Which repositories a role covers is part of its Role document, which you keep in the same repository and propose with `strazactl drafts create -f`, as [Access per role]({{< relref "guides/serve-mcp-apps/catalogs-per-role.md#covers" >}}) shows. A role on every repository carries `covers: every` in its binding:

```yaml
apiVersion: straza.dev/v1beta1
kind: Role
metadata:
  name: ghapp-readers
spec:
  kind: application
  description: Read tools of ghapp on every repo
  server: ghapp
  bindings:
    - app: ghapp
      tools: [file_get, pr_get, pr_list, repo_get]
      covers: every
```

## Remove a manifest


Deleting the file proposes a draft that removes the server a publish from that file installed. Its check lists what goes with the server: its access rows, every stored credential with the per-user sign-ins, and the server's admin role and every role the server owned, with their memberships. Publishing it asks you to type the server's name, then removes them all and writes the same records a removal from the console writes, with you as their actor.

On a host install, delete the file from the directory. In a container, delete it from another container that mounts the same volume, because the image has no shell:

```sh
docker run --rm --volumes-from straza-eval-strazad-1 alpine rm /var/lib/straza/apps/gitops-tools.yaml
```

{{< console >}}
{{< clicks "Drafts" "Waiting" "gitops-tools.yaml: Remove server gitops-tools" "Publish…" "Publish" >}}

Type `gitops-tools` where the dialog asks, then press **Publish**.
{{< /console >}}

{{< cli >}}
`strazactl drafts list` names the draft, and a person publishes it in the console, as its form of this step shows.
{{< /cli >}}


Discarding that draft keeps the server as it is and ends its link to the file, so Straza does not propose the removal again. In the console that is **Discard**, an optional reason and **Discard draft**. `strazactl drafts discard` refuses that draft, because an admin API token discards only the drafts it wrote. From then on the server is changed like any server the console or the API installed.

A file deleted while strazad was down is proposed for removal at the next start. When another file of the directory cannot be read or does not parse at that start, strazad logs the files to fix and proposes nothing, because that file may still name the server. Fix them, then restart strazad, which looks for such removals only at a start. Moving a file to another name, or a second file that names the same server, proposes no removal while any file still names the server. Changing `metadata.name` in a file proposes one draft that adds the new server and removes the old one.

## The directory and the other ways in {.nostep}


A file owns nothing. `strazactl apps install -f`, the admin API and the console change and remove a server that a file names like any other server, and each change is its own publish. The admin API's list of servers names the file in `file`, and `file_differs` is true while that file's manifest differs from the live server, for example after a change on the console. In the console, the server's page then says `Live differs from the file` and, if you may read all drafts, who published which draft and when.

To bring the file back in line with live, start from `strazactl apps export <server>`, which prints the live manifest. The export prints `[REDACTED]` in place of every environment value, every value and default in the `server` block and every value the secret scan reads as a secret, and it hides the user part, the query, the fragment and a generated path part of every address. The apps directory refuses a file that still holds a mask, so write each masked value back into the file before you commit it, or move one secret into a stored credential. A second secret, or one a server takes only as an argument, stays in the file.

A server paused with `strazactl apps disable` takes a file's change like any other. Publishing the draft stores the new manifest and the server stays stopped until `strazactl apps enable` starts it with that manifest.

## Verify {.nostep}


Every draft the directory proposes is one log line, `apps directory: proposed a draft, which a person publishes or discards`, with the draft, its title and the file. The audit chain holds a `draft.create` for each, with the file and its sha256 and no actor, and every publish and discard has its own record. To undo a server the directory installed, delete the file and publish the removal it proposes.

## Next {.nostep}

[Show MCP Apps views]({{< relref "guides/serve-mcp-apps/show-views.md" >}}) lets a chat app render a server's views through Straza.

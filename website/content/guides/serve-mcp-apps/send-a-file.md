---
title: Send a file
description: Mark an argument of a REST API tool as a file, so that an agent gives a path and Straza sends the file to the API.
summary: >-
  A tool of a REST API server can take a file from the agent's machine. You mark the argument in
  the server's document with the types and the size it takes. The agent gives a path, the approver
  sees the file's name, size, type and SHA-256, and Straza passes the file on without keeping it.
pagetype: how-to
weight: 16
draft: false
tested:
  version: v1.0.0-2473-g4f6416c73
  platform: strazad in Docker with Postgres and NATS, straza mcp on Linux, and a stand-in for Google's API that keeps what it receives
  date: 2026-12-23
applies_to: both
keywords: file upload send attachment picture app bundle rest api multipart base64 google play jira drive app store connect upload address url
who: Admin
where: The server's document, strazactl, the console, and the agent's machine
steps: true
---


Say an agent builds your Android app and should upload the bundle to Google Play. In the document of a [REST API server]({{< relref "guides/serve-mcp-apps/rest-api-server.md" >}}), you mark one argument of a tool as a file. The agent calls the tool with a path such as `build/app-release.aab`, and Straza sends the file to Google. The key for Google stays in Straza.

## When to use it {.nostep}


Use it when an API takes a file in the request itself, or [hands out an address for it first](#send-a-file-to-an-address-the-api-hands-out). The agent's machine needs the `straza` client, because `straza mcp` opens the file there. An agent without it, such as one built with the Python kit, cannot send files. Straza downloads no file to the agent's machine.

## How a file travels {.nostep}


1. The agent calls the tool with a path.
2. On the agent's machine, `straza mcp` opens the file and works out its type, size and SHA-256. It sends the call with these values in place of the path, without the file.
3. strazad decides the call. If the tool needs approval, the call waits for a person.
4. When the call may run, `straza mcp` sends it again, followed by the file.
5. strazad decides again, adds the API's credential, except for an upload address, and passes the file on in small pieces, without writing it to a disk.
6. Before the end of each file goes out, strazad checks its type, size and SHA-256 and whether the call is still allowed. If anything is wrong, it breaks the request off, so the API never gets all of it.

## Mark the argument


This document gives agents one tool, which uploads a bundle. Save it as `play.yaml`, with your service account's address as `clientId`:

```yaml
apiVersion: straza.dev/v1beta1
kind: App
metadata:
  name: play
server:
  name: example/play
  version: "1.0.0"
straza:
  runtime:
    kind: rest
    rest:
      baseUrl: https://androidpublisher.googleapis.com
      tools:
        - name: bundle_upload
          access: write
          description: Uploads an app bundle to an open edit.
          request:
            method: POST
            path: /upload/androidpublisher/v3/applications/{packageName}/edits/{editId}/bundles
            encoding: raw
          params:
            packageName: {in: path, type: string, required: true, description: The package name of the app.}
            editId: {in: path, type: string, required: true, description: The id of the open edit.}
            uploadType: {in: query, type: string, fixed: media}
          body:
            type: string
            description: The app bundle.
            x-straza-file:
              types: [application/zip]
              maxBytes: 200000000
              sendAs: application/octet-stream
  limits:
    timeoutSeconds: 120
  credential:
    kind: service_token
    serviceToken:
      grant: assertion
      tokenUrl: https://oauth2.googleapis.com/token
      clientId: publisher@example-project.iam.gserviceaccount.com
      scopes: [https://www.googleapis.com/auth/androidpublisher]
```

`x-straza-file` is the mark. An app bundle is a zip file, so `types` names that format. Google takes a bundle only as `application/octet-stream`, so `sendAs` tells Google that type. The time limit of 120 seconds, which Google recommends for this call, starts after the last byte.

{{< details summary="The keys of the mark" >}}
| Key | Value |
|---|---|
| `types` | Required. Types such as `application/pdf`, or `*/*` for every file. `image/*` takes only PNG, JPEG, GIF, WebP, BMP and ICO. `application/octet-stream` is refused here. |
| `maxBytes` | Required. The largest file in bytes, up to 5368709120. |
| `sendAs` | The type the API is told, when it takes one type for every file. Without it the API is told the file's own type. |
| `as` | Only with the encoding `json`: `base64`, which is the default, `base64url` or `dataUrl`. |


Beside the mark, a marked string takes only `type`, `title` and `description`. A tool with a mark cannot have the access `read`, and its method has to be POST, PUT or PATCH.
{{< /details >}}

{{< details summary="When the API has an OpenAPI file" >}}

`strazactl apps import --openapi` and the Add MCP server wizard write the mark for you. Where the file says only `application/octet-stream`, the import writes `*/*` with `sendAs`, so narrow `types` to what your agents send. Where the file names no largest size, the import sets 100 MB and notes it beside the tool.
{{< /details >}}

## Publish it and give a role access


Hand the document in as a draft:

{{< command terminal="Terminal" purpose="administration" >}}
```sh
strazactl drafts create -f play.yaml
```
{{< /command >}}

A person publishes the draft in the console under **Drafts**, as [Turn a REST API into an MCP server]({{< relref "guides/serve-mcp-apps/rest-api-server.md#publish-it" >}}) shows. The draft names the risk that the tool sends files from the agent's machine.

Then store the service account's key file, create a role and assign it:

{{< command terminal="Terminal" purpose="administration" >}}
```sh
STRAZA_SECRET_VALUE="$(cat publisher-key.json)" strazactl apps secret set play
strazactl roles create play-publishers --app play --tools bundle_upload --description "Uploads app bundles to Google Play"
strazactl assign play-publishers --user release-agent
```
{{< /command >}}


The agent `release-agent` can call the tool now without an approval. To have a person approve each file, set the tool to **Needs approval** in the role, as [Access per role]({{< relref "guides/serve-mcp-apps/catalogs-per-role.md#gate-a-tool-in-policy" >}}) shows.

## Call the tool


The agent sees `play__bundle_upload` with an argument `body`, described as: "The app bundle. Give the path of a file in the folder you work in. Straza sends the file itself. Allowed: application/zip, at most 200 MB." It calls the tool with a path:

```json
{
  "name": "play__bundle_upload",
  "arguments": {
    "packageName": "com.example.notes",
    "editId": "01234567890123456789",
    "body": "build/app-release.aab"
  }
}
```

Straza makes this request, with its token for Google in `Authorization` and the bundle as the body:

```http
POST /upload/androidpublisher/v3/applications/com.example.notes/edits/01234567890123456789/bundles?uploadType=media
Host: androidpublisher.googleapis.com
Content-Type: application/octet-stream
```

The agent gets Google's answer. Opening and committing the edit are other calls of the same API, which you add as ordinary tools.

## The four places a file can stand {.nostep}


The tool's `encoding` says where the API expects the file:

| `encoding` | Where the file goes | Body in the document | Example |
|---|---|---|---|
| `raw` | It is the whole request body. | One marked string | A Google Play bundle |
| `multipart` | It is one field of a form, beside other fields. | An object of marked strings and plain values | A Jira attachment, in the field `file`. Jira also wants the fixed header `X-Atlassian-Token: no-check`. |
| `json` | It is text inside a JSON body. | Marked strings, also in lists, up to 10 levels deep | A file in a GitHub repository, in `content` as base64 |
| `related` | It follows a JSON object in one body. | One object and one marked string | A Google Drive file with its name and folder |

## Send a file to an address the API hands out {.nostep}


App Store Connect, Slack and other APIs take a file in three steps: reserve the upload, send the file to the address in the answer, and report it as done. Write one tool per step, and give the middle one `request.address` in place of `request.path`.

This document sends an attachment to App Review:

```yaml
apiVersion: straza.dev/v1beta1
kind: App
metadata:
  name: app-store-connect
server:
  name: example/app-store-connect
  version: "1.0.0"
straza:
  runtime:
    kind: rest
    rest:
      baseUrl: https://api.appstoreconnect.apple.com
      tools:
        - name: review_attachment_reserve
          access: write
          description: Reserves an App Review attachment. fileSize is the file's size in bytes. Then call upload_send with the url from the answer's uploadOperations, then review_attachment_finish.
          request: {method: POST, path: /v1/appStoreReviewAttachments, encoding: json}
          body:
            type: object
            required: [data]
            additionalProperties: false
            properties:
              data:
                type: object
                required: [type, attributes, relationships]
                additionalProperties: false
                properties:
                  type: {type: string, const: appStoreReviewAttachments}
                  attributes:
                    type: object
                    required: [fileName, fileSize]
                    additionalProperties: false
                    properties:
                      fileName: {type: string, minLength: 1}
                      fileSize: {type: integer, minimum: 1}
                  relationships:
                    type: object
                    required: [appStoreReviewDetail]
                    additionalProperties: false
                    properties:
                      appStoreReviewDetail:
                        type: object
                        required: [data]
                        additionalProperties: false
                        properties:
                          data:
                            type: object
                            required: [type, id]
                            additionalProperties: false
                            properties:
                              type: {type: string, const: appStoreReviewDetails}
                              id: {type: string}
        - name: upload_send
          access: write
          description: Sends one file to the address that review_attachment_reserve answered, and answers its MD5. The whole file goes to one address, so when uploadOperations lists more than one, stop and tell the user.
          request:
            method: PUT
            encoding: raw
            address:
              hosts: ['*.object-storage.apple.com']
              from:
                review_attachment_reserve: data.attributes.uploadOperations[].url
          body:
            type: string
            description: The file.
            x-straza-file: {types: [image/png, image/jpeg, application/pdf, application/zip], maxBytes: 20000000}
        - name: review_attachment_finish
          access: write
          description: Marks an uploaded App Review attachment as uploaded, with the MD5 that upload_send answered.
          request: {method: PATCH, path: '/v1/appStoreReviewAttachments/{id}', encoding: json}
          params:
            id: {in: path, type: string, required: true, description: 'The attachment''s id; the same as body data.id.'}
          body:
            type: object
            required: [data]
            additionalProperties: false
            properties:
              data:
                type: object
                required: [type, id, attributes]
                additionalProperties: false
                properties:
                  type: {type: string, const: appStoreReviewAttachments}
                  id: {type: string}
                  attributes:
                    type: object
                    required: [uploaded, sourceFileChecksum]
                    additionalProperties: false
                    properties:
                      uploaded: {type: boolean, const: true}
                      sourceFileChecksum: {type: string, minLength: 32, maxLength: 32}
  credential:
    kind: service_token
    serviceToken:
      grant: self_signed
      keyId: ABC123DEFG
      subject: user
      audience: appstoreconnect-v1
```

{{< details summary="The three calls" >}}

1. The agent calls `review_attachment_reserve` with the file's name and size. Apple's answer holds the upload address, and Straza appends a mark to it: `#straza-` and 22 characters.
2. The agent calls `upload_send` with the whole address, mark included, in the argument `address`, and the path of the file in `body`. Straza checks the address before it asks anybody for an approval. Then it sends the file, and its answer names the file's MD5 and SHA-256.
3. Last, the agent calls `review_attachment_finish` with the attachment's id from the first answer and the MD5 in `sourceFileChecksum`.

Apple then checks the file. To let the agent see whether it passed, add a tool with the access `read` on `/v1/appStoreReviewAttachments/{id}`, whose answer holds the state in `assetDeliveryState`.

App Review takes one attachment for each version. Put several files into one zip, and delete the old attachment before you send another one.

The first call also needs the id of the version's App Review information. To let the agent look it up, add a tool with the access `read` on `/v1/appStoreVersions/{id}/appStoreReviewDetail`. [A token Straza signs itself]({{< relref "guides/serve-mcp-apps/rest-api-server.md#a-token-straza-signs-itself" >}}) explains the credential.

Straza sends the whole file to one address. When an API splits a large file over several addresses, the agent has to stop. Say so in the tool's description, as `upload_send` does.

Adobe PDF Services, Mux and Amazon's seller feeds take a file this way too.
{{< /details >}}

{{< details summary="The keys of an address" >}}

| Key | Value |
|---|---|
| `hosts` | Required. 1 to 8 host names at which the API hands out addresses. `*.` in front of a name stands for every host below it. |
| `from` | Required. The tools whose answer holds the address, each with the place of the address in that JSON answer. |

Write a place from the outside in, with dots between the names and `[]` after a list, such as `data.attributes.uploadOperations[].url`. You need no `maxResponseBytes` on a tool in `from`. If you set one, keep it at 1048576 or below.

An API's documentation does not always name the real hosts. Apple's articles show addresses below `blobstore.apple.com`, but App Store Connect handed out one below `object-storage.apple.com` on 25 December 2026. When Straza refuses an address, it names the host. Check that the host belongs to the API's vendor, add it to `hosts` and publish the server again.

A tool with `request.address` has the method PUT or POST and the encoding `raw` or `multipart`, and its body marks a file. Its parameters can go in a header only. Straza adds the argument `address` to the tool by itself, so do not declare it.

Straza sends to an `https` address on port 443 only. When an API hands out an address with another port, as some storage on your own network does, Straza refuses it.

When the API hands out an address on its own host, the tool needs no `request.address`. Give it a `request.path` with the changing part as a parameter, such as `/uploads/{id}`.
{{< /details >}}

{{< details summary="What protects the file and the address" >}}

Straza takes only an address with a valid mark. The mark shows that this API handed the address out in answer to an earlier call that the same person or agent made through Straza. A storage host often serves every customer of its vendor. Without the mark, a text that fools the agent could name a stranger's address on the same host, or a colleague's, and the file would go there. So whoever reserves an upload also has to send it.

Whoever publishes the draft ticks the hosts that files may go to. A later draft that takes the address from another tool, or from another place in its answer, asks for a tick too.

Straza never sends the server's credential, a person's token or the document's fixed `headers` to the address, and it follows no redirect. It checks the file's type, size and SHA-256 as for every file. An approval counts for this file and this address, unless the rule has `binding: tool`.

Whoever holds the query of an address can write there, so Straza leaves it out of the call's audit record, its approval and the log. You see `?…` in its place. When the agent copies the address into another tool's argument, the record keeps it as the agent wrote it. Some APIs, such as Slack, put the secret into the path. Straza masks any part of the path that looks randomly generated and leaves the rest readable. The fields of a `multipart` form stay readable too. When one of them signs the upload, anyone who reads the audit log can use it until it expires, so decide who may read the log with that in mind.
{{< /details >}}

## What an agent may send {.nostep}


The file has to lie in the folder where the harness started `straza mcp`. Straza follows links first, so a link to a file outside is refused. Start the harness in a project folder. If it starts in a home folder, a folder above it or the root of a drive, Straza sends no file.

Straza reads the type from the file's first 512 bytes and never from its name. It recognizes the format only, so any zip file passes as an app bundle.

Most key files are text and pass where a tool takes `text/plain`, `application/json` or `*/*`. A binary key store such as a `.p12` file passes where a tool takes a type that Straza cannot recognize, such as `image/heic` or `video/mp4`. The folder alone does not stop them, because a program can copy a file into it. What stops them is a narrow list of `types`, an approver who reads the name, or a deny rule on the path.

A policy rule that denies reading the file also stops the upload, and so does one with `mode: approve` or `mode: serverCheck`. This rule keeps key files on the machine:

```yaml
- id: no-key-files
  tools: [file.read]
  paths:
    # Patterns tell upper from lower case, so name each spelling that occurs.
    deny: ["**/*.pem", "**/*.p8", "**/*.p12", "**/.env*"]
  reason: "Straza: key files stay on this machine."
```

## What an approver sees {.nostep}


An approver sees the call's arguments, with one line in place of the file:

`app-release.aab, 26.1 MB, application/zip, SHA-256 8dc567c57a81`

It shows the first 12 characters of the SHA-256 and nothing of the content. With `approval.preview.enabled` off, the approver sees no arguments. An approval counts for exactly this file, unless the rule has `binding: tool`, which covers any file.


{{< details summary="When an approval is used" >}}
strazad uses the approval right before the end of the first file goes out. If an upload breaks off before that point, the approval stays unused, and the same call can still run on it until it expires. After that point the approval is used, even when a later file fails. It is also used when an API answers early as if the call had run, but not when an upload address redirects before that point.

Before the end of each later file goes out, strazad checks the call and the person who approved it once more. If you locked or disabled that person by then, or the sponsor who approved was replaced, that file does not go out and the upload breaks off.
{{< /details >}}

## What the audit log keeps {.nostep}



The call's allow record lists each file under `files`: the argument that took it, name, type, size and full SHA-256. For the example above:

```json
"files": [
  {
    "field": "body",
    "name": "app-release.aab",
    "sha256": "8dc567c57a81d11fc4ccb5b4d300a20611a9b94dcddd6ff83ee60f6ca0efdcb7",
    "size": 26099919,
    "type": "application/zip"
  }
]
```

Its outcome record says how the call ended, and an upload that broke off has [words of its own]({{< relref "reference/events.md#call-outcomes" >}}). The check on the agent's machine leaves a `file.read` record with the file's name.

None of these records holds a byte of the file or names its folder, and Straza stores no copy.

## When a file is not sent {.nostep}


The agent reads why. A sentence that begins with `Straza:` tells it to stop and tell its user. After most others it can correct the call or try again. In each case below, the API did not get the whole request.

{{< details summary="What the agent reads, and what to do" >}}
| The agent reads | What to do |
|---|---|
| `lies outside … the folder this harness works in` | The agent copies the file into its folder and gives the new path. |
| `is not a plain file` | The path names a folder or a device. The agent packs a folder into one file first. |
| `Nothing was sent. Give another file.` | The type or the size does not fit the tool. If it should, change `types` or `maxBytes` in the document. |
| `this harness was started in …, which is the home folder or a folder above it` | Start the harness in a project folder. |
| `this machine's policy forbids reading` | A rule denies the read. Change the rule only if this file may leave the machine. |
| `A proxy in front of the Straza server refused the file because of its size (HTTP 413)` | The agent tells its user. Raise the proxy's limit, as [Set up the proxy](#set-up-the-proxy) says. |
| `A proxy in front of the Straza server broke off the upload, probably because it took too long` | The agent tells its user. Raise the proxy's time limit for a request, as [Set up the proxy](#set-up-the-proxy) says. |
| `this client sent text` | The agent tells its user. Update the `straza` client on that machine. |
| `changed after it was checked` | The file was written during the upload. The agent waits for the build to end and calls again. |
| `The connection broke during the upload` | The agent calls again. If it always breaks after the same time, look at the time limits of your proxy. |
| `The upload moved less than 1 MB in a minute` | The network or the API is too slow or stalls. The agent calls again. If it repeats, look at the way from the machine to strazad and from there to the API. |
| `The Straza server is busy with other files` | The agent calls again in a few seconds. If it repeats, give strazad more processors or add replicas. |
| `sends files only to` | The host of the address is not in the tool's `hosts`. If the API hands out addresses on that host, add it to `hosts` in the document. |
| `the address is not one that … answered to a call of yours` | The agent copies the whole address, with the part after `#`, from the answer of the tool that the sentence names. If it has no address from that tool, or somebody else reserved the upload, it reserves one itself. |
| `is not a plain https address on port 443` | The agent gives the address exactly as the tool answered it, with the part after `#`. An address with another port cannot be used. |
| `The approval for this file does not count any more` | The agent calls again, and strazad asks for a new approval. |
| `your access changed during the upload` | The sentence names the cause: the session, role, rule, sponsor, server or its credential changed, the person who approved the call may not decide it any more, or strazad could not check. |
{{< /details >}}

## Limits {.nostep}

A call takes up to 10 files, each up to the document's `maxBytes`. An upload has no time limit while at least 1 MB moves in each minute.


{{< details summary="All limits" >}}
| Limit | Value |
|---|---|
| Files in one call | 10 |
| Size of one file | `maxBytes` of the document, at most 5 GiB |
| Name of a file | 255 bytes, without a double quote, a backslash or a control character |
| Calls with files of one person or agent at once | 2 on each replica |
| Calls with files at once | 16 for each processor that Go counts in a replica. Under the chart's CPU limit of 1, Go counts 2 on a node that has them, which gives 32. |
| Speed of all files together | 50 MB a second for each processor that Go counts in a replica, so 100 MB a second under the chart's CPU limit of 1 |
| Slowest upload | 1 MB in each minute. A slower one is stopped. |
| Time for an upload | None. The tool's `limits.timeoutSeconds` starts after the last byte. |

The limit `server.mcpMaxBodyBytes` counts the call and not its files.
{{< /details >}}

## Set up the proxy {.nostep}


A proxy in front of strazad carries all files of a call in one request. By default, the NGINX ingress refuses a request body over 1 MB. Traefik ends a request that takes longer than 60 seconds to arrive, and a file of 200 MB takes 160 seconds at 10 Mbit a second. Raise the size limit above your largest call with all its files, turn request buffering off, and fit the time limit to your slowest upload. [Kubernetes with Helm]({{< relref "guides/operate/kubernetes-with-helm.md#an-ingress-for-files" >}}) names the settings for both.

## Set up the client {.nostep}


Codex ends a tool call after 60 seconds by default, and both the wait for an approval and the upload count. In `~/.codex/config.toml`, or the `config.toml` in `$CODEX_HOME` when that is set, add this line right below the one that starts `# END straza-managed`:

```toml
# Below Straza's block, because Straza writes the lines inside it again.
tool_timeout_sec = 600
```


{{< details summary="Older clients and servers" >}}
An older `straza` client sends the path as text. strazad refuses the call before asking for approval, and the agent tells its user to update the client. Then restart the harness, and `straza service` too if no package updated it.

Upgrade every strazad replica before you publish the first document with a mark. A strazad that does not know the mark does not start that server, so if you go back to an older strazad, the server is missing until you upgrade again. The same holds for the first document with `request.address`.
{{< /details >}}

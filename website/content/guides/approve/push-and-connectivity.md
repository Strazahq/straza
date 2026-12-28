---
title: Push delivery and connectivity
description: Every enrolled phone can reach the approver listener, push wakes it for each request, and you have checked both from the server.
summary: >-
  A phone reaches strazad over HTTPS on the approver listener, at an address it must be able to
  open from wherever the approver stands. Push only wakes the app and never carries the
  command, its arguments or a name. Without push, the app still decides by polling while it is
  open.
pagetype: how-to
weight: 40
who: Admin
where: strazad config file, the console, and a shell on the phone's network
steps: true
modes: [console, cli]
mode_default: console
draft: false
aliases:
  - /guides/approve/push-delivery/
  - /guides/approve/connectivity/
tested:
  version: v1.1.0-117-g106081a8
  platform: Read only against the demo stack on this box, which runs v1.1.0-104-g07d2df0e under the enterprise profile, where the version endpoint, the push lines of the strazad log, the channel status route with an admin session and the approver listener's three answers were read live. The two boot refusals of the listener and the ingress shape's enroll output were run on a throwaway standalone server at v1.1.0-117-g106081a8. No phone, tunnel, relay send, direct Firebase or APNs lane was run, and the console's Channels tab was read at source
  date: 2026-10-06
  except: a real phone, a tunnel, any push send and the console's Channels tab, none of which ran
applies_to: both
keywords: push delivery relay webpush ntfy unifiedpush firebase apns phone approval connectivity tunnel listener approver network
---


You, as the admin who runs strazad, give every enrolled phone a server address it can reach, and choose how Straza wakes the phone for each request. The setup lives in the strazad configuration, and the checks run from the console. By the end of this page the approver listener has an address the phone can open, push reaches the phones, and you have checked both from the server side.


The phone connects to Straza over HTTPS. It fetches pending requests and sends signed decisions directly to the server. Push is the wake-up. When a rule holds a call, Straza sends the request to the approver's phone as a push notification, and the app opens on it.

The push carries a version, a reference and a kind, and nothing else, so the push service never sees the command, its arguments or a username. The phone fetches the request from the server it enrolled with, so a forged push cannot redirect a decision. If that connection cannot be made before the request expires, the call is denied.


Push is never the only path. The Straza approver app polls the pending queue every 15 seconds while it is open, and the self-service page in a browser polls every 5 seconds. That poll is the floor. A deployment with no push lane, even an air-gapped server with no outbound route, still gets its decisions, with that much delay and only while the app is in front of the person. Set the rule's `timeoutSeconds` with the poll floor in mind.

## Before you start {.nostep}

- Write access to the strazad configuration.
- A way for the phone to reach one address: the same Wi-Fi, a VPN profile on the phone, or a tunnel hostname.

Enrolling the phone comes after this page, in [Approve on a phone]({{< relref "guides/approve/phone.md" >}}).

## Check the approver listener


strazad serves the phone on a dedicated HTTPS listener that answers only the approver routes, on port 8443 by default. Standalone mints a certificate at first boot and keeps the key pair under the data directory. In enterprise, turn on auto-mint or supply a certificate yourself. [Standalone and enterprise compared]({{< relref "reference/standalone-and-enterprise.md#approver" >}}) shows both defaults.

The enrollment QR supplies the public-key pin, so a self-signed certificate works. Its hostname must still match the advertised host, and the certificate must stay valid. An auto-minted pair lasts 820 days. Replacing it changes the pin, and every phone must enroll again. Revoke the old phones first, as [Replace the approver certificate]({{< relref "guides/operate/tls-and-exposure.md#replace-the-approver-certificate" >}}) shows.

{{< only form="cli" >}}The console shows the listener's address and pin only when it mints an enroll token, so read them from the version endpoint.{{< /only >}}

{{< command terminal="Terminal" purpose="check" >}}
```sh
curl -s http://localhost:8420/version
```
{{< /command >}}

```text
{"version":"v1.1.0-104-g07d2df0e","commit":"07d2df0e1c3ef4c0057d2dd204b41b9180aefc75","go":"go1.26.8","os":"linux","arch":"amd64","profile":"enterprise","runtimes":["remote"],"approver":{"public_url":"https://127.0.0.1:8443","tls_spki_pin":"sha256/FWLhewF1uqb8mj2+J0OTVM2TuIE8vNQdt5lYjwWmpy4=","cert_not_after":"2028-12-29T16:18:42Z","auto_minted":true,"cert_file":"/var/lib/straza/approver-tls/cert.pem"}}
```

{{< see >}}The `approver` block names the `public_url` a phone dials, its `tls_spki_pin` and the certificate's `cert_not_after`.{{< /see >}}


The settings live under `server.approverTLS`. The small line under each setting is its environment variable.

| Setting | What it sets |
|---|---|
| `server.approverTLS.listen`<span class="knob">STRAZA_APPROVER_TLS_LISTEN</span> | The address of the listener. Auto-mint fills in `:8443`. |
| `server.approverTLS.certFile`<span class="knob">STRAZA_APPROVER_TLS_CERT_FILE</span> | The PEM certificate a phone pins at enrollment. |
| `server.approverTLS.keyFile`<span class="knob">STRAZA_APPROVER_TLS_KEY_FILE</span> | The private key of that certificate. |
| `server.approverTLS.publicUrl`<span class="knob">STRAZA_APPROVER_TLS_PUBLIC_URL</span> | The https URL a phone dials, written into the QR as it stands. |
| `server.approverTLS.autoMint`<span class="knob">STRAZA_APPROVER_TLS_AUTO_MINT</span> | Lets strazad fill in the keys you leave unset at boot. |


{{< fails >}}
`Set server.approverTLS.listen to a free port, or server.approverTLS.autoMint: false to run without the dedicated approver surface`
: Another process holds the port, so boot is refused. Give the listener another `listen`, or turn it off as [Undo](#undo) shows.

`approver TLS state is half-present:`
: One half of the key pair is missing, and strazad refuses to mint a second pair behind the phones' backs. Restore the missing file from backup. Deleting both files mints a new pair at the next boot, which changes the pin, so every phone must enroll again.
{{< /fails >}}

## Make the address reachable from the phone


The QR names one address, and the phone must be able to open it from wherever the approver stands. You choose it once, when you set `server.approverTLS.publicUrl`. It takes one of three shapes:

- On a home or office network, the server's LAN address works while the phone is on the same Wi-Fi.
- Away from it, a WireGuard or Tailscale profile on the phone makes the same private address reachable. A request raised while the profile is off waits and then expires.
- For a server reached on a public hostname through a tunnel or a proxy that passes the TLS connection on unopened, set that hostname. A proxy that ends TLS itself needs `server.approverPublicUrl` instead, as described below.


In Docker, Podman or a Kubernetes pod, strazad can guess only an address on the container's own network. Set `server.approverTLS.publicUrl` there before the first start, as [Pair phones with this server]({{< relref "guides/operate/docker.md#pair-phones-with-this-server" >}}) shows for Docker. If the certificate strazad already minted does not name the host you set, strazad refuses to create the QR code until you [replace the certificate]({{< relref "guides/operate/tls-and-exposure.md#replace-the-approver-certificate" >}}).

{{< fails >}}
`strazad runs in a container and guessed the address 172.17.0.2, which a phone outside the container cannot dial. Set server.approverTLS.publicUrl (env STRAZA_APPROVER_TLS_PUBLIC_URL) to an https URL the phone reaches, publish that port, restart strazad, and mint again`
: strazad refuses to create a phone's QR code while the approver address is one it guessed in a container. Set the address as the sentence says. Behind an ingress with a public certificate, set `server.approverPublicUrl` to the ingress and `server.approverTLS.autoMint: false` instead, as the next paragraph shows.
{{< /fails >}}


A proxy or ingress may terminate TLS for the approver surface on its own public hostname, with a public certificate. Then set `server.approverPublicUrl` to that hostname, and leave the dedicated listener off with `server.approverTLS.autoMint: false` and no `server.approverTLS.publicUrl`. A `server.approverTLS.publicUrl`, which auto-mint fills in on its own, wins over `server.approverPublicUrl`.

The QR then carries no pin, and the phone trusts the system store. The console's enroll sheet says `public certificate` under `How the phone trusts it`. Do not set `server.approverTLS.publicUrl` to the hostname of a proxy that ends TLS. strazad accepts it, and the QR then carries the pin of the listener behind the proxy, a key that the host the phone dials never presents.


These four situations cover most deployments.

| Situation | The push | The decision |
|---|---|---|
| Server on a home network, phone on the same Wi-Fi | Arrives through the push service | Travels directly to the server |
| Phone away, with its VPN profile on | Arrives through the push service | Travels over the VPN |
| Phone away, with its VPN profile off | Still arrives | Cannot travel, so the request waits and is denied at timeout |
| Fully air-gapped server | Nothing is pushed | The app decides by polling while it is on the network |

## Choose how push reaches the phone


Each push lane is a different route from your server to a phone.

| Lane | Phones it reaches | What the deployment holds | Vendor account |
|---|---|---|---|
| Hosted relay | the Straza approver app on iOS and Android | an anonymous token strazad mints | none |
| WebPush | the self-service page in a browser, an iOS home-screen app, and an ntfy app registered with keys | a VAPID key strazad mints | none |
| Plain ntfy | the ntfy app on Android, or any UnifiedPush app | an allowlist of push hosts | none |
| Your own Firebase | Android phones, direct | a service account file plus four public ids | Google |
| Your own APNs | iOS phones, direct | a .p8 key plus a key id, a team id and a topic | Apple |


The relay covers both platforms at once, and it is the only way to reach the iOS app without an Apple key of your own. Turning it on beside a direct Firebase or APNs sender refuses boot, so a preference between two senders for one platform is never silent.

Each lane below has a table of its settings. The small line under each setting is its environment variable.

### The hosted relay


The relay needs nothing created on your side. With the relay on, strazad registers with it once, anonymously, and every push for a native phone travels through it. The quickstart compose template and the Helm chart ship the relay on, in plain sight, and each says where its off switch is.

```yaml
approval:
  push:
    relay:
      enabled: true
      tokenFile: /var/lib/straza/push-relay-token
```


| Setting | What it sets |
|---|---|
| `approval.push.relay.enabled`<span class="knob">STRAZA_APPROVAL_PUSH_RELAY_ENABLED</span> | Turns the lane on. `false` turns it off at the next boot, and the token file may stay for the next time. |
| `approval.push.relay.tokenFile`<span class="knob">STRAZA_APPROVAL_PUSH_RELAY_TOKEN_FILE</span> | Where the anonymous token lives. Required when the relay is on. |
| `approval.push.relay.url`<span class="knob">STRAZA_APPROVAL_PUSH_RELAY_URL</span> | The relay. Empty means the Straza-operated one at `https://push.straza.ai`. |

strazad mints the token at the first boot that finds no file there and writes it with mode 0600. If the relay ever refuses the token, strazad mints a fresh one once. The relay keeps only a hash of the token and knows nobody by it.


What leaves your deployment is the envelope, a version, a reference and a kind, plus the push route the phone registered and a delivery deadline. The relay refuses any other field with a 400, so a command, an argument or a name cannot enter it even by mistake. It holds Straza's Apple key and Firebase service account and forwards to the phone. The verdict of that send comes back as a 200 with a delivered flag, so a platform refusal is never mistaken for a relay problem.


When a send through the relay fails, the strazad log holds the warning `approval push: relay send failed` with the `platform` and the cause in `err`, such as the status and reason the platform gave. [Follow one request in the log](#follow-one-request-in-the-log) names the other lines and their fields.


The relay allows five registrations per hour from one address and 120 sends per minute per token. A restart that keeps the token file registers nothing new. A pod whose data directory is an emptyDir mints a token on every start, which the chart's values file says beside its switch.

{{< details summary="When several replicas share the data directory" >}}

When two replicas start at the same moment, the first to create the token file keeps its token. The other uses the token in the file and logs that another replica registered first. After a refusal, a replica first looks for a newer token in the file, which another replica may have written, and registers only when the file still holds the refused one.
{{< /details >}}


{{< fails >}}
`approval.push.relay: tokenFile is required when the relay is enabled`
: Set `approval.push.relay.tokenFile` to a path under the data directory.

`approval.push.relay and approval.push.fcm are both enabled for the same lane`
: Keep one sender for Android. The relay needs no Firebase project, and your own Firebase sends direct with no relay.

`approval.push.relay and approval.push.apns are both configured for the same lane`
: Keep one sender for iOS, the relay or your own .p8 key.
{{< /fails >}}

### WebPush


| Setting | What it sets |
|---|---|
| `approval.push.webpush.vapidKeyFile`<span class="knob">STRAZA_APPROVAL_PUSH_WEBPUSH_VAPID_KEY_FILE</span> | Turns the lane on. Point it at a path under the data directory. On the Helm chart, set `webpush.existingSecret` instead, because the pod's data directory is temporary. |
| `approval.push.webpush.contact`<span class="knob">STRAZA_APPROVAL_PUSH_WEBPUSH_CONTACT</span> | Optional. A `mailto:` or `https:` address a push service may use to reach you. Refused when it is set without the key file. |

At the first boot that finds no file at the key path, strazad mints a P-256 key, writes it with mode 0600 and logs `webpush VAPID key minted`. When two replicas share the data directory and start at the same moment, one mints the key, and the other loads it whole and logs `webpush VAPID key loaded`. The public half rides every enroll QR. The self-service page in a browser, an iOS home-screen app and an ntfy app registered with keys all subscribe against it, once the host of their push service is in [`approval.push.allowedPushHosts`](#unifiedpush-and-ntfy).


{{< now title="Back up the VAPID key" >}}The key is the deployment's push identity. Replacing it strands every subscription made against the old one, and none of them registers again on its own. Back the file up with the sealing key and the approver TLS pair, and never rotate it casually. [Keys, certificates and tokens]({{< relref "security/keys-certificates-and-tokens.md" >}}) lists it with the rest.{{< /now >}}

### UnifiedPush and ntfy


An ntfy app subscribes to a topic on a server, and the phone registers that endpoint with strazad. `approval.push.allowedPushHosts`, `STRAZA_APPROVAL_PUSH_ALLOWED_HOSTS` in the environment, lists the hosts such an endpoint may point at, UnifiedPush or WebPush. strazad checks the list twice. It checks when the phone registers, so a refused endpoint is never stored, and again at every send, so a host removed from the list stops receiving.

An entry matches the host exactly. `*.notify.windows.com` matches every host under that suffix, which is how the browser push services that mint per-tenant hostnames get in.


The list is where your deployment's outbound push traffic may go, so nothing goes anywhere until you say where. A WebPush subscription needs the same list entry for its push service. That is why the templates name `ntfy.sh` and the four browser push hosts together.

{{< fails >}}
`host "ntfy.example.com" refused. approval.push.allowedPushHosts is empty, and no push host is allowed until it names the push services this deployment may contact`
: The list is empty, and the phone shows this 400 word for word. Add the push services this deployment may contact to `approval.push.allowedPushHosts`.

`host "ntfy.example.com" is not in approval.push.allowedPushHosts`
: The list does not name this push service. Add its host, if this deployment may contact it.
{{< /fails >}}


The list also binds where a send is redirected. strazad's push clients follow a redirect only within the scheme, host and port they sent to, and only as a 307 or 308. A push service therefore cannot pass the payload or a token to a host outside the list. Any other redirect, a loop of 10 redirects, or a Location that is not a valid address fails the send. The failure names the address and the redirect, and the channel's last delivery shows it.

### Your own Firebase


With your own Firebase project, strazad sends to Android phones itself.

| Setting | What it sets |
|---|---|
| `approval.push.fcm.enabled`<span class="knob">STRAZA_APPROVAL_PUSH_FCM_ENABLED</span> | Turns on the direct sender. |
| `approval.push.fcm.serviceAccountFile`<span class="knob">STRAZA_APPROVAL_PUSH_FCM_SERVICE_ACCOUNT_FILE</span> | The credential that signs every send. |
| `approval.push.fcm.projectId`<span class="knob">STRAZA_APPROVAL_PUSH_FCM_PROJECT_ID</span> | The project id, a public identifier. |
| `approval.push.fcm.appId`<span class="knob">STRAZA_APPROVAL_PUSH_FCM_APP_ID</span> | The Android app id, a public identifier. |
| `approval.push.fcm.apiKey`<span class="knob">STRAZA_APPROVAL_PUSH_FCM_API_KEY</span> | The API key, a public identifier. |
| `approval.push.fcm.senderId`<span class="knob">STRAZA_APPROVAL_PUSH_FCM_SENDER_ID</span> | The sender id, a public identifier. |

The service account file is the credential. It signs every send and stays on the server, and a copy of it sends pushes for your app. The four public identifiers reach the phone at enrollment, so the app can initialize Firebase for your project without a config file baked into it. Set all four. Boot refuses a partial set and names the missing ones, but `projectId` alone passes, and phones then get no Firebase config.


The Firebase console locations below were not checked against a Firebase project for this page.

| Value | Where the Firebase console shows it |
|---|---|
| The project id | Project settings, the General tab |
| The app id | The App ID of the Android app registered on the General tab, which `google-services.json` calls `mobilesdk_app_id` |
| The API key | `current_key` in the same file |
| The sender id | The project number, on the Cloud Messaging tab |
| The service account file | The Service accounts tab, where Generate new private key downloads it once |

### Your own APNs


With your own Apple key, strazad sends to iOS phones itself. Apple issues the .p8 key under Keys in the developer portal, lets you download it once, and shows its key id beside it. Unlike the other key files, strazad never mints it.

| Setting | What it sets |
|---|---|
| `approval.push.apns.keyFile`<span class="knob">STRAZA_APPROVAL_PUSH_APNS_KEY_FILE</span> | The switch: the path of the .p8 key. |
| `approval.push.apns.keyId`<span class="knob">STRAZA_APPROVAL_PUSH_APNS_KEY_ID</span> | The key id the portal shows beside the key. |
| `approval.push.apns.teamId`<span class="knob">STRAZA_APPROVAL_PUSH_APNS_TEAM_ID</span> | Your team id, from the portal's Membership page. |
| `approval.push.apns.topic`<span class="knob">STRAZA_APPROVAL_PUSH_APNS_TOPIC</span> | The bundle id of the Straza approver app build you sign. |
| `approval.push.apns.environment`<span class="knob">STRAZA_APPROVAL_PUSH_APNS_ENVIRONMENT</span> | How that build was signed: `production`, the default, or `sandbox`. |


Boot refuses the key file without the key id, the team id and the topic, and names the missing ones. Use `production` for every TestFlight and App Store build, and `sandbox` only for a build signed with a development profile. A token from one environment sent to the other fails as `BadDeviceToken`.

The key is a credential and never an identity. A leaked or lost key is revoked in the portal and replaced, and no phone enrolls again.

## Check the path from the server

{{< console >}}

{{< clicks "Approvals" "Channels" >}}

The Channels tab gives push one row. Its `Detail` cell carries the server's own sentence naming the lanes and the allowed hosts. Its `Reaches` cell counts the enrolled devices against the ones that registered a push route, with a `See which` link into the Approver devices tab.

```table
CHANNEL   STATUS   DETAIL                                                                                                                                                                 REACHES                                  LAST DELIVERY
push      on       fcm off · webpush on · apns off · relay on · allowed hosts: *.notify.windows.com, fcm.googleapis.com, ntfy.sh, updates.push.services.mozilla.com, web.push.apple.com   0 devices enrolled, 0 with a push route  never
```

The row is the push channel as the demo stack's channel route answered it, in the console's words. A gap between the two numbers in `Reaches` means a phone that decides only while its app is open. Here no device is enrolled yet.


A configured lane's row carries **Send a test**. It pushes a content-free line through the real delivery path and reports each registered route's outcome. A target that reads `failed` is a route problem and never a policy one. If one reads `delivered` and the phone shows nothing, check its notification permission and close the Android app, which shows no notification while it is open.

{{< shot name="channels-push-test" caption="The push row of the Channels tab, with **Send a test** at its end." >}}
{{< /console >}}

{{< cli >}}

strazactl has no command for the channels. With an admin token, `GET /v1/admin/approvals/channels` returns the same row the console shows, and `POST /v1/admin/approvals/channels/push/test` sends the same content-free test.
{{< /cli >}}


The strazad log is the positive control at boot. With the relay on, it prints `push relay client ready` with the relay URL and the token file. The WebPush lane prints `webpush VAPID key minted` at its first boot and `webpush VAPID key loaded` after that. On the demo stack, whose token file is `/var/lib/straza/relay-token`, the two lines read as follows, with the time field trimmed.

```text
{"level":"INFO","msg":"webpush VAPID key loaded","file":"/var/lib/straza/webpush-vapid.pem"}
{"level":"INFO","msg":"push relay client ready","url":"https://push.straza.ai","tokenFile":"/var/lib/straza/relay-token"}
```


From a shell on the phone's network, the listener answers `/readyz` without a device credential, and otherwise only the requests that enroll a device or renew its credential. On the demo stack a request to `/v1/approver/pending` without one is refused with 401, and a request for the root path is answered 404. Both are the expected shape and prove that the address and the port are reachable.

### Follow one request in the log


When an approver's phone shows nothing, take the request's id from the `ID` column of `strazactl approvals list` and search the strazad log for it. When push announces the request, strazad writes these lines, each with that id in `id`. If no replica's log has such a line, the rule's `approve.notify` leaves out `push`, or no push lane is configured.

| Line | Level | When |
|---|---|---|
| `approval push decide: announced` | Info | Once for each push of the request, with `trigger` set to `created` or `reminder` |
| `approval push decide: user skipped` | Debug | For each person with a push route whom the request's rule leaves out, with the `reason` |
| `approval push: sent` | Info | For each route whose lane accepted the push |
| `approval push: relay send failed`, or the same line with another lane's name | Warn | For each failed send, with the cause in `err`. A UnifiedPush host removed from the list logs `unifiedpush endpoint host not allowed, skipped` instead |

The announced line counts who gets the push. `users_with_route` counts the people who registered a push route, `eligible` those of them who get this push, `routes` the sends strazad started for them, and `lookup_failed` the people strazad could not read. When `eligible` is 0, strazad sends this request to no phone. The skipped lines appear only at log level `debug`.

Each send line also has `push`, which is `decide` for a request or a new device that waits, or `status` for the notice that tells the requester it was decided or expired. Then come the `device`, the `user` and the route's `kind`, and `via` names the lane that sent it: `relay`, `apns`, `fcm`, `webpush` or `unifiedpush`. `apns_id` follows when the lane knows Apple's id for the send. For a new device, `id` is the device's id, and the announced line has `trigger` set to `device`. A `status` push writes no announced line. **Send a test** sends a `status` push too, with an `id` that starts with `test:`.

strazad does not try a failed push again later. Only a refused relay token or an expired APNs provider token gets one immediate retry with a new token. The approver still finds the request in the app when they open it.


{{< fails >}}
`approval push: an apns route exists, but strazad has no APNs key and the relay is off, so this device is not notified. Turn on approval.push.relay or set approval.push.apns.keyFile`
: An iPhone registered for push, but this server has neither an APNs key of its own nor the relay. Turn on [the hosted relay](#the-hosted-relay), or set up [your own APNs](#your-own-apns).

`approval push: an fcm route exists, but strazad has no Firebase sender and the relay is off, so this device is not notified. Turn on approval.push.relay or set approval.push.fcm`
: The same holds for an Android phone and Firebase. Turn on the relay, or set up [your own Firebase](#your-own-firebase) with its service account file and the four public ids.

`approval push decide: strazad could not read some people, so they get no push for this request. Check that the database answers`
: `failed` counts the people strazad skipped for this request, and `err` holds the first error it met. Check that the database answers, then run `strazactl status`.
{{< /fails >}}


A device keeps one push route of each kind. When the app registers a new APNs token, Firebase token, WebPush subscription or UnifiedPush endpoint, strazad removes the device's older route of that kind. For APNs the log then reads `approval push: the device registered a new apns token, so its older apns registration was removed`, with `device`, `kind` and the number `removed`.

## Undo {.nostep}


To remove the dedicated listener, set `server.approverTLS.autoMint: false`, take out its `listen`, `certFile`, `keyFile` and `publicUrl`, and restart. If only some of the four stay, strazad refuses to boot. Enrolled phones then cannot decide until people enroll them again against another address. Revoke the old phones before that, as [Replace the approver certificate]({{< relref "guides/operate/tls-and-exposure.md#replace-the-approver-certificate" >}}) shows. To turn the relay off again, set `approval.push.relay.enabled: false`, as [The hosted relay](#the-hosted-relay) shows.

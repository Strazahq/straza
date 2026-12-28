---
title: Approve in the browser
description: A person who is not an admin sets up their own browser on the self-service page and decides the requests routed to them, each decision signed by a key that never leaves that browser.
summary: >-
  A person who is not an admin decides the held calls routed to them on the self-service page,
  in a browser they set up once. The setup makes a signing key that never leaves that browser,
  so every decision is signed and nobody can decide for them from a copied link. The person
  needs the role `straza-enroll-browser`.
pagetype: how-to
weight: 15
draft: false
tested:
  version: v1.1.0-117-g106081a8
  platform: A throwaway standalone server on Linux. The approver lena signed in on the self-service page in headless Chromium, enabled the browser and approved alice's held kubectl apply, which her machine then ran through the Claude Code hook. That sign-in was the code sign-in of its time, and the browser sign-in that replaced it was written from the code on 2026-10-22 and not walked. The strip sentence and the approved toast of a hook hold were reworded from the code on 2026-11-03 and not walked. Home, Devices, the setup dialog and the request dialog were rewritten from the code on 2026-11-15 and not walked. Allowing the browser on a phone was written from the code on 2026-12-22 and not walked. The signed-out page, the sign-in that a browser needs, the words of a notification, the four pages with their menu and the window of a request were written from the code on 2026-12-27 and not walked
  date: 2026-10-06
  except: every step on the self-service page, written from the code since that walk and not walked again
applies_to: both
who: The approver, after an admin gives them the role
where: Self-service page
steps: true
keywords: approve browser self-service set up this browser devices approver device requests decide straza-enroll-browser signed decision
---


The self-service page is the part of Straza for any signed-in person, at `/self-service/` on your server. Its menu holds **Home**, **Approvals**, **MCP servers** and **Devices**, and **Approvals** lists the requests that are yours to decide. A person who is not an admin decides there from a browser they set up once. The setup makes a signing key that stays in that browser, so every decision is signed by that browser, and nobody can decide for the person from a copied link. An admin among the deciders can also answer in the console, as [Approve in the console]({{< relref "guides/approve/console.md" >}}) shows.

## Before you start {.nostep}


- A rule that routes requests to the person: as a holder of an approver role it names, as the sponsor of an agent, or as the person behind their own agent. [Hold a call for a person]({{< relref "guides/write-policy/hold-for-a-human.md" >}}) writes such a rule.
- A browser in a normal window that keeps its site storage. A private window throws the key away when it closes.
- The person's account on the server, at the identity provider your server signs in with.

## Give the person the browser role


Only a person who holds `straza-enroll-browser`, or `straza-admin`, may set up a browser. When your identity manager feeds Straza over SCIM, assign the role there. Otherwise, as the admin, assign it in the console or from a terminal.

{{< clicks "Roles" "straza-enroll-browser" "Assign to a user" "Assign role" >}}

Pick the person under **User** before you press **Assign role**.

{{< command terminal="Terminal" purpose="administration" >}}
```sh
strazactl assign straza-enroll-browser --user lena
```
{{< /command >}}

{{< see >}}`assigned straza-enroll-browser to lena`{{< /see >}}

## Sign in on the self-service page


The person opens `/self-service/` on the server, for example `http://127.0.0.1:8420/self-service/` on a standalone server, and presses **Sign in** on the card, which is the whole page until then. The tab goes straight to the identity provider, or to the server's own sign-in page on a standalone server. After the sign-in the tab comes back to the address the person opened, so a link to a request opens that request. An admin who opened `/self-service/` itself lands in the console, where **Self-service** in the menu under their name leads back.

{{< shot name="selfservice-signin" caption="The self-service page before sign-in, a card with **Sign in**." >}}

**Home** shows what waits for you, and on the first visit it offers a short tour. While you have nothing to approve with, it shows a row under **Devices**. A request that waits already shows under **Approvals**, but only a device that is set up answers it.

{{< see >}}`No device to approve with`, with the button **Use this browser**.{{< /see >}}

## Set up this browser


{{< clicks "Home" "Use this browser" >}}

When you already approve from a phone, press **Set up** on the row `This browser` under **Devices** instead.

{{< shot name="selfservice-enable" caption="The dialog that sets up the browser, with **Name for this browser** and **Set up**." >}}

The dialog opens with `Straza makes a key that stays in this browser and cannot be copied out. Your approvals are signed with it.`

Give the browser a name under **Name for this browser**, such as `lena-laptop`. You see it on **Devices**, and your administrators see it in their list of approver devices, so pick one you recognise. Where the browser can receive notifications, the box `Notify me in this browser when a request waits` is ticked, and the browser asks its permission once. Press **Set up**.

{{< see >}}`Set up. This browser approves as lena.`{{< /see >}}


A person who has a phone with build 39 or later of the Straza approver app allows the browser there first. The dialog shows `Allow this browser in the Straza app on iPhone 17.` with a six-digit code and the minutes left. On the phone, the person opens the request, types that code and confirms with fingerprint, face or screen lock. [Allow a new device]({{< relref "guides/approve/phone.md#allow-a-new-device" >}}) describes the phone's side. Until then the browser decides nothing. While the person is signed in, **Home** and **Devices** keep showing the code, and **Approvals** still lists what waits for them. Once the phone allows it, the page says that the browser is set up, as above.

The app in the App Store and on Google Play today is older than build 39. A person with no phone, or with an older app on every phone, has a browser that approves at once. A browser never allows another device.

**Devices** now lists the browser, marked `this browser` and `Can approve`, with its last use and whether its notifications are on. Its credential renews itself when you decide a request, and again when an expired one is refused, so it has no expiry to act on.

**Turn on notifications** and **Turn off notifications** on that row switch whether Straza pushes each request to this browser. Where the deployment sends no browser push, the help icon beside `Notifications off` says `Straza is not set up to send browser notifications.`, and the browser shows requests while the page is open and you are signed in. [Push delivery and connectivity]({{< relref "guides/approve/push-and-connectivity.md" >}}) sets up push.

{{< fails >}}
`No role to approve`
: **Devices** shows this row, and its help icon says `Ask your administrator for a role that lets you approve.` The account lacks `straza-enroll-browser`. Ask your admin for it, as the first step shows.

`This browser does not let the page keep a key, so it cannot be set up to approve. Use a normal window, or approve from the Straza approver app on your phone.`
: The browser refuses site storage, as some private windows do. Open the page in a normal window.

`Add a phone under Devices to answer.`
: The account holds `straza-enroll-mobile` only. Use **Add a phone** on **Devices**, as [Approve on a phone]({{< relref "guides/approve/phone.md" >}}) shows, or ask for the browser role.

`Straza did not make a code, because another device already waits to be allowed. If that device is not in your hand, deny it in the Straza app on your phone. You can make a new code after 2026-12-22 14:22:31 UTC.`
: One new device of a person waits at a time, for at most 15 minutes. Allow that device first, or set up this browser after the time given.

`Straza did not make a code, because the device that was denied or cancelled still holds the one place for a new device. You can make a new code after 2026-12-22 14:22:31 UTC.`
: A denied or cancelled device keeps the place until its 15 minutes are over. An admin who revokes that device frees the place at once.

`This browser was not allowed, so it cannot approve. If that was a mistake, set it up again after 14:22 UTC.`
: The browser was denied on the phone or removed while it waited. Set it up again after that time.

`Nobody allowed this browser within 15 minutes, so Straza removed it. Set it up again to try once more.`
: The 15 minutes count from the setup. Have the phone at hand before you set it up again.
{{< /fails >}}

## Decide a request


{{< clicks "Approvals" "Review" >}}

{{< shot name="selfservice-requests" caption="A waiting request on **Approvals**." >}}

**Waiting** lists the open requests, each with the call, the agent's reason, who asks and the time left. A request that is yours to decide has **Review**, and any other says who decides it. **Decided** below lists the answered ones, and pressing the call of one opens its record.

**Review** opens the request in a window. It shows the agent's reason, marked `unverified`, then the command or the parameters, and at the foot what a yes covers, such as `this exact command`. **Details** holds the rest, such as who can decide and what each answer does. When the time runs out the call is denied.

Type an optional reason in **Reason, optional**. The audit record keeps it, and when you deny the call the agent reads it too. Then press **Approve** or **Deny**.

{{< see >}}`Approved. kubectl apply -f deploy/app.yaml runs for alice if the agent retries it soon.`{{< /see >}}

The agent's retry of the same call then runs.


A browser shows and answers a request only while the person who set it up is signed in on the page, and its key signs each decision. A notification says `Approval needed` and `Open Straza to see it.`, and it names no request. When somebody else signs in, **Devices** marks the browser `Set up for another user`, and they remove it there before they set it up for themselves.

{{< fails >}}
`This request was already approved.`
: Another person who may decide answered first. Nothing more is needed.

`The call was denied. The agent can ask again.`
: The time ran out before you answered, and only a new try by the agent raises a new request.

`Straza no longer accepts this browser's key, so nothing was decided. Remove this browser under Devices, then set it up again.`
: Your account is disabled or locked, or the server refused the key. Ask your admin before you remove the browser.
{{< /fails >}}

## Check the record


The decision lands on the audit chain as an approval record with the channel `browser`, the device that signed it and the reason. An admin picks **Approvals** under **Kind of record** on the console's Audit, or runs `strazactl audit tail`.

{{< details summary="Recorded output, the resolution record" >}}
```text
#40 [alice] {"data":{"approvalId":"01a112cb-06c3-71c6-ab77-04a1572687d9","channel":"browser","decidedBy":"01a112c8-8c38-71e5-98b5-b1c98a35be95","decidedDeviceId":"apd_01a112cb-7661-7797-9e38-b77aa2690d61","decidedReason":"Release 4.2 is approved in the change board.","lane":"hook","phase":"resolution","rule":"hold-kubectl-apply","session":"01a112c9-b791-7c3c-b06c-758404a6eb9f","set":"kubectl-apply-hold","state":"approved","summary":"shell.exec: kubectl apply -f deploy/app.yaml","user":"01a112c8-8bba-7882-a955-fdee5b4e414e"},"id":"ce133752-3f15-4ca6-b64c-c16ab76a2dc4","source":"strazad","specversion":"1.0","time":"2026-10-06T19:58:17.94788989Z","type":"straza.audit.approval"}
```
{{< /details >}}

## Remove the browser


On **Devices**, **Remove** on the browser's row asks first and says what follows, `You can no longer approve from this browser. Its key is deleted now and Straza forgets the device.` The person's other devices are untouched, and **Devices** removes their other browsers the same way. A phone is removed in the Straza approver app on that phone, or by an admin. A browser that is removed while it waits to be allowed keeps the person's one place for a new device until its 15 minutes are over. **Sign out**, in the menu under the person's name at the top right, ends the signed-in session. The browser then shows and answers no request until its person signs in again, and it keeps its key. On a shared machine, do both, and sign out at the identity provider too.

An admin revokes a lost browser in the console under **Approvals**, on the **Approver devices** tab, or with `strazactl approvers revoke <device-id>`.

## Next {.nostep}

- [Approve on a phone]({{< relref "guides/approve/phone.md" >}}) adds a phone that signs decisions in its secure hardware.
- [Approvals]({{< relref "concepts/approvals-model.md" >}}) explains who may decide which request, and why a person's own request needs a signed device.

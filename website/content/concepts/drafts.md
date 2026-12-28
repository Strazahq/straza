---
title: Drafts
description: Why each change to servers, roles and policy waits as a checked draft until a person publishes it, and who may propose one.
pagetype: explanation
weight: 50
draft: false
summary: >-
  Every change to MCP servers, roles and policy is a draft. Straza checks the draft against live state, and its documents go live together or not at all. A direct save is a draft of one item, published at once. Any other draft waits for a person to publish it, even when an AI agent or a token proposed it.
noun: draft
keywords: draft propose publish check widens access second person agent draft_submit straza-draft-config apps directory undo discard
---


A draft holds the documents of one change to [MCP servers]({{< relref "concepts/mcp-apps-and-the-gateway.md" >}}), [roles]({{< relref "concepts/roles-and-access.md" >}}) or [policy]({{< relref "concepts/policy-model.md" >}}). Straza checks each draft against live state and shows what it would change. A [person]({{< relref "concepts/identities.md" >}}) then publishes it. Its documents go live together or not at all, and the record of the publish names that person. A direct save, such as **Save and publish** in the console, is a draft of one item that Straza checks and publishes in the same request.

## What a draft goes through


Straza checks a new draft at once. A refused line blocks the publish and says what to fix, and the publisher has to confirm a line that widens access. The check also lists warnings, which do not block the publish, and what it could not check. For each role the draft touches, it shows what a holder gets now and after publishing.

The publisher ticks the lines that widen access, once for each kind. When publishing the old state again cannot undo a change, they type the name its line shows, or the number of lines when one kind has several.

Straza checks the draft again as it publishes. If any object changed since the last check, nothing is written and the draft must be checked again.


To take a published change back, you publish a new draft of the earlier state, which is checked like any other. Discarding a draft changes nothing live.

## Who may draft and who may publish


| Who | May draft | May publish |
|---|---|---|
| A person with rights over servers, roles or policy, or a server's admin | Changes to what those rights let them read | Yes, with rights to change every object in the draft |
| An admin API token with the drafts scope | Changes to what its read scopes let it read | Never a draft. With an area's write scope, its direct change of one object goes live at once |
| An AI agent that holds the Straza role `straza-draft-config` | Yes, through two built-in tools | Never |
| The apps directory | A draft for a file that differs from live, or a removal when a published file is deleted | Never |


A session that a coding tool checked in may not draft through the admin routes or publish, because the agent inside that tool holds the session.

A deployment can also require a second person. Then these people cannot publish a draft that widens access or removes a server:

- anyone who wrote a revision of it
- whoever minted a token that wrote one
- the sponsor of an agent that wrote one

To set these rules up, follow [Who may draft and publish]({{< relref "guides/changes/who-may-draft.md" >}}).

## How an agent proposes a change


An [agent]({{< relref "concepts/identities.md" >}}) proposes a change through the built-in straza MCP server. One tool submits a draft and another reads its check, and the gateway shows both only to a session that holds `straza-draft-config`. The agent sends the same documents a person would, with a note for the reviewer. In its answer, Straza names the draft and says that a person publishes it on the console under **Drafts**. Every admin route refuses an identity that is not a person, so an agent never reaches the publish route, whatever role it holds.

An agent that could publish could widen its own reach, so agents may not publish. The check of an agent's draft looks for a change that lets the agent reach more than its roles do, now or at any moment one of its assignments starts or ends. It also looks for a rule added or widened in a policy set that applies to the agent. Straza does not refuse the draft for either. It raises a line that widens access, which a person accepts when publishing. For example:


| | wiki, invented | postgres, adaptive-pg-mcp |
|---|---|---|
| The agent holds | wiki-eng, which covers the space eng | postgres-sales-eu, which covers the database sales_eu |
| Its draft adds | the space legal to wiki-eng | the database sales_us to postgres-sales-eu |
| The check answers | the draft lets the agent reach tools on spaces of wiki that its roles do not cover today | the same, on databases of postgres |


An agent cannot propose a Straza role, a command or container server, a Rego module, a rule that lets a requester approve their own calls, or a change to conversation recording. Without an active sponsor, an agent cannot propose anything, because its draft needs an accountable person.


When a draft widens the reach of the agent that wrote it, or loosens a policy set that applies to that agent, for example by turning the set off, the console shows the line that widens access under a warning that names the agent. To accept it, the publisher types the server's name for a wider reach, or the set's name. The record of the publish then names who accepted.

## The apps directory


The Straza server watches a directory for MCP server manifests, so you can keep them in git. A new or changed file becomes a draft unless it equals the live server. When you delete the file a server was published from, Straza drafts that server's removal. No file installs, changes or removes a server by itself, and Straza never writes to the directory.

If a file holds a secret, its draft is refused and keeps none of the file's bytes. Straza reads only server manifests there, so you propose a role and the objects it covers as a separate draft. To set it up, follow [The apps directory]({{< relref "guides/serve-mcp-apps/gitops-apps-directory.md" >}}).

## What your IGA sees


[Your IGA]({{< relref "evaluate/identity-and-your-iga.md" >}}) reads each role as a SCIM group and never sees a draft. A new role appears there once its draft is published. The IGA cannot create, rename or delete a role. Each group lists, read-only, what its role grants: the servers, the tools, the objects it covers and the live policy sets that name it. A publish that changes a role marks it as changed, so the IGA reads the group again at its next poll.

A role assignment is not a draft. When your IGA, or an admin on standalone, assigns a role, the assignment takes effect at once and never waits for a second person. An assignment that needs review belongs in your IGA's own approval, and on standalone in the admin's own process.

{{< details summary="What an expert needs here" >}}

| What is limited | Limit |
|---|---|
| One draft | 1,000 items, and 1 MiB of documents and note |
| Its note | 2,000 bytes |
| Open drafts of one proposer | 10, not counting the console's working draft, a policy set's saved draft and apps directory drafts |
| Drafts an agent submits | One every 10 seconds |

An agent's open draft expires 14 days after its latest revision. A draft from the console, an admin API token or the apps directory does not expire, as [Lifetimes and timeouts]({{< relref "reference/lifetimes-and-timeouts.md#changes-and-drafts" >}}) lists.


Straza measures a draft first, and refuses one over 1 MiB as `draft.size` without reading it. It then reads the YAML once. A draft that breaks one of these limits is refused as `draft.yaml`, with the first limit it breaks:

| The draft holds | The refusal and its fix |
|---|---|
| A key that one mapping repeats | `Line <n> repeats the key "<key>" that line <m> already set. Keep one of the two.` When both keys are on one line, the sentence reads `Line <n> repeats the key "<key>", which the same line already set.` |
| More than 100,000 values, counting each alias as the values it repeats | `The draft holds more than 100,000 values, counting the ones its aliases repeat. Split it into smaller drafts.` |
| More than 2 MiB of text in its keys, values and written tags, counting what aliases repeat | `The draft holds more than 2 MiB of text, counting what its aliases repeat. Split it into smaller drafts.` |
| Nesting deeper than 128 levels | `The draft nests deeper than 128 levels at line <n>. Flatten that part of the document.` |
| A mapping of more than 1,000 keys | `The mapping at line <n> holds more than 1,000 keys. Split it into smaller mappings.` |
| A `%TAG` directive | `The draft holds a %TAG directive, which a draft may not use. Write each tag out in full, or leave the directive out.` |

These limits also hold outside a draft. `PUT /v1/admin/policies`, `POST /v1/admin/policies/validate` and the draft set of a simulation answer 400 with the sentence and its fix. `POST /v1/admin/apps` answers 422. The first two routes refuse a policy set over 1 MiB with 413 and `The policy set is larger than 1 MiB, the most this route reads. Split it into smaller policy sets.` When a server marks more than 1,000 tools, `strazactl apps objects draft` is refused with the sentence on a mapping of more than 1,000 keys.


A document can be valid YAML and still not read as a policy set, a role or a server manifest. Straza refuses it with the first problem it finds, cut at 300 bytes, and a count of the rest, such as `line 8: field kkk not found in a rule (and 29,999 more).` For a policy set or a server manifest, the refusal adds the fix `Correct that in the document, then send the draft again.`

A line that widens access gathers every sentence of one kind for one object, lists the first 20 and ends with `And <n> more like these.` One sentence can also stand for several rules of one policy set, such as `These rules of dev-access allow calls on managed machines that this deployment denies by default.` The line then names the rules in its `rules` field, which the console shows as tags.

The secret scan names at most 20 places in one item and counts the rest in one `secret.more` line.


Straza does not connect to an address that only a draft names, so the check of a new remote server cannot list its tools at first. A person may ask Straza to contact it once, with no credential and no redirect, and the audit chain records who asked.


While a second person is required, Straza refuses every direct write that widens access or removes a server, whoever sends it, and says to save the change as a draft. Pausing a server does not go through a draft, so in an incident you never wait for a second person.


The agent reads its draft's check, so it can fix a refusal and submit a new revision. Straza leaves out the lines that would tell it who holds a role or how a request reaches a person. The reviewer sees an agent's note as the agent's own words, marked unverified.


Every create, check, publish, discard and expiry of a draft writes an audit record. The record of a draft from the apps directory names the file and its SHA-256 but no actor. Its publish record names the person who published it.
{{< /details >}}

{{< next "concepts/identities.md" >}}

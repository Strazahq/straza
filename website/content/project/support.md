---
title: Support
description: Where to ask for help and what to include when you do.
pagetype: reference
weight: 40
draft: false
keywords: support help issues contact
---


Support for Straza runs through three channels:

- Bugs and feature requests go to GitHub issues on strazahq/straza.
- Questions about running Straza, an engagement or a commercial license go to hello@straza.ai.
- A vulnerability goes to security@straza.ai or through GitHub private vulnerability reporting, never to a public issue. [Reporting a vulnerability]({{< relref "security/reporting.md" >}}) gives the response times.

## What to include


- For a server problem, send the output of `strazad version`, the profile you run and the exact error text or log line. Mask any password or token.
- A client problem needs the exact error text and the output of `straza doctor` on the affected machine. Doctor reports the background service, the enrollment, the server and the approver surface, and follows each warning with the command that fixes it.
- When the console misbehaves, name the browser and the page.

The repository file [SUPPORT.md](https://github.com/strazahq/straza/blob/main/SUPPORT.md) says the same. The [Reference]({{< relref "reference/_index.md" >}}) section lists every command and configuration key.

---
title: Contributing
description: How to propose a change and what a contribution needs before it lands.
pagetype: reference
weight: 30
draft: false
keywords: contributing pull request cla
---


A contribution to Straza is a pull request on GitHub that passes the checks in the repository. Open an issue first for anything beyond a small fix, so the design is agreed before the code exists. A typo or a one-line bug fix can go straight to a pull request.

Before your first pull request is merged, you accept the Contributor License Agreement once, by posting one sentence on the pull request. You keep the rights in your work and grant SynapTech s. r. o., which publishes Straza, a license to use it. A check records your acceptance and confirms it in a comment that mentions you. The check also refuses material that its author marks as excluded, in the words that section 1 of the agreement names. The steps are in [CONTRIBUTING.md](https://github.com/strazahq/straza/blob/main/CONTRIBUTING.md).

## What a change needs


Before a change lands, `make check` must pass. It needs golangci-lint, a C compiler, Node 22 or newer and npm. It runs:

- vet and lint
- the file-length, comment-run, generated-reference and plugin checks
- all tests twice, under the race detector and with cgo off like the release binaries
- the console build with its tests

Tests are table-driven. Policy, token and cryptographic code is written test-first.

The commit subject says what changed in at most 72 characters, and the why goes in the body. The pull request description says what changed and why.

A wire-format change ships in one change with its schema revision, its fixtures and its version bump. The previous version's fixtures must still pass. Give the line for the release notes in the description.

## Where the gates live


The Makefile defines every target. Before a push, `make security` runs the vulnerability and secret scanners, which need the network. CI runs lint, the file-length check and the test suite under the race detector on every pull request. [CONTRIBUTING.md](https://github.com/strazahq/straza/blob/main/CONTRIBUTING.md) has the full text, and the [Support]({{< relref "project/support.md" >}}) page says where a question goes.

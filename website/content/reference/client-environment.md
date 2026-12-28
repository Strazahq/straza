---
title: Client environment
description: Every STRAZA_ variable the straza client reads, what it changes, and who sets it.
pagetype: reference
weight: 20
draft: false
keywords: environment variables client straza
---


This page lists every `STRAZA_` variable the straza client reads, and the variables it uses for a sign-in, git and systemd. A variable here stands in for a flag, moves a file for a test or a packaging job, picks the background service a command reaches, or says whether a browser can open for a sign-in. None of them sets a hidden default. `straza install` also follows `CLAUDE_CONFIG_DIR` and `CODEX_HOME`, and `straza service` takes a proxy from `HTTPS_PROXY`.

A test in the client package fails when the client reads a `STRAZA_` name this page does not list.


| Variable | Read by | Default when unset | Who sets it |
|---|---|---|---|
| `STRAZA_HOME` | Every command, `straza service` included | The client's files go in `.straza` under the user's home directory, and every command reaches the system service | An operator or a test that keeps the files elsewhere, or that runs a `straza service` of its own on Linux or macOS |
| `STRAZA_SERVER` | `straza enroll` | None. Without `--server`, the background service enrolls at the server of a managed configuration, and refuses when there is none. | The operator's shell or a provisioning script |
| `STRAZA_HARNESS` | `straza hook`, `straza mcp`, `straza connect`, `straza disconnect` and `git-remote-straza` | `straza hook` and `git-remote-straza` detect the harness. The other three use `claude-code`. | The conformance runner, or a launcher for a harness that sets no marker |
| `STRAZA_GEMINI_CONFIG_DIR` | `straza install gemini`, its uninstall and `straza doctor` | `.gemini` under the user's home directory | An operator whose Gemini settings live elsewhere |
| `STRAZA_SYSTEM` | Every command that reads the managed layout | `/etc/straza` on Linux and macOS, and `C:\ProgramData\straza` on Windows | Tests of the managed layout |
| `STRAZA_MANAGED_BIN_DIR` | `straza install --managed` | `/usr/bin` on Linux, `/opt/straza/bin` on macOS and `C:\ProgramData\straza\bin` on Windows | Tests, or a packaging job with its own bin directory |
| `STRAZA_MANAGED_SETTINGS_DIR` | Every command that uses a harness's managed settings | Each harness's vendor path | Tests of the managed layout |
| `BROWSER` | `straza enroll` | The sign-in link opens with `xdg-open` on Linux, `open` on macOS and `rundll32 url.dll,FileProtocolHandler` on Windows | The person's desktop session, or a test that answers the sign-in itself |
| `DISPLAY` and `WAYLAND_DISPLAY` | `straza enroll` on Linux | Without either one and without `BROWSER`, enroll stops and names `--use-device-code` | The person's desktop session |
| `CLAUDE_CODE_SESSION_ID`, then `CODEX_THREAD_ID` | `git-remote-straza`, the git helper | `straza service` uses the session of a live window of the harness, or else one that belongs to no window | Claude Code sets the first in the processes it starts |

## State and server


`STRAZA_HOME` names the directory for the client's own files: the trace setting, the decision journal, the error log, the trace log and the marks of how far capture has read each transcript. None of them is a credential. When the variable is unset, the client uses `.straza` under the user's home directory.

The variable also picks the Straza background service a command talks to:

- When it is unset, every command reaches the system service.
- When it is set on Linux or macOS, with no system service and no managed install, every command reaches a service that runs as the user. You start that service with `straza service` under the same value. Its socket is `$STRAZA_HOME/service.sock`, and its state, with the key and the enrollment, is in `$STRAZA_HOME/service`. One OS user can therefore run one service for each identity.
- On a machine with a system service or a managed install, every command reaches the system service, whatever the variable says. Whoever starts a harness controls its environment, and must not point its hooks at a service of their own. `straza doctor` says on its service line that the variable is ignored, and the client's own files still follow it.
- Windows always uses the system service, because the service there runs only as the Windows service straza-service.

Give every shell, harness and hook the same value. One without it reaches another service, or none. When no service answers, `straza status` and every governed call print this sentence, here for a `STRAZA_HOME` of `/home/alice/.straza`, and `straza doctor` gives the same advice:

``Straza's background service for STRAZA_HOME /home/alice/.straza isn't running, so this command can't reach your Straza session. Start it with `straza service` in a shell that has the same STRAZA_HOME.``

With the variable unset or ignored, the sentence names the system service instead, and its end depends on the system:

| System | Address of the system service | End of the sentence |
|---|---|---|
| Linux | `/run/straza-service/service.sock` | ``On Linux, `systemctl status straza-service` shows why.`` |
| macOS | `/opt/straza/run/service.sock` | ``On macOS, `sudo launchctl print system/ai.straza.service` shows whether it runs, and /opt/straza/log/service.log shows why it stopped.`` |
| Windows | The named pipe `\\.\pipe\straza-service` | ``On Windows, `Get-Service straza-service` shows whether it runs, and the Application event log under straza-service shows why it stopped.`` |


`STRAZA_SERVER` stands in for the `--server` flag of `straza enroll`, and no other command reads it. The service enrolls at the first of these that names a server:

1. The managed configuration of the machine. Enroll prints a note when the flag or the variable names another server.
2. The `--server` flag.
3. `STRAZA_SERVER`.

When none of them does, the service refuses the enrollment.

The background service keeps the server it enrolled at, even after the shell that exported the variable is gone. When the variable names the server, enroll therefore says so once on stderr before the sign-in starts: `enrolling at https://straza.example.com (from $STRAZA_SERVER)`. The client announces no other variable.

{{< fails >}}
``Straza needs the address of your Straza server to enroll. Run `straza enroll --server <url>` with the address strazad serves on, such as https://straza.example.com.``
: Neither the flag, the variable nor a managed configuration names a server. Pass `--server` with your server's address.
{{< /fails >}}

## The browser sign-in


`straza enroll` signs a person in through a browser on the machine it runs on. On macOS and Windows it always takes the browser sign-in. On Linux it does so when `BROWSER`, `DISPLAY` or `WAYLAND_DISPLAY` is set, and otherwise stops with this sentence:

``This machine has no display, so Straza cannot open a browser here. Run `straza enroll --use-device-code` to sign in with a code on another device, if your Straza admin allows it.``

It never switches to the code by itself, so a script that wants the code passes `--use-device-code`.

`BROWSER` names one program. Enroll runs it with the sign-in link as its only argument and does not wait for it. Its value is not a list of programs separated by colons, and it takes no `%s`. Enroll prints the link either way, after `If no browser opened, open this link on this computer:`.

## Headless identity


The client reads no secret of an AI agent from the environment, and `STRAZA_CLIENT_ID` and `STRAZA_CLIENT_SECRET` change nothing. An agent at an external identity provider gets its client id and secret from a file that only `straza service` reads. The file is `agent-<uid>.json`, where `<uid>` is the agent's numeric user id, or on Windows the SID of the agent's account.

The service looks for the file in `$CREDENTIALS_DIRECTORY`, the directory that systemd's `LoadCredential` names. When that variable is unset, it looks in the `credentials` folder of its state directory. For the system service the state directory is `/var/lib/straza-service` on Linux, `/var/db/straza-service` on macOS and `C:\ProgramData\straza-service` on Windows.

The file holds one JSON object, `{"client_id": "...", "client_secret": "..."}`. If the file is missing or a field is empty, the service refuses the enrollment with a sentence that names the path it read.

An agent with a key of its own needs no secret, and that is the only headless enrollment the standalone profile offers. [Headless agents]({{< relref "guides/govern-an-agent/headless-agents.md" >}}) shows both ways.

## Which harness


`STRAZA_HARNESS` names the harness when no `--harness` flag was given. `straza hook` has to know the harness, because each one sends its payload in a dialect of its own. It takes the first of these that answers:

1. The `--harness` flag.
2. `STRAZA_HARNESS`.
3. The markers the harnesses set themselves: `CLAUDE_CODE` or `CLAUDECODE` for Claude Code, `CODEX_HARNESS` or `CODEX_SANDBOX` for Codex, and `GEMINI_CLI` or `GOOGLE_ANTIGRAVITY` for Gemini.
4. The shape of the payload.

`straza mcp`, `straza connect` and `straza disconnect` read the variable as the harness of a session they start, and fall back to `claude-code`. The conformance runner sets it for each case, so that a third-party hook under test knows the dialect of the payload it is about to read.

No variable names the window of a `straza mcp`. `straza service` finds the window by the harness process, which starts both the window's hooks and `straza mcp`.

## Gemini's settings directory


`STRAZA_GEMINI_CONFIG_DIR` names the user's settings directory, where `straza install gemini` writes its hooks. The trust records `straza doctor` reads there move with it.

Gemini does not follow this variable. It reads no directory variable, only its own file path variables and `HOME`. The name says Straza because a name like Gemini's own could aim the installer at files Gemini never opens.

## The managed layout


The managed layout is the binary, configuration and harness settings of a managed install, which only an administrator can change. Three variables move it, so that its installer and its doctor can be tested on any machine. A production install sets none of them.

- `STRAZA_SYSTEM` replaces the managed configuration root.
- `STRAZA_MANAGED_BIN_DIR` replaces the directory of the system binary that the managed hooks run. The `straza` package installs that binary on Linux, the Straza package for macOS on a Mac and the Straza MSI on Windows. The managed install refuses to run without it and never copies itself there.
- `STRAZA_MANAGED_SETTINGS_DIR` moves each harness's managed settings file, its retired legacy path and its managed MCP registration under one directory, one subdirectory per harness.

While `STRAZA_SYSTEM` is set, the client treats the layout as tamper-protected without checking who owns it. For Claude Code, Codex CLI and Gemini CLI that cannot pass a tampered file past the server's hash check, because the variable moves only what Straza measures and never what the harness loads.

For an agent without hooks the server checks no hash until you register one. Such an agent is rated `managed` even when a person started the service with this variable set to a folder of their own.

On Windows the client asks Windows where the ProgramData folder is, so the `ProgramData` variable of a shell moves neither the managed root nor its `bin` folder. Codex's own managed file does follow that variable, because Codex defines its path that way.

## Git


`git-remote-straza` is the git helper, the straza binary started under that name. It tells `straza service` which harness window git runs in.

- The window comes from `CLAUDE_CODE_SESSION_ID`, then from `CODEX_THREAD_ID`. Claude Code sets the first in the processes it starts, to the session id its hooks report. Without either variable, the service uses the session of a live window of the harness, or a session of the helper's own when no window is live.
- The harness comes from `STRAZA_HARNESS`, then from the markers in [Which harness](#which-harness). When none is set, it is `codex` if `CODEX_THREAD_ID` named the window, and `claude-code` otherwise.

The window id is the agent's own claim, so it can name another window of the same OS user and never another user's.

The helper prints the `session revoked` sentence when no window is live and a session of that harness was revoked after every other one had started. It does so until a new session starts. The sentence says to open a new window of the harness, and for Claude Code also to run `straza connect`.

On Windows the helper is `git-remote-straza.exe`, a second copy of `straza.exe` that the Straza MSI installs in `C:\ProgramData\straza\bin`. The MSI appends that folder to the machine `PATH`, where git finds the helper, and the uninstall takes the entry out again. A process started before the install keeps its old `PATH`, so people sign out and in once after the install.

On macOS the helper is `/usr/local/bin/git-remote-straza`, a link to `/opt/straza/bin/straza` that the Straza package for macOS installs, and git finds it through the `PATH`.

The client also sets three of git's own variables, and reads none of them. With them, git in agent processes includes the host file that `straza service` writes:

| Variable | Value |
|---|---|
| `GIT_CONFIG_COUNT` | `1` |
| `GIT_CONFIG_KEY_0` | `include.path` |
| `GIT_CONFIG_VALUE_0` | The path of the host file |

They go into the `env` table of the Claude Code settings Straza manages. On Linux and macOS the user install and the managed install both write them, and on Windows only the managed install does. Inside agent processes they replace a variable of the same name from the person's environment.

The host file is `/run/straza-service/git/hosts.conf` on Linux, `/opt/straza/run/git/hosts.conf` on macOS and `C:\ProgramData\straza-service\git\hosts.conf` on Windows. If Windows runs from another drive, the path is the same on that drive. Every local user may read the file, and only the service's own OS account may change it. On Windows, SYSTEM and Administrators may change it too. [Git through Straza]({{< relref "guides/serve-mcp-apps/git-through-straza.md#how-git-reaches-straza" >}}) explains the file.

## Variables systemd sets for the service


`straza service` reads three variables that systemd sets for a service it starts.

- `LISTEN_PID` and `LISTEN_FDS` hand the service a socket that systemd already listens on. The service serves that socket instead of opening its own. It serves exactly one, and refuses to start when systemd passes more.
- `CREDENTIALS_DIRECTORY` names the directory of the files systemd passes to the service, where it looks for an AI agent's client secret.

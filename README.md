<p align="center">
  <img src="media/logo.svg" width="270" alt="Clauzette">
</p>

<p align="center">
  <a href="https://github.com/abezemskij/clauzette/actions/workflows/ci.yml"><img src="https://github.com/abezemskij/clauzette/actions/workflows/ci.yml/badge.svg" alt="CI"></a>
  <img src="https://img.shields.io/github/go-mod/go-version/abezemskij/clauzette" alt="Go version">
  <img src="https://img.shields.io/badge/dependencies-none-brightgreen" alt="No dependencies">
  <a href="LICENSE"><img src="https://img.shields.io/github/license/abezemskij/clauzette" alt="MIT licence"></a>
</p>

# Clauzette

A self-hosted AI coding agent for local models. Clauzette reads and edits files, runs commands, searches the web and reads git history in a workspace you choose, and asks before it changes anything. It runs on Ollama on your own GPU, works from a terminal or a browser, and is built to live as a pod in Kubernetes.

Written in Go with the standard library only: no third-party dependencies, one static binary. Linux and Windows.

## Features

- **An agent you stay in control of.** Reads run on their own; every write, edit and command shows a diff or the command line and waits for approval. Plan mode collects changes for review before anything runs, safe mode backs files up before moves and deletes, and rogue mode works unattended within a step budget and a time limit.
- **Terminal and web.** `clauzette serve` keeps a session running in the background; `clauzette attach` connects any number of terminals, and a built-in web page (token-protected, strict CSP, no external assets) offers the same with approval cards, a file browser with diffs, uploads and downloads, and live context usage.
- **Made for local models.** Model profiles and switching mid-session, `/adapt` to find the largest context that keeps a model fully on the GPU, a GPU temperature guard, stable prompts for Ollama's prompt cache, and phased timeouts for slow model loads. Cloud models (OpenRouter, OpenAI-compatible servers such as vLLM) are opt-in and ask before the first request leaves the cluster.
- **Second opinions.** The agent can ask other models for advice: a chat model for broad questions and a decision model (such as Kev) for yes/no, choice and score questions, on another GPU if you have one. Independent mode keeps the agent's own view out of the question; critique mode has its draft reviewed.
- **Tools.** File tools confined to the workspace through `os.Root`, atomic multi-file patches, read-only git, web search through SearXNG, URL fetch with a per-host allowlist and SSRF guard, images for vision models, and a todo list the agent keeps on longer tasks, plus the tools of any MCP servers you add (each call approved unless you mark the tool read-only).
- **Long sessions.** Automatic compaction, sessions saved after every step and resumable after a restart, a complete transcript that is never shortened, and an audit log of every tool call.

## Architecture

```
 terminal (attach)   browser (web page)
          │  HTTP + server-sent events, bearer token
          ▼
 ┌──────────────── clauzette serve ─────────────────┐
 │ control  commands, approvals, queue, consent     │
 │ agent    agent loop, compaction, modes, prompts  │
 │ tools    files, exec, patch, git, web, opinion   │
 │ llm      Ollama · OpenAI-compatible clients      │
 └──────┬───────────────────────────────────┬───────┘
        ▼                                   ▼
  Ollama: main model (GPU 1)      Ollama: advisors (GPU 2)
```

The core has no terminal code: every front end drives the same controller through a small interface, and the agent reports everything as events. See [DETAILS.md](DETAILS.md#architecture).

## Quick start

**Install** (Go 1.25+):

```sh
go install github.com/abezemskij/clauzette/cmd/clauzette@latest
```

**Locally** (Ollama on this machine): create `clauzette.local.json` as shown in [Running locally](DETAILS.md#running-locally), then from a clone of the repo:

```sh
make build && mkdir -p scratch
./bin/clauzette -config clauzette.local.json            # workspace ./scratch
./bin/clauzette -config clauzette.local.json -resume    # continue the last session
```

Locally, commands run as your own user with your credentials in reach; read the notes in [Running locally](DETAILS.md#running-locally) first.

**On Windows:** download `clauzette-windows-amd64.exe` from the [latest release](https://github.com/abezemskij/clauzette/releases/latest), point it at your Ollama and run it from the folder that holds your `workspace` folder. Commands run in Git Bash when [Git for Windows](https://git-scm.com/download/win) is installed, else in PowerShell. See [Running on Windows](DETAILS.md#running-on-windows).

```bat
set CLAUZETTE_OLLAMA_URL=http://127.0.0.1:11434
clauzette-windows-amd64.exe
```

**In Kubernetes** (manifests in `deploy/`; set the image name first, and see [Running in Kubernetes](DETAILS.md#running-in-kubernetes) for the volumes you provide):

```sh
kubectl apply -f deploy/
kubectl -n ai exec -it deploy/clauzette -- clauzette            # new session
kubectl -n ai exec -it deploy/clauzette -- clauzette -resume    # continue the last one
```

**As a server:** run `clauzette serve` in the pod and connect with `clauzette attach` or a browser. See [Server mode](DETAILS.md#server-mode-serve-and-attach).

## Everyday commands

| Command | Effect |
|---|---|
| `!c` / `!q` | Cancel the current work / save and exit (work at any time) |
| `!think`, `!safe`, `!plan` `[on\|off]` | Thinking, safe mode, plan mode |
| `/context`, `/compact [percent]` | Context usage; compact now |
| `/undo`, `/retry` | Drop the last exchange (and resend it) |
| `/image <path> [question]` | Send an image with a question (needs a model with vision) |
| `/sessions`, `/new`, `/load <id>` | Manage sessions |
| `/model [name]`, `/adapt [name]` | List and switch models; fit a model's context to the GPU |
| `/advisor [name [model\|on\|off]]`, `/advisor mode …` | Second-opinion models and how they are asked |
| `/plan approve [n\|all] [comment]` | Run planned actions, with a note for the model |
| `/rogue [on [steps]\|off]` | Unattended mode |
| `/help` | Everything else |

## Documentation

[DETAILS.md](DETAILS.md) covers the architecture, building and deploying, running locally, every command and mode, how compaction and the other internals work, configuration and the security model. `config.example.json` lists every setting, and `clauzette -print-config` shows the effective configuration.

## Security

In the pod, the agent can do only what the pod allows: non-root, read-only root filesystem, no capabilities and no Kubernetes token. File tools are confined to the workspace, API keys and the server token are kept out of the commands it runs, and every tool call is written to an audit log. The shell itself is not sandboxed beyond the pod, so instructions hidden in files or web pages are the main risk: keep approvals on for commands unless the agent runs isolated. Outbound network access is limited only at the application layer unless your CNI enforces the shipped NetworkPolicy. Details are in the [Security model](DETAILS.md#security-model); to report a problem, see [SECURITY.md](SECURITY.md).

## Licence

[MIT](LICENSE)

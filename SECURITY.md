# Security

Clauzette runs commands and edits files on behalf of a model, so its safety rests on a few boundaries: approvals, the workspace confinement of the file tools, the pod's limits, and keeping secrets out of what the model sees. The [security model](DETAILS.md#security-model) describes them and what they do not cover. On Windows there is no pod and one protection is missing: commands could read API keys from clauzette's memory (see [Running on Windows](DETAILS.md#running-on-windows)).

## Reporting a problem

If you find a way around one of these boundaries (a file tool reaching outside the workspace, an approval that can be skipped, a secret that reaches the model, the server token leaking, or the web page running injected content), please report it privately through GitHub's [private vulnerability reporting](https://github.com/abezemskij/clauzette/security/advisories/new) rather than in a public issue. Include the version (`clauzette -version`), what you did and what happened.

Prompt injection in general, a model following instructions it finds in a file or web page, is a known limit of every agent and is mitigated by approvals rather than prevented; reports of a concrete way it defeats an approval or the confinement are welcome.

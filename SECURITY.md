# Security policy

[docs/SECURITY-MODEL.md](docs/SECURITY-MODEL.md) says what printherd protects and what it does not. Please read it before you report something. In short: it is made for a local network that you trust, it uses plain HTTP, and it must never be reachable from the internet.

## Reporting a problem

**Do not open a public issue.** Report it privately on GitHub: open the [Security tab](https://github.com/fimarkaj/printherd/security/advisories/new) and choose "Report a vulnerability".

If you have no GitHub account, or the link does not work, write to <fimarkaj@gmail.com>.

Please include:

- the version (`printherd -version`),
- what someone could do with the problem, and what access they need first,
- the steps to repeat it. The simulator (`-sim`) is enough for most problems, so no printer needs to be put at risk.

Remove API keys, setup codes and passwords from logs, and never send your `config.json`.

This is a small project without a fixed response time. You will be named in the changelog if you want to be.

## Supported versions

Only the newest release gets security fixes. printherd is a beta: update to the newest version before you report a problem.

## In scope

- Getting past the login, or doing something as a guest that only an admin may do.
- Doing anything without a login or an API key, apart from what the security model lists.
- Another web site that can press buttons on the dashboard.
- Starting a print from the dashboard without the bed-clear question.
- A file name, a printer or a linked Pi that can run script in the browser, or make the program read or write outside its own folders.
- An upload or request that crashes the program. A crash ends every running print.
- The API key, a password hash or the setup code showing up where it should not.

## Not in scope

- Anything listed under "What it does not protect against" in the [security model](docs/SECURITY-MODEL.md#what-it-does-not-protect-against), such as reading unencrypted traffic on the same network.
- An installation that was made reachable from the internet.
- Problems in the printer's own firmware. Report those to Prusa Research.

A printer that heats or moves when it should not is a bug, not a security problem. Switch it off first, then open a [bug report](https://github.com/fimarkaj/printherd/issues/new?template=bug_report.yml).

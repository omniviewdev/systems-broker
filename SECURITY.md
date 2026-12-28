# Security policy

## Report a vulnerability

Use GitHub's [private vulnerability reporting](https://github.com/omniviewdev/systems-broker/security/advisories/new) for this repository. Do not open a public issue, and do not post secrets or exploit details in public.

Describe the affected version or commit, the platform, the steps that show the problem, and what an attacker gains.

## Supported versions

Only the newest release receives security fixes. The first public release is `v0.2.0`.

## Release signatures

Each release signs `manifest.json` and `SHA256SUMS` with an Ed25519 key. Its public part is [`pkg/bootstrap/release.pub.pem`](pkg/bootstrap/release.pub.pem), which `bootstrap.ReleasePublicKeys()` embeds. The current key id, the SHA-256 of the key's DER encoding, is:

```text
6ce5a0b8cce345f8fd8a09cba963228ab1f73b1833a457f2dfda0fbcf2439cfa
```

Compare it with `openssl pkey -pubin -in release.pub.pem -outform DER | sha256sum`. A change of the key, and what happens if it leaks, are described in [releasing](docs/releasing.md#change-of-the-key). A leaked key is announced through a security advisory that names its key id.

## What to expect

Replies come through the advisory. There is no promise of a response time, no security contact beyond the advisory, and no bug bounty. No external security audit has taken place. The [security model](docs/security.md) describes the trust boundaries and their known gaps.

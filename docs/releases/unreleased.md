# Unreleased

- `bootstrap.CacheOptions`, `ExecOptions.Cache` and `Options.Cache` (the opt-in remote cache with slots by modulo) are removed. Nothing in this repository or in systems-console used them. `ssh.broker.keep_broker` and `bootstrap.KeepOptions` replace them.
- An upload ends by progress (no byte arrives on the node for 30 s) or after 15 minutes, not after `BootstrapTimeout`. The upload is gzip when the node has it.

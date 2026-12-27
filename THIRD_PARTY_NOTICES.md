# Third-party notices

Project-authored Go code is MIT licensed; see [LICENSE](LICENSE). Dependencies retain their own licenses and copyright notices. This file does not relicense third-party code or declare compatibility between licenses.

The release's `systems-broker_VERSION_licenses.tar.gz` contains full license texts, retained notices, and pinned dependency sources. Relative `modules/` and `go/` links below resolve after extracting that bundle. `inventory.json` records the selected module versions and Go module checksums. The table describes module-level licenses; per-file notices and exceptions remain in the bundled sources.

| Component / canonical source | Pinned version | License / bundled text |
| --- | --- | --- |
| [Go runtime and standard library](https://go.googlesource.com/go/+/refs/tags/go1.27.4/) | go1.27.4 | [BSD-3-Clause](go/LICENSE); additional notices under `go/` |
| [cilium/ebpf](https://github.com/cilium/ebpf/tree/v0.22.0) | v0.22.0 | [MIT](modules/github.com/cilium/ebpf@v0.22.0/LICENSE); nested licenses retained |
| [ebitengine/purego](https://github.com/ebitengine/purego/tree/v0.11.3) | v0.11.3 | [Apache-2.0](modules/github.com/ebitengine/purego@v0.11.3/LICENSE); Go-derived BSD-3-Clause files retain their headers and [Go license](go/LICENSE) |
| [godbus/dbus](https://github.com/godbus/dbus/tree/v5.2.4) | v5.2.4 | [BSD-2-Clause](modules/github.com/godbus/dbus/v5@v5.2.4/LICENSE) |
| [shirou/gopsutil](https://github.com/shirou/gopsutil/tree/v4.26.10) | v4.26.10 | [BSD-3-Clause](modules/github.com/shirou/gopsutil/v4@v4.26.10/LICENSE) |
| [golang/x/crypto](https://github.com/golang/crypto/tree/v0.59.0) | v0.59.0 | [BSD-3-Clause](modules/golang.org/x/crypto@v0.59.0/LICENSE) and retained PATENTS |
| [golang/x/sys](https://github.com/golang/sys/tree/v0.50.0) | v0.50.0 | [BSD-3-Clause](modules/golang.org/x/sys@v0.50.0/LICENSE) and retained PATENTS |
| [protobuf-go](https://github.com/protocolbuffers/protobuf-go/tree/v1.36.12) | v1.36.12 | [BSD-3-Clause](modules/google.golang.org/protobuf@v1.36.12/LICENSE) and retained PATENTS |
| [yaml/go-yaml](https://github.com/yaml/go-yaml/tree/v3.0.6) | v3.0.6 | [MIT and Apache-2.0](modules/go.yaml.in/yaml/v3@v3.0.6/LICENSE) with retained [NOTICE](modules/go.yaml.in/yaml/v3@v3.0.6/NOTICE); linked by brokerctl and policy clients, not the broker |
| [go-ole/go-ole](https://github.com/go-ole/go-ole/tree/v1.2.6) | v1.2.6 | [MIT](modules/github.com/go-ole/go-ole@v1.2.6/LICENSE) |
| [lufia/plan9stats](https://github.com/lufia/plan9stats/tree/39d0f177ccd0) | v0.0.0-20211012122336-39d0f177ccd0 | [BSD-3-Clause](modules/github.com/lufia/plan9stats@v0.0.0-20211012122336-39d0f177ccd0/LICENSE) |
| [power-devops/perfstat](https://github.com/power-devops/perfstat/tree/88456608a4f6) | v0.0.0-20260805114148-88456608a4f6 | [MIT](modules/github.com/power-devops/perfstat@v0.0.0-20260805114148-88456608a4f6/LICENSE) |
| [tklauser/go-sysconf](https://github.com/tklauser/go-sysconf/tree/v0.4.0) | v0.4.0 | [BSD-3-Clause](modules/github.com/tklauser/go-sysconf@v0.4.0/LICENSE) |
| [tklauser/numcpus](https://github.com/tklauser/numcpus/tree/v0.12.0) | v0.12.0 | [Apache-2.0](modules/github.com/tklauser/numcpus@v0.12.0/LICENSE) |
| [yusufpapurcu/wmi](https://github.com/yusufpapurcu/wmi/tree/v1.2.4) | v1.2.4 | [MIT](modules/github.com/yusufpapurcu/wmi@v1.2.4/LICENSE) |
| Project-authored [BPF source](ebpf/lifecycle.bpf.c) | Release source revision | MIT OR GPL-2.0-only; release distribution uses [MIT](LICENSE) alternative |
| [BPF helper declarations](ebpf/minimal.h), conventional [libbpf idioms](https://github.com/libbpf/libbpf/blob/master/src/bpf_helpers.h) | Project header; attribution in [NOTICE](ebpf/NOTICE) | Original additions: MIT OR GPL-2.0-only; retained libbpf attribution: [BSD-2-Clause](ebpf/NOTICE) |

The bundle conservatively includes every direct and indirect requirement in `go.mod`, including Plan 9/AIX dependencies not linked into these six release targets. It is not a claim that every bundled dependency file ships in every binary.

The optional Linux BPF object uses the kernel license string `Dual MIT/GPL`. That kernel tag does not replace the source license expressions. Preserve the MIT text and the complete libbpf BSD-2-Clause notice, conditions, and disclaimer in [ebpf/NOTICE](ebpf/NOTICE), including when distributing binaries containing the object. BPF sources and generation instructions accompany the bundle. See [release guidance](docs/releasing.md).

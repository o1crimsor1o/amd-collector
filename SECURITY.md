# amd-collector 0.3.0: security review

A line-by-line security review of the exporter, its systemd unit and its packaging.
Line numbers refer to the files as of 0.3.0 and have moved since; file names and findings
are kept current. `REVIEW.md` is the general code
walkthrough; this document covers only what matters for security.

**Reporting a vulnerability:** use *Security → Report a vulnerability* (private advisory)
on <https://github.com/o1crimsor1o/amd-collector>, not a public issue.

---

## 1. Threat model

**What the exporter is.** A long-running HTTP server that reads kernel interfaces
(sysfs, hwmon, procfs, one read-only ioctl) and serves the result as text. It writes
nothing to the system, runs no programs and has no configuration beyond flags.

**Assets**
- *Integrity and availability of monitoring.* Alerts such as thermal throttling or
  `vram_lost_total` must keep working.
- *Host information.* Process names and PIDs of GPU users, hardware identifiers
  (unique ID, optionally the serial number), firmware versions.
- *The host itself.* The exporter must not be a stepping stone to more privilege.

**Actors and trust**

| Actor | Trust | Can influence |
|---|---|---|
| Kernel (amdgpu, KFD, procfs) | Trusted. A hostile kernel already owns the host. | All data read |
| Local unprivileged user | **Untrusted** | Their process names (`comm`, 15 bytes of arbitrary bytes), how many GPU/KFD processes exist, their fd targets |
| Network client of `:9852` | **Untrusted** | HTTP requests: method, path, headers, timing, concurrency |
| Root / the admin | Trusted | Flags, unit, arguments file |
| Build and distribution chain | Partially trusted | Source tarball, Go toolchain, packages |

**Out of scope:** authentication and authorisation of scrapers (by design the same as every
Prometheus exporter; see §2, S5), and physical or firmware attacks on the GPU.

---

## 2. Findings

Severity reflects a homelab or single-tenant host, with the endpoint reachable from a LAN.

| ID | Severity | Finding | Status |
|---|---|---|---|
| S1 | **High** | A local user names a process with invalid UTF-8 (`\xff`). It becomes a `comm` label, Prometheus rejects the *entire* scrape, and every GPU alert goes blind. | **Fixed** expo.go L85–87, test `TestHostileLabelValues`, fuzzer `FuzzLabelValue` |
| S2 | Medium | A panic during collection left the scrape mutex locked. `net/http` recovers the panic, but every later scrape hung forever. | **Fixed** handler.go L132–137, test `TestPanicReleasesLock` |
| S3 | Medium | Unbounded queued scrapes: N concurrent requests meant N goroutines waiting on the lock, a remote memory/goroutine DoS. No `ReadTimeout` or header size limit. | **Fixed** main.go L35, L107–110, handler.go L98–120, tests `TestConcurrencyLimit`, `TestResultReuse` |
| S4 | Medium | Unbounded per-process series: a local user can spawn thousands of DRM/KFD clients and blow up the Prometheus TSDB (cardinality DoS). | **Fixed** `--collector.process-limit` (default 100), collector.go L434–435, L633–634, L663–670, test `TestProcessLimitAndSerial` |
| S5 | Low | Unauthenticated endpoint discloses process names/PIDs and hardware identifiers, with the serial number exported unconditionally. | **Mitigated:** serial opt-in (collector.go L201–204), docs, `IPAddressAllow=` example, TLS. Residual risk accepted. |
| S6 | Low | No transport encryption available. | **Fixed:** `--web.tls-*`, TLS ≥ 1.2 (main.go L33–34, L112, L123) |
| S7 | Low | `parseSize` wrapped on overflow (`n << 30`), turning a huge value into a small wrong one. Found by the fuzz seed. Kernel output can't trigger it. | **Fixed** fdinfo.go L226, test |
| S8 | Low | The unit allowed `AF_UNIX` sockets and the whole of `/proc`, neither of which is needed. Forbidden syscalls killed the process (restart loop) instead of failing. | **Fixed** unit L47, L61, L67 |
| S9 | Info | Docs bug: the TLS example used `${CREDENTIALS_DIRECTORY}` inside `AMD_COLLECTOR_ARGS`, which systemd doesn't expand a second time. | **Fixed** unit L33–36, env file |
| S10 | Info | Render-node access (`DeviceAllow=char-drm rw`, group `render`) lets a *compromised* exporter submit GPU work, the same as any unprivileged desktop user on Arch, where render nodes are 0666. | **Accepted.** Turn it off with `--collector.ioctl=false` and, in a `systemctl edit` drop-in, empty `SupplementaryGroups=` and `DeviceAllow=` lines, which clear the packaged values (the KFD metrics may disappear too, because the driver checks access to the render node). Keep `DevicePolicy=closed`: without it every device is allowed. |
| S14 | Medium | Flag parsing stops at the first non-flag word, so `--collector.fdinfo false --web.listen-address=127.0.0.1:9852` silently ignored the address and listened on all interfaces. | **Fixed** main.go L52–56, test `TestStrayArgumentRejected` |
| S15 | Medium | The fix for S3 let a few looping clients hold every slot, so Prometheus got 503 for nearly every scrape. | **Fixed:** requests share a collection and reuse it for 1 s, and slots are released before the response is written (handler.go). More than `--web.max-requests` simultaneous clients can still cause some 503s, so restrict who can connect (§3). |
| S16 | Medium | `make install` overwrote the arguments file, undoing a restricted listen address. | **Fixed** Makefile L75–79 |
| S17 | Medium | The docs recommended `IPAddressAllow=` without `IPAddressDeny=any`, which restricts nothing, and edits to the packaged unit, which upgrades overwrite. | **Fixed** README, man page, arguments file, unit L22–23, L27–28 |
| S18 | Low | The images that build the released `.rpm` and Arch packages were mutable tags. | **Fixed** packages.yml: pinned by digest |
| S19 | Low | `fuzz` and `production-source` were skipped on pushes to `develop`. A skipped job counts as a passing check on the commit and might have satisfied the PR into `main`. | **Fixed** moved to production.yml, which runs only for PRs into `main` |
| S20 | Low | CPU package energy (RAPL) is a side channel (PLATYPUS, CVE-2020-12912), and the endpoint would pass it to anyone who can connect. | **Mitigated:** opt-in (`--collector.cpu-power`), needs an explicit grant on `energy_uj`, and results are reused for 1 s, so it can't be sampled faster. Residual risk accepted. |
| S11 | Info | The `.deb` scriptlets enable and start the service at install time, listening on all interfaces. (The `.rpm` follows the distro's systemd presets; Fedora's default is disabled.) | **Accepted** (exporter convention). Change the arguments file before or right after install. |
| S12 | Info | `PKGBUILD` has `sha256sums=('SKIP')`. | **Open:** run `updpkgsums` after tagging, before publishing to the AUR (CONTRIBUTING.md). |
| S13 | Info | Releases were unsigned; only `SHA256SUMS` was provided. | **Mitigated:** the Release workflow publishes a Sigstore-signed build-provenance attestation for every artifact (`gh attestation verify`). Signing tags (`git tag -s`) is still recommended. |

No finding allows code execution, privilege escalation, or reading or writing data outside
what the exporter is meant to read.

---

## 3. Deployment recommendations

1. **Restrict who can connect.** Do one of:
   - `--web.listen-address=127.0.0.1:9852` (Prometheus on the same host) or a tailnet address;
   - add **both** `IPAddressDeny=any` and `IPAddressAllow=…` with `systemctl edit amd-collector`
     (see unit L27–30; `IPAddressAllow=` alone restricts nothing), which systemd enforces
     with eBPF independent of the host firewall;
   - a host firewall rule.
2. **TLS** if scrapes cross an untrusted network: add `LoadCredential=` (unit L37–38) with `systemctl edit`
   and set the two `--web.tls-*` flags to `/run/credentials/amd-collector.service/…`.
   For authentication, put a reverse proxy (Caddy, nginx) in front.
3. Set a **`sample_limit`** on the Prometheus job as a second guard against cardinality.
4. Leave `--collector.serial-number` and `--collector.fdinfo` off unless you need them.
   fdinfo additionally needs `CAP_SYS_PTRACE`, which lets the exporter inspect every
   process. Enable it knowingly.
5. Leave `--collector.cpu-power` off unless you need it, and grant access through a dedicated
   group as the README shows. Don't use `CAP_DAC_READ_SEARCH`: it lets the exporter read
   every file it can see, not just the energy counter.
6. Keep the packaged unit and put changes in a `systemctl edit` drop-in: upgrades replace
   the unit itself. Check it with `systemd-analyze security amd-collector`,
   which should report about 1.6 "OK", or 2.0 with `CAP_SYS_PTRACE` added.

---

## 4. Line-by-line review

### 4.1 `cmd/amd-collector/main.go`: the network-facing surface

| Lines | Security relevance |
|---|---|
| 31 | Default `:9852` listens on all interfaces (S5, S11). This is deliberate exporter convention, flagged in docs, the man page and the arguments file. |
| 33–34, 67–72 | TLS cert and key must be given together. A half-configured TLS that silently falls back to plaintext is refused at startup (exit 2). |
| 35, 73–75 | `--web.max-requests` must be ≥ 1, otherwise every request would be refused. |
| 46, 76–78 | A negative process limit is rejected. 0 explicitly means unlimited. |
| 70–72, 151–165 | The metrics path is validated, so a malformed one is a usage error rather than a `ServeMux` panic. |
| 47 | Serial number off by default (S5). |
| 51–56 | Stdlib `flag`: no config-file parsing and no environment-variable injection surface. Arguments come from the root-owned unit and arguments file only. Leftover words are refused, because the flags after them would be ignored (**S14**). |
| 105 | Every response goes through `securityHeaders`. |
| 106 | `ReadHeaderTimeout` 5 s: Slowloris on headers. |
| 107 | `ReadTimeout` 10 s: slow-body attacks. GET has no body, but the limit holds regardless. |
| 108 | `WriteTimeout` 30 s: a client that stops reading can't hold a connection forever. |
| 109 | `IdleTimeout` 60 s: idle keep-alives are reaped. |
| 110 | `MaxHeaderBytes` 16 KiB instead of Go's 1 MiB default, which shrinks per-connection memory under a header flood. |
| 111 | Go's internal server errors (TLS handshake failures, bad requests) go to slog at *debug*, so an Internet scanner can't flood the journal. |
| 112 | `MinVersion: TLS12`. Go's defaults pick only modern AEAD cipher suites, and TLS 1.3 is preferred. |
| 123 | `ListenAndServeTLS` reads the key once at start. With `LoadCredential=` the key file is never world-readable. |
| 146–149 | Usage errors exit 2 before any socket is opened. |
| 169–177 | `nosniff` stops browsers from treating the text body (which contains attacker-chosen `comm` strings) as HTML. `X-Frame-Options: DENY` and `Content-Security-Policy: default-src 'none'` block framing and any script, style or subresource on the landing page. Together they stop someone who can name a process from mounting stored XSS against an admin who opens `/metrics` in a browser. |
| 180–190 | Header parsing is bounded by `MaxHeaderBytes`, with linear splitting and no regexes. |
| 193–195 | The landing page is built once at startup from the admin-supplied path, HTML-escaped. No request data reaches it. |
| 197–200 | Only exactly `/` serves the page. Everything else is 404, so there is no path-based content and no file serving. |

#### `cmd/amd-collector/handler.go`: the metrics endpoint

| Lines | Security relevance |
|---|---|
| 52–56 | Only GET and HEAD. Anything else gets 405 with `Allow`, which shrinks the attack surface and keeps CSRF-style POSTs from triggering work. |
| 58–62 | No free slot: 503 at once, and the goroutine doesn't wait. |
| 66–72 | Waiting also watches `r.Context()`: a client that disconnects stops waiting and gives its slot back. |
| 74–77 | A failed or panicked collection gives waiters a 500, never an empty 200. |
| 79–92 | **S15.** The response is written after the slot is released, so a slow reader can't block others. gzip is applied only on request; the response contains no secrets, so compression-oracle attacks (BREACH) don't apply. Write errors are logged at debug only. |
| 98–120 | **S3 and S15 fix.** One collection runs at a time. Requests join it, or reuse its result for `resultTTL` (1 s), so request rate doesn't drive hardware reads. At most `maxReqs` wait. |
| 132–137 | **S2 fix.** The deferred cleanup wakes waiters and releases the slot even if collection panics. |

### 4.2 `internal/expo/expo.go`: output encoding (where S1 lived)

| Lines | Security relevance |
|---|---|
| 50–53 | An odd label count panics. That is a programming error only, since label *names* always come from code. A panic here is contained by S2's fix. |
| 60–63 | Duplicate series are dropped rather than emitted. A duplicate would make Prometheus reject the scrape, so this closes a second whole-scrape-failure path. |
| 69 | Label values escape `\`, `"` and newline, exactly the set the text format defines. With these escaped, a value can't close its quotes or start a new line, so no injected samples or `# TYPE` lines (verified by `TestHostileLabelValues` and the fuzzer). |
| 70 | HELP strings are constants, escaped anyway. |
| 83 | Label *names* are written unescaped, which is safe because they are compile-time constants, never data. |
| 85–87 | **S1 fix.** `strings.ToValidUTF8` replaces invalid byte sequences with U+FFFD *before* escaping, so the output is always valid UTF-8 and Prometheus can't reject the scrape for it. |
| 95–116 | Output goes through `bufio` with a single sticky-error check, so a short write can't produce a half-escaped line that is then continued. |
| 119–129 | NaN and ±Inf are spelled per spec. `FormatFloat` can't emit anything else. |

### 4.3 `internal/collector/collector.go`

| Lines | Security relevance |
|---|---|
| 51 | `warned` grows by at most one entry per render node path, so it is bounded by the number of GPUs and isn't a memory leak. |
| 58–67 | `OpenDevice` is only replaceable from Go code (tests), not from flags. |
| 111–116 | `emit` copies into a fresh slice, so there is no aliasing between samples (a correctness issue that would otherwise make labels leak between series). |
| 119–125 | Unexpected read errors are logged at debug with the path and error, never file contents. |
| 161–167 | Suspended GPUs aren't touched. This is a power and availability property rather than a security one: an attacker can't make the scraper keep a laptop dGPU awake. |
| 190–218 | `card_info` reads identity attributes. **S5:** the serial number is read only with `--collector.serial-number` (L201–204). The label is still present, but empty, so dashboards don't break. |
| 423–459 | fdinfo collector (off by default). L434–435 is the **S4 fix**: sort by resident memory, keep the top N. A flood of tiny clients therefore can't crowd out the processes that matter, and can't push the series count past N per scrape. |
| 492–505 | Render node open failure: `ioctl_success 0` plus one warning per path (L497). A permission problem can't flood the log, and the hint about the `render` group is shown only for `EACCES`/`EPERM` (L499), not for missing devices. |
| 506 | `defer dev.Close()`: the fd is never leaked, even if a query panics. |
| 616–658 | KFD collector. L622 passes the "awake" predicate, so hardware-backed files are never read for a suspended GPU. L633–634 is the **S4 fix** for KFD, ranked by VRAM. |
| 663–670 | `limitProcesses` always emits `process_series_dropped{collector}`, so truncation is visible and alertable, never silent. |

### 4.4 `internal/amdgpu/*`: reading kernel interfaces

| File:Lines | Security relevance |
|---|---|
| sysfs.go 22–30 | `EPERM` and `EBUSY` are treated as "not available". This is only used for world-readable sysfs, so it can't mask a real permission misconfiguration. Render-node and fdinfo errors take separate paths. |
| sysfs.go 33–34 | `os.ReadFile` on sysfs: one page at most, bounded by the kernel. |
| discover.go 23 | `^card([0-9]+)$`, anchored, so names like `card1-DP-1` can't be confused with cards. |
| discover.go 29, 43, 52 | `ReadDir` and `Readlink` under `--path.sysfs`. The path is admin-controlled, and sysfs entries are kernel-created: no user can plant symlinks there. |
| discover.go 61 | The render node name comes from a glob `renderD[0-9]*` inside sysfs and is joined under `--path.dev/dri/`. It can't contain `/` or `..`, so no path traversal into other devices. Opening is further limited by `DeviceAllow=char-drm` (unit L20). |
| hwmon.go 19, 25, 38 | Glob plus anchored regexp: only `<kind><N>_<attr>` files are read. |
| hwmon.go 58–61 | Duplicate labels are renamed. This avoids the duplicate-series whole-scrape failure (see expo L60). |
| dpm.go 25–47 | Strict parsing that returns an error, never a guess. Fuzzed (`FuzzParseDPM`). |
| gpumetrics.go 84 | Reads under 4 bytes are rejected before the header is touched. |
| gpumetrics.go 96 | Only v1.1–v1.3. Other layouts are never interpreted with the wrong offsets. |
| gpumetrics.go 101–103 | **Bounds:** effective size = min(header size, bytes read), and ≥ 96 is required before any field read. The header can't claim more than was read. |
| gpumetrics.go 140, 144 | v1.2/v1.3 fields are gated on revision *and* size, so there is no out-of-range read on a truncated table (test `TestDecodeGPUMetricsRejects`, fuzzer `FuzzDecodeGPUMetrics`: about 1 million executions, no crash). |
| fdinfo.go 60 | Only numeric `/proc` entries. |
| fdinfo.go 65 | If another user's `fd/` can't be read, the scan tries `fdinfo/`, which the kernel allows only with `CAP_SYS_PTRACE` (since 0.5.1). If that fails too, the process is skipped. The exporter never tries to raise privileges. |
| fdinfo.go 74–75 | The fd *target* is user-influenced (any path), but it is only compared with the prefix `/dev/dri/`, never opened. Only root can create entries under `/dev/dri`, so a user can't fake a GPU fd. In the `fdinfo/` fallback there is no target to check, so an fd counts only if its kernel-generated fdinfo says `drm-driver: amdgpu`. |
| fdinfo.go 78 | fdinfo is opened via `/proc/<pid>/fdinfo/<fd>`, which is kernel-generated. Content is parsed with no size assumptions (`parseFdinfoText` L161). Fuzzed. |
| fdinfo.go 86–90 | Clients are deduplicated by kernel-assigned client ID, so a user can't double-count usage by `dup`ing fds. |
| fdinfo.go 97 | `comm` is the **untrusted string** behind S1. It flows only into a label value, handled by expo L85–87. |
| fdinfo.go 203–230 | `parseSize`: rejects unknown units. L226 is the **S7** overflow check. |
| drm.go 19 | The ioctl number is a constant checked against the uapi header with gcc. Only `AMDGPU_INFO` is ever issued, which is read-only by definition. |
| drm.go 58–59 | `O_RDWR` (required by DRM for ioctls) plus `O_CLOEXEC`, so the fd is never inherited. Nothing is exec'd anyway. |
| drm.go 85 | An empty buffer or more than 4 args is refused before any pointer is formed. |
| drm.go 88–97 | **Memory safety of the ioctl.** The kernel writes at most `return_size` (= `len(out)`) bytes to `return_pointer`. Both buffers are `runtime.Pinner`-pinned so the address the kernel receives stays valid and unmoved until `Unpin` (L97, deferred). Without pinning, a stack-allocated buffer could move during a stack growth and the kernel would write into freed memory. |
| drm.go 99 | `uint32(len(out))`: buffers are fixed small sizes (≤ 440 bytes), so no truncation. |
| drm.go 101–107 | `SyscallConn().Control` runs on the live fd without racing `Close`, so there is no use-after-close of an fd number reused by another file. |
| drm.go 112 | Errors are returned as `syscall.Errno`. Nothing is swallowed. |
| drm.go 160 | Decoders always receive the full fixed-size buffer the code allocated, even when an older kernel filled less. Every offset is in range by construction (test `TestDecodeDeviceInfo` checks the size against the header). |
| drm.go 260–261 | `cString` stops at the first NUL and stays within the fixed array, so a VBIOS string without a terminator can't overrun. |
| kfd.go 64, 67, 73 | `location_id`/`domain` are parsed as `uint32` with errors ignored (0 is used instead) and formatted with fixed-width verbs. A malformed topology can at worst mislabel a series, never overflow. |
| kfd.go 83, 89 | KFD `proc/` entries are kernel-created and numeric. |
| kfd.go 98 | `comm` again: an untrusted label value, see S1. |
| kfd.go 111 | Hardware-backed reads happen only for awake GPUs. |
| extra.go 21, 81 | Fixed globs under the device directory. |
| extra.go 52, 102 | Anchored regexp and strict integer parsing. Fuzzed (`FuzzParsePowerProfiles`). |

### 4.5 `packaging/systemd/amd-collector.service.in`

| Line | Directive | Why |
|---|---|---|
| 9 | `EnvironmentFile=-` | Root-owned arguments file. The `-` lets the service start without it. It holds no secrets (keys go via `LoadCredential=`). |
| 10 | `ExecStart=… $AMD_COLLECTOR_ARGS` | Unquoted, so systemd word-splits it. It isn't run through a shell, so there is no shell-injection surface even if the file contains metacharacters. |
| 11–12 | `Restart=on-failure`, 5 s | Recovers from crashes with a short delay, so a crash loop can't burn CPU. |
| 17 | `DynamicUser=yes` | A fresh UID per start, owning no files. Implies `RemoveIPC=`, `PrivateTmp=` and read-only `/usr`/`/etc`. |
| 18 | `SupplementaryGroups=render` | Only for opening `/dev/dri/renderD*` where it is 0660 (Debian/Ubuntu). See S10. |
| 19–20 | `DevicePolicy=closed`, `DeviceAllow=char-drm rw` | A cgroup device ACL: DRM devices only. No disks, no `/dev/mem`, no input devices. |
| 21 | `CapabilityBoundingSet=` | Empty: no capabilities, even if the binary were swapped. |
| 24–25 | commented `CAP_SYS_PTRACE` | Opt-in for fdinfo only. It gives read access to every process's fd table, so the comment says so. |
| 29–30 | commented `IPAddressDeny`/`Allow` | Recommended (§3). Enforced in-kernel per service. |
| 33–38 | commented `LoadCredential=` | How to give the dynamic user a TLS key without world-readable files. The paths are spelled out because of S9. |
| 40 | `NoNewPrivileges=yes` | No setuid/file-capability escalation. |
| 41 | `UMask=0077` | Belt-and-braces. The exporter creates no files. |
| 42 | `ProtectSystem=strict` | The entire file system is read-only, including `/sys`. The exporter only reads. |
| 43 | `ProtectHome=yes` | `/home`, `/root` and `/run/user` are inaccessible. |
| 47 | `ProcSubset=pid` | **S8.** Only `/proc/<pid>` is visible: no `/proc/sys`, `/proc/kcore` or `/proc/sched_debug`. |
| 44–46 | (comment) `ProtectProc` not `invisible` | That would hide other users' processes from KFD/fdinfo. This is a deliberate, documented trade-off. |
| 48 | `PrivateTmp=yes` | Private `/tmp`. |
| 49–52 | `ProtectKernelTunables/Modules/Logs`, `ProtectControlGroups` | No sysctl writes, no module loading, no `dmesg`, read-only cgroupfs. |
| 53–54 | `ProtectClock`, `ProtectHostname` | No time or hostname changes. |
| 55 | `RestrictNamespaces=yes` | No user, mount or net namespaces, which blocks a common kernel-exploit primitive. |
| 56–57 | `RestrictRealtime`, `RestrictSUIDSGID` | No RT scheduling (CPU starvation) and no creating setuid files. |
| 58 | `LockPersonality=yes` | No `personality(2)` tricks. |
| 59 | `MemoryDenyWriteExecute=yes` | No W+X memory. Go's runtime doesn't need it, so injected shellcode can't be made executable. |
| 61 | `RestrictAddressFamilies=AF_INET AF_INET6` | **S8.** IP sockets only: no `AF_UNIX` (D-Bus, docker.sock), no `AF_NETLINK` and no `AF_PACKET`. |
| 62 | `SystemCallArchitectures=native` | No 32-bit syscall ABI, a historically buggy attack surface. |
| 63–64 | `SystemCallFilter=@system-service ~@privileged @resources` | Allowlist. Verified: every syscall Go's runtime, `net`, `os` and the ioctl need is in the effective set (`@system-service` ∪ implicit `@default`, minus the two groups). `ioctl` is in `@system-service`, and Go's `RLIMIT_NOFILE` bump uses `prlimit64` (in `@default`), not the blocked `setrlimit`. |
| 67 | `SystemCallErrorNumber=EPERM` | **S8.** A blocked syscall fails with `EPERM` instead of SIGSYS-killing the process, so a missed syscall shows up as a logged error, not a restart loop. |

Score: `systemd-analyze security` reports **1.6 OK**. The remaining ✗ items are inherent:
network access, other users' processes, `render` group and device ACL, no private users
(which would unmap the `render` group). `IPAddressDeny` is opt-in.

### 4.6 `packaging/amd-collector.env`

| Lines | Security relevance |
|---|---|
| 1–23 | Documentation only. It points out the missing authentication first and gives the localhost and tailnet binding examples. |
| 24 | The default keeps `:9852` (S11). Change it before the first start if the host is on an untrusted network. |

Installed 0644 root-owned, as a conffile (`.deb`), `%config(noreplace)` (`.rpm`) or `backup=`
(Arch), so local hardening survives upgrades.

### 4.7 Build and supply chain (`Makefile`, `packaging/*`)

| Where | Security relevance |
|---|---|
| go.mod | **Zero third-party modules.** Only the Go standard library is in the binary, which removes dependency-confusion and typosquatting risk entirely. |
| Makefile 26 | `CGO_ENABLED=0`: no C code is linked and no libc dependency. |
| Makefile 27 | `-trimpath` (no build paths leaked; reproducible) and `-buildmode=pie` (ASLR for the binary). |
| Makefile 28 | `-s -w` strips symbols and DWARF. Version is stamped with `-X`. |
| Makefile 72–79 | `install -D` with explicit modes: 0755 binary, 0644 unit, man page and arguments file. Nothing is world-writable. An existing arguments file is kept (S16). |
| Makefile 89–93 | Reproducible tarball: fixed owner 0:0, mtime and sort order. |
| debian/rules 7–9, rpm spec 31/35, PKGBUILD 21/27 | `GOTOOLCHAIN=local` (no surprise toolchain download), `GOPROXY=off` (a build *can't* reach the network) and `-mod=readonly` (can't modify `go.mod`). |
| PKGBUILD 17 | **S12:** `SKIP` checksum. Run `updpkgsums` before publishing. |
| packages/SHA256SUMS | Integrity, not authenticity (**S13**). Sign tags and tarballs when publishing. |

### 4.8 Repository and pipeline (`.github/`, `scripts/setup-github.sh`)

| Where | Control | What it prevents |
|---|---|---|
| rulesets/main.json | Changes only by PR, 9 required checks, no force-push or deletion, merge commits only | Unreviewed or untested code reaching production. History rewriting on `main`. |
| production.yml `production-source` (required on `main`) | PRs into `main` must come from this repo's `develop` | Bypassing development, and fork branches going straight to production |
| rulesets/develop.json | No force-push or deletion | Losing or rewriting development history |
| rulesets/tags.json | `v*` tags can't be deleted or moved | Re-pointing a published release at different code |
| release.yml `verify` | Tag must be an ancestor of `main` and match every version string | Releasing from an unmerged branch or a mislabelled tree |
| release.yml `publish` → `environment: production` | Required human approval, and only `v*.*.*` tags may deploy | A pushed tag publishing automatically, and a branch workflow reaching the release token |
| All workflows: `permissions: contents: read`, write scopes only on `publish` | Least-privilege `GITHUB_TOKEN` | A compromised build step pushing code or editing releases |
| All `uses:` pinned to a full commit SHA (checked when this release was made), Dependabot updates them | A moved or hijacked action tag running in CI |
| `persist-credentials: false` on every checkout | The token isn't left in `.git/config` for later steps |
| No `${{ }}` expressions inside `run:` scripts; untrusted values go through `env:` | Script injection from branch names or PR titles |
| setup-github.sh: default token read-only, can't approve PRs; only GitHub-owned actions plus govulncheck allowed | Third-party actions added in a PR, and workflows approving their own PRs |
| setup-github.sh: secret scanning with push protection, Dependabot alerts and security updates, private vulnerability reporting | Committed credentials, known-vulnerable dependencies (none today), public disclosure of 0-days |
| attest-build-provenance (Sigstore, `id-token: write` only in `publish`) | Tampered downloads: `gh attestation verify` ties each artifact to this repo, workflow and commit |
| govulncheck (stable Go) on every push; CodeQL `security-extended` on push, PRs and weekly | Shipping a known standard-library CVE, and common Go vulnerability patterns |
| packages.yml `deb`: install and start under real systemd, exposure ≤ 2.5, no SIGSYS or EPERM in the journal | Sandbox regressions that only show up under real systemd |

Residual risks: a single maintainer means "required review" is self-approval, so the gates
are automated checks plus the release approval. `REQUIRE_SIGNED_COMMITS=1` and a second
maintainer with code-owner review are the next steps up.

---

## 5. Verification performed for this release

- `go vet`, `gofmt`, and `go test -race` across all packages, including the HTTP tests
  (`TestConcurrencyLimit`, `TestPanicReleasesLock`, `TestMethodNotAllowed`, `TestGzipAndHeaders`)
  and the hostile-label, process-limit and serial tests.
- Fuzzing, 15 s each: `FuzzDecodeGPUMetrics`, `FuzzParseDPM`, `FuzzParseFdinfo`,
  `FuzzParsePowerProfiles`, `FuzzParseSize`, `FuzzLabelValue`. About 4.3 million executions in
  total, with no crashes. The seed corpus found S7. Rerun with `make fuzz FUZZTIME=5m`.
- ioctl and struct layouts checked against `include/uapi/drm/amdgpu_drm.h` with gcc. The real
  syscall path was exercised against `/dev/null` (`ENOTTY`).
- Unit: `systemd-analyze verify` clean (apart from the binary not being installed in the
  review sandbox), `systemd-analyze security` 1.6, and the syscall allowlist expanded and
  checked against the syscalls Go needs.
- Man page: `groff -man -ww` produces no warnings (`make check-man`).

- Workflows: every `uses:` pinned to a 40-hex SHA, `needs:` and reusable-workflow inputs
  resolve, no expressions inside `run:`, every job has a timeout, the 9 required check names
  in `main.json` equal the job names the workflows produce, and all 26 `run:` blocks pass
  shellcheck. `scripts/*.sh` pass shellcheck. `setup-github.sh` was dry-run against a stubbed
  `gh`.

- Real GPUs: an RX 9070 XT and a Raphael iGPU, with no scrape errors. hwmon and SMU
  temperatures matched, and CU count, bus width and cache sizes were correct.

**Not verified:** runtime suspend on a real GPU, the KFD collector with a real ROCm job, the
packaged unit on a GPU host, and the changed workflows running on GitHub (the CI
`deb` job covers real systemd once it runs).

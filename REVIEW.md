# amd-collector 0.3.0: line-by-line review

Line numbers refer to the files as of 0.3.0 and have moved since. File names and later
additions, such as the CPU collector (§10d), are kept current. Each section walks one file
top to bottom. The first section lists what a reviewer should know before merging.
Security is covered separately and in more depth in `SECURITY.md`.

---

## 0. Findings and caveats

**Verified**
- `gpu_metrics` offsets were not copied by hand. `testdata/gpu_metrics_v1_3.bin` was
  produced by a C program that fills the kernel's own `struct gpu_metrics_v1_3`
  (copied verbatim from `kgd_pp_interface.h`, Linux master), and `go test` decodes it.
  The offsets were also cross-checked with `offsetof()` under gcc.
- RDNA4 uses the v1.3 table: `smu_v14_0_2_get_gpu_metrics()` calls
  `smu_cmn_init_soft_gpu_metrics(gpu_metrics, 1, 3)`. The same file drives Navi 48 and Navi 44.
- `.deb` and `.rpm` were built for real here. For the PKGBUILD, its `build`, `check` and `package`
  functions ran with makepkg's own `LDFLAGS` exported. That run found a real bug, now fixed (Makefile L18–23).
- The systemd unit's `systemd-analyze security` score is 1.6 ("OK").

- **v0.2 additions:** the `AMDGPU_INFO` ioctl number (`0x40206445`), request layout
  and all four result structs were checked against `include/uapi/drm/amdgpu_drm.h`
  (Linux master) with gcc. The fixtures `dev_info.bin`, `hw_ip_gfx.bin`, `vbios.bin`,
  `memory.bin` and `request_hw_ip.bin` are C structs written by a program that includes
  that header. The real syscall path (`SyscallConn`, `runtime.Pinner`, errno) is tested
  by issuing the ioctl against `/dev/null`, which must return `ENOTTY`.
- The KFD file names and formats come from `kfd_process.c`/`kfd_topology.c`, and the
  `pp_power_profile_mode` format from `smu_v14_0_2_get_power_profile_mode()`.

**Inferred from kernel source, so check them on the real card**
1. *Units of the v1.x SMU fields.* Temperatures are °C and power is W. The SMU13/14 hwmon
   paths multiply `AvgTemperature` by 1000 to get milli-°C, and shift
   `AverageSocketPower` by 8 for 8.8 fixed point. Quick check:
   `amdgpu_smu_temperature_celsius{sensor="edge"}` should be within a degree or two of
   `amdgpu_temperature_celsius{sensor="edge"}`.
2. *Energy accumulator.* The kernel fills it only when `mp1_ver == 14.0.3` and PMFW is at least
   `0x00685000`. Otherwise it stays all-ones and the exporter omits the metric. Navi 48
   should be 14.0.3, so it may appear with current firmware. Its unit isn't documented for
   RDNA4, so it's exported raw.
3. *Runtime PM.* `collectInfo` (collector.go L158–175) reads `vbios_version` and
   `unique_id` before checking suspend state, on the belief that they are cached and don't
   take a runtime-PM reference. On a laptop with a sleeping dGPU, confirm with
   `cat /sys/class/drm/cardN/device/power/runtime_status` across a few scrapes.

4. *Ioctl units.* `max_engine_clock` and `max_memory_clock` are kHz (the kernel multiplies
   10 kHz units by 10). The cache sizes are KiB (Mesa multiplies them by 1024) and
   `mall_size` is bytes. Check that `amdgpu_cache_bytes{level="infinity"}` reads 64 MiB on a
   9070 XT and `amdgpu_device_max_clock_hz{clock="sclk"}` matches the top `pp_dpm_sclk` level.
5. *KFD SDMA time.* The kernel divides its activity counter by 100 and documents the
   result as microseconds. To check, run a ROCm copy-heavy job and compare
   `rate(amdgpu_kfd_process_sdma_seconds_total[1m])` with what the job reports.

**Known limitations, deliberate**
6. The kernel copies `VCLK_0`/`DCLK_0` into `current_vclk1`/`current_dclk1` on SMU 14.0.2/3
   (see the kernel function cited above), so `clock="vclk1"` duplicates `vclk0` there. The
   exporter reports what the table says.
7. Collections are serialised (handler.go L98–120). If the GPU hangs and a sysfs read blocks in
   D state, later scrapes wait. **v0.3:** at most `--web.max-requests` (default 64) may wait, the rest get 503 at once, and a waiting client that disconnects stops waiting.
8. `--collector.fdinfo` and the KFD metrics label series with `pid` and `comm`. That is
   high-cardinality churn in Prometheus. fdinfo is off by default. KFD is on, because
   compute processes are few and long-lived. Turn it off with `--collector.kfd=false`.
9. Only `pwm1` is read (amdgpu has one fan channel), and HBM temperatures aren't decoded
   (no RDNA part has HBM, and the unit differs by ASIC).
10. The metric names follow Prometheus conventions (`_ratio` 0–1, `_hz`, `_watts`, `_bytes`)
   rather than the percent/MHz style of nvidia_gpu_exporter, so Grafana panels need a
   unit change (`percentunit`, `hertz`).
11. The maintainer address in the Debian, RPM and AUR packaging is a GitHub no-reply address,
   which doesn't receive mail. Use GitHub issues.
12. The render node is opened and closed on every scrape. Each open creates a DRM client
    and a GPU VM, a few ms of driver work, and the exporter shows up for that instant
    in `amdgpu_top`. Keeping the fd open would avoid this but would pin a DRM client for
    the exporter's lifetime. Per-scrape opening is simpler and survives GPU resets for free.
13. `pp_power_profile_mode` costs about one SMU table transfer per profile on RDNA3/4.
    Turn it off with `--collector.power-profile=false` if scrape latency matters.

---

## 1. `internal/expo/expo.go` — exposition format (no client_golang)

`client_golang` would pull in protobuf, x/sys and six other modules. The text format is
simple enough to write directly, and zero dependencies means offline distro builds with
no vendoring.

| Lines | What and why |
|---|---|
| 1–3 | Package doc. Format version 0.0.4 is what every Prometheus understands. |
| 15–18 | Only gauge and counter are needed. No histograms or summaries. |
| 21 | `Content-Type` that Prometheus negotiates for text format 0.0.4. |
| 23–26 | `sample` stores labels **pre-rendered** as `{k="v"}`. That string is also the dedup key (L60), so rendering happens once. |
| 28–32 | `family` holds its type, help and samples in insertion order, plus a `seen` set. |
| 36–43 | `Set` is one scrape. `Duplicates` is exported so the collector can log it. Prometheus rejects a whole scrape that contains a duplicate series, so dropping one sample is the lesser failure. |
| 46 | Constructor. A zero `Set` would panic on map write, so `NewSet` is the only way in. |
| 50–53 | An odd label count is a programming error, so it panics. A test covers it. |
| 54–58 | The first `Add` fixes type and help. Later calls pass the same values because they come from one table (`metrics.go`). |
| 59–65 | Render, dedup, append. |
| 68–71 | Escaping per the spec: label values escape `\`, `"` and newline. HELP escapes `\` and newline only. |
| 73–92 | Builds `{a="1",b="2"}`. Label names come from code, never from user data, so they're not escaped. **v0.3:** L85–87 make each value valid UTF-8 (`strings.ToValidUTF8`) before escaping. Process names are user-controlled, and invalid UTF-8 makes Prometheus reject the whole scrape (SECURITY.md S1). |
| 95–100 | Families sorted by name, so output is deterministic, diff-able and testable. |
| 102–114 | HELP, TYPE, then samples, all through `bufio` so a 200-line scrape is one or two writes. |
| 115–116 | `bufio.Writer` errors are sticky, so one check of `Flush` covers every write above. |
| 119–129 | Special values spelled as Prometheus expects. `'g', -1` gives the shortest round-trip representation (`2.97e+09`, `0.41`). |

## 2. `internal/amdgpu/sysfs.go` — file readers

| Lines | What and why |
|---|---|
| 22–30 | `IsAbsent` sorts errors into "not available right now" and "broken". amdgpu returns `EINVAL`, `EOPNOTSUPP` or `ENODATA` from attributes that exist in sysfs but aren't implemented for an ASIC (for example `mem_busy_percent` on some APUs). `ENODEV` covers a GPU that disappeared mid-scrape. **v0.2:** `EBUSY` (GPU resetting or suspending) and `EPERM` were added. Recent kernels make many pm attributes return `EPERM` instead of waking a suspended GPU (`amdgpu_pm_get_access_if_active`), so a scrape racing a suspend would otherwise count spurious errors. That is safe here because every file this function is used for is world-readable. Render-node `EACCES` is handled separately (§9). |
| 33–39 | Whole-file read and trim. sysfs attributes are at most one page, so `ReadFile` is fine. |
| 42–48 | Unsigned parse for percentages, byte counts and link width. |
| 52–58 | Signed parse because hwmon temperatures can legally be negative. |

## 3. `internal/amdgpu/discover.go` — finding cards

| Lines | What and why |
|---|---|
| 12–19 | `Card` holds what every later step needs: the label values (`Name`, `PCIAddr`), the two directories and (v0.2) the render node name. |
| 23 | `^card([0-9]+)$`, not a glob. `card[0-9]*` would also match connectors like `card1-DP-1`. A test covers this. |
| 27–32 | `/sys/class/drm` missing is a real error and becomes `amdgpu_discovery_success 0`. |
| 40 | `cardN/device` is the PCI device's sysfs directory, reached through a symlink. |
| 43–46 | Keeps only cards whose `driver` symlink ends in `amdgpu`. Intel or NVIDIA cards in the same box are skipped. `Readlink` also works on dangling links, which the tests rely on. |
| 48–49 | The index comes from the regexp, so it can't fail to parse. |
| 52–54 | `EvalSymlinks` resolves to `/sys/devices/pci0000:00/…/0000:03:00.0`, and the last element is the PCI address. This is the join key for fdinfo's `drm-pdev`. |
| 57–59 | amdgpu registers one hwmon per GPU. The `hwmonN` number changes between boots, which is why it's globbed. |
| 60–63 | `device/drm/` lists both `cardN` and `renderD*` for the same GPU. This is the reliable way to pair them, because the numbers don't correspond (`card1` can be `renderD128`). |
| 66 | Sorted numerically so `card10` follows `card9`. |

Discovery runs on every scrape. It costs one `readdir` and a few `readlink`s, and it
survives GPU resets, driver rebinds and eGPU hotplug without a restart.

## 4. `internal/amdgpu/hwmon.go` — generic hwmon reader

| Lines | What and why |
|---|---|
| 13–17 | The raw value is kept in hwmon units, and the collector scales it. That keeps this file unit-agnostic. |
| 19 | `<kind><N>_<attr>`, where attr may contain `_` (`cap_max`, `cap_default`). |
| 25 | Glob first, because it's cheap. |
| 36–41 | …then validate the glob match. `power[0-9]*_cap` could match `power1_foo_cap`. |
| 44–50 | Unsupported channels are skipped silently. The first *real* error is kept and returned, so the caller counts it once. |
| 52–56 | `tempN_label` gives `edge`, `junction`, `mem`. `freqN_label` gives `sclk`, `mclk`, and `inN_label` gives `vddgfx` or `vddnb`. Lower-cased because `power1_label` is `PPT`. A channel with no label falls back to `temp3`. |
| 57–61 | Two channels with the same label would make a duplicate series, so the channel number is appended. This is defensive; amdgpu doesn't do it today. |
| 65 | Deterministic order. |

## 5. `internal/amdgpu/dpm.go` — `pp_dpm_*` parser

| Lines | What and why |
|---|---|
| 10–14 | `Index -1` represents the `S:` deep-sleep line RDNA prints when gfxoff/DS is active. |
| 20–24 | Line-based, skipping blanks. |
| 25–32 | `N: <freq> [*]`. Anything else is an error rather than a guess. |
| 34–41 | `S` maps to -1, otherwise an integer. |
| 43–46 | Accepts `Mhz`, `MHz` and `mhz` (kernels have printed all three). `pp_dpm_pcie` (`2.5GT/s, x16`) is rejected on purpose, and a test covers it. |
| 52 | Active means the last field is `*`. |

## 6. `internal/amdgpu/gpumetrics.go` — SMU binary table

| Lines | What and why |
|---|---|
| 10 | Sentinel so the collector can tell "a format we don't decode" (fine) from "a corrupt read" (error). |
| 14–18 | `smu_cmn_init_soft_gpu_metrics()` `memset`s the table to `0xFF` before the firmware fills it. Any all-ones field means "not provided". |
| 22 | Index order matches the seven `*_frequency` / `current_*` fields in the C struct. |
| 28–73 | Field-for-field mirror of `gpu_metrics_v1_1..v1_3`, with units in comments. The `Has*` flags record which revision's tail was present. |
| 76–80 | C sizes including tail padding: 96, 104 and 120 bytes. |
| 84–86 | Reject anything shorter than the 4-byte header. |
| 89 | `binary.NativeEndian`: the kernel writes in CPU order and we read on the same CPU. Hardcoding little-endian would only be wrong on big-endian hosts, but native is simply correct. |
| 96–99 | Only v1.1–v1.3. v1.0 has a different layout, v1.4+ are MI300 with a different layout, and v2.x/v3.x are APUs. Decoding those with these offsets would produce plausible garbage. |
| 101–105 | Trust `min(header size, bytes read)`, and require at least the v1.1 body. A test truncates a v1.3 blob to check this. |
| 107–109 | Small closures keep the offset table readable. |
| 111–137 | Offsets, gcc-verified. Note L123: `energy_accumulator` at 24 is already 8-byte aligned, so there is no hidden padding (a common place to get this wrong). L135: 78 is `padding`. L138: 88–95 is `temperature_hbm[4]`, skipped. |
| 140–143 | v1.2 adds `firmware_timestamp`, gated on both revision *and* size. |
| 144–151 | v1.3 adds voltages and the ASIC-independent throttle mask. |
| 157–175 | `SMU_THROTTLER_*_BIT` from `amdgpu_smu.h`. These bits mean the same thing on every ASIC, unlike `throttle_status`, which is per-ASIC. This table is what makes "*why* is my GPU slow" answerable: power (`ppt*`), current (`tdc_*`), thermal (`temp_*`) or VR hot. |

## 7. `internal/amdgpu/fdinfo.go` — per-process usage

Keys are documented in the kernel's `Documentation/gpu/drm-usage-stats.rst`. This is the
same source `nvtop` and `amdgpu_top` use.

| Lines | What and why |
|---|---|
| 14–17 | Memory is keyed by `(kind, region)`. Newer kernels print `drm-total-vram`, `drm-resident-vram` and similar; older ones print `drm-memory-vram`. |
| 21–33 | One row per *(process, GPU)*. |
| 35 | Memory kinds from the spec. |
| 59–63 | Only numeric `/proc` entries are processes. |
| 65–68 | `fd/` of another user's process is unreadable even with `CAP_SYS_PTRACE` (mode 0500), so the scan falls back to `fdinfo/`, which that capability does open. Without it the process is skipped rather than treated as an error. |
| 72–77 | `readlink` before reading fdinfo. A desktop has thousands of fds and a handful are `/dev/dri/*`, so this keeps the scan cheap. |
| 78–81 | Parse, keeping only `amdgpu` clients with a PCI address. |
| 86–91 | **Dedup by `drm-client-id`.** One DRM client can be reachable through several fds (`dup`, `fork`, fd passing), and counting each would multiply engine time. The test opens the same client twice to check this. |
| 96–98 | `comm` is read lazily, only for processes that actually use the GPU. |
| 93–113 | Sum across a process's distinct clients (a game plus its Vulkan layer can open more than one). `ByClient` keeps them apart for the running totals in `enginetotals.go`. |
| 127–145 | `startTime` tells a reused PID from the old process. |
| 117–121 | Insertion order is returned so output is stable within a scrape. |
| 151–157 | `parseFdinfo` reads the file. **v0.3:** the parsing moved into `parseFdinfoText` (L161–200) so it can be fuzzed without files. |
| 161–200 | Line parser: `key:	value`. L177–180 handle `drm-engine-<name>` (ns), **skipping** `drm-engine-capacity-*`, which is a count and not a time. The default branch matches `drm-<kind>-<region>` against the allowed kinds, so `drm-cycles-*` and `amd-*` extras are ignored. It never fails: malformed lines are skipped. |
| 203–230 | `parseSize`: bare bytes, or KiB/MiB/GiB. Unknown units are errors, never silently treated as bytes. **v0.3:** L226 rejects values that would overflow when shifted, instead of wrapping (SECURITY.md S7). |

## 8. `internal/collector/metrics.go` — the metric table

Every family's name, type and help text is defined once in this file. `gaugeDef` and
`counterDef` add the `amdgpu_` prefix. Grouping (exporter, card, sysfs, hwmon, SMU,
process) mirrors the collector functions. Naming follows Prometheus conventions: base
units, `_total` only on counters, and `_info` for value-1 metadata series. The test's
`lintExposition` checks this.

`smu_energy_accumulator_total` is the only counter besides the per-process engine time. It
is a free-running hardware counter, so `rate()` is the right operation and counter resets
are handled by Prometheus.

## 9. `internal/collector/collector.go`

| Lines | What and why |
|---|---|
| 24–42 | `Config` is plain data. Every optional collector maps to a flag. `OpenDevice` is the seam for tests: nil means the real render node. v0.3 adds `ProcessLimit` and `SerialNumber`. |
| 46–66 | Nothing about the GPU is cached between scrapes, so there is nothing to invalidate on GPU reset. The state is `warned`, which makes sure an unopenable render node is logged once rather than every 15 s, and the fdinfo engine totals. `New` fills in defaults. |
| 69–73 | One `Set` per scrape, with `add` as a local shorthand for exporter-level metrics. |
| 74 | `build_info` with version and Go version, the standard pattern. |
| 76–81 | A discovery failure is logged and exported as `discovery_success 0`, but the scrape still succeeds. That way you can alert on it instead of seeing a scrape-failure gap. |
| 83–92 | Per card, recording which GPUs are awake (`active`), then fdinfo, then KFD. KFD needs `active` so it never reads hardware-backed files for a sleeping GPU. |
| 94–97 | Duplicates should never happen. If they do, it's logged rather than silent. |
| 102–108 | `scrape` holds per-card context so helpers don't need six parameters. |
| 111–116 | `emit` always prepends `card` and `pci`. It builds a fresh slice each time, because appending to a shared `[]string{"card",…}` would alias the backing array between calls, a classic Go bug. |
| 119–125 | `fail` silently ignores "not available" and counts the rest, at debug level so a misbehaving attribute doesn't flood the journal. |
| 128–145 | `uint` and `str` read relative to the device directory. They return `ok` so call sites stay as one-line `if`s. |
| 149–154 | Per-card scrape. It returns whether the card was awake. The deferred `emit` guarantees `amdgpu_scrape_errors` is reported even on the early return. |
| 156 | Identity first, because it is safe on a suspended GPU. |
| 161–166 | **Runtime PM guard.** On older kernels, reading `gpu_busy_percent`, hwmon and similar calls `pm_runtime_get_sync()` and wakes a BACO-suspended dGPU. Scraping every 15 s would keep it awake forever, costing about 10–30 W on a laptop or a second card. `runtime_status` is a PM-core attribute and doesn't wake anything. Everything below, including the ioctl, which wakes the GPU on open, runs only for awake cards. |
| 168–170 | `power_dpm_force_performance_level` (`auto`, `manual`, `high`…) is useful for spotting a profile tool left in `manual`. |
| 171–188 | Sub-collectors, each independently optional or absent. |
| 190–218 | `card_info`, where every value is a label. Missing attributes become `""` rather than dropping the series, so joins (`* on(card) group_left(product_name)`) always work. It includes `product_name`, `product_number`, `serial_number` (FRU EEPROM, cached at probe) and `vram_vendor`. **v0.3:** the serial number is read only with `--collector.serial-number` (L201–204). The label stays, empty, so the series schema doesn't change with the flag. |
| 220–227 | `gpu_busy_percent / 100` gives a ratio. |
| 229–238 | VRAM, CPU-visible VRAM (relevant to ReBAR) and GTT, total and used. |
| 241–248 | Parses `"16.0 GT/s PCIe"`. `"Unknown"` is not an error, it is just skipped. |
| 250–270 | PCIe from sysfs. On Navi the GPU function sits behind an internal switch, so the SMU values are preferred. |
| 272–282 | `read` closure: one call per hwmon kind and attribute, with label name and scale. It returns the count so L290 can fall back. |
| 284–286 | Temps in milli-°C, scaled to °C. `crit` and `emergency` let you alert on "within N °C of the limit" without hardcoding. |
| 290–292 | RDNA3+ dropped `power1_average` in favour of `power1_input`. Prefer `_input`, fall back otherwise. |
| 293–295 | Power cap, max and default, so `power_watts / power_cap_watts` shows how close you are to the limit. |
| 297–304 | Fan RPM and max. `pwm1` has no `_attr` suffix, so it's read directly and scaled from 0–255 to 0–1. |
| 306–307 | `freqN_input` is already in Hz. `inN_input` is mV, scaled to V. |
| 310–338 | DPM: for each clock domain, the active level index (-1 means deep sleep), the active level's clock, the level count (excluding `S`) and the max. |
| 340–345 | Raw read of `gpu_metrics`. |
| 347–351 | `smu_metrics_info` is emitted even for unsupported revisions, so you can see *why* there are no SMU metrics. |
| 352–358 | An unsupported layout isn't an error. A truncated read is. |
| 360–365 | `u16` closure: skips `0xFFFF` and scales. |
| 367–394 | Temps, activity, power, energy (skipped if all-ones), the 7×2 clocks, fan, the real slot PCIe link and the raw throttle mask. |
| 396–406 | v1.3 only: voltages, and one `smu_throttle_active{reason}` series per known bit. All of them are emitted, including zeros, so `== 1` alerts and stacked panels work without `absent()`. |
| 409–420 | `scanFdinfo` scans and converts engine times to running totals (`enginetotals.go`), under a lock so scans apply in order. A plain sum drops when a process closes a DRM client, which Prometheus would show as a spike. |
| 423–459 | fdinfo results are joined to cards by PCI address. Engine time is ns, converted to seconds as a counter. **v0.3:** L434–435 sort by resident memory and keep the top `--collector.process-limit`. L446–456 leave out memory regions that are all zero, except vram and gtt. |
| 461–490 | Extra sysfs: `fw_version/*` gives `firmware_info{firmware,version}` (cached, cheap). `pcie_replay_count` (L469) reads a PCIe controller register, so it sits after the suspend guard. A rising `amdgpu_pcie_replays_total` is the classic sign of a bad riser or slot. `pp_power_profile_mode` (L473) gives `power_profile_active` 0/1 per profile, flag-gated because of its SMU cost. `ras/*_err_count` (L485) gives `ras_errors_total{block,type}`, and the directory is absent on consumer cards. |
| 492–511 | Ioctl: open the render node. On failure, emit `ioctl_success 0` and warn once per path, with the `render` group hint only for real permission errors. It is not a scrape error, since `ioctl_success` already reports it. Once open, `ioctl_success` is 1 only if `DEV_INFO` is answered (L508–511): a lost GPU can still be opened. |
| 513–554 | `DEV_INFO` gives `device_info{family,gfx_version,vram_type,chip_rev,external_rev}` plus CU/SE/ROP/wave size, VRAM bus width, min/max clocks (kHz to Hz), caches (KiB to bytes, Infinity Cache already in bytes, zeros skipped), and the PCIe gen/lanes the GPU *and* platform both support. |
| 556–568 | For each of the ten HW IP types: instance count, version (IP-discovery `maj.min.rev` when available), and ring count. Types with zero instances are skipped. |
| 570–574 | VBIOS name, part number, version string and build date. |
| 576–586 | Usable size and **max single allocation** per pool. Sysfs doesn't expose the second. |
| 588–607 | Counters: **`vram_lost_total`** (GPU resets that lost VRAM, the best "my GPU crashed" alert), evictions, bytes moved and CPU page faults on VRAM. |
| 609–613 | RAS feature mask. The 12 series are emitted only if the mask is non-zero. |
| 616–658 | KFD: topology, scan with the "awake" predicate, top `--collector.process-limit` by VRAM (L633–634), then join to cards by PCI address. SDMA µs and evicted ms become seconds counters, CU occupancy a gauge, and SVM fault and page counters are included where present. |
| 663–670 | **v0.3** `limitProcesses`: caps processes per collector and always emits `amdgpu_process_series_dropped{collector}`, so truncation is visible. |
| 673–681 | `clientMemory` ranks fdinfo clients by resident memory (`drm-memory-*` and `drm-resident-*`). |
| 685–690 | `scaled()`: scaling *down* divides by an exact integer (`41/100 = 0.41`) instead of multiplying by `0.01` (`0.41000000000000003`). |
| 692–697 | `b2f` converts a bool to a float. |

## 10. `cmd/amd-collector/main.go`

Rewritten in v0.3. SECURITY.md §4.1 reviews the same lines for security.

| Lines | What and why |
|---|---|
| 27 | `version` is overridden by `-X main.version=` in the Makefile. |
| 30–50 | Stdlib `flag` with Prometheus-style dotted names. `flag` accepts both `-x` and `--x`, and booleans are turned off with `--collector.kfd=false`. Port 9852 avoids node_exporter (9100), dcgm (9400) and nvidia_gpu_exporter (9835). v0.3 adds `--web.tls-cert-file`/`--web.tls-key-file`, `--web.max-requests`, `--collector.process-limit` and `--collector.serial-number`. |
| 51–56 | Refuses stray words: `flag` stops at the first one and would ignore every option after it (SECURITY.md S14). |
| 58–61 | `--version` prints and exits before any setup. |
| 63–78 | Validation: log level, TLS cert and key together, `max-requests ≥ 1`, `process-limit ≥ 0`. Each failure goes through `usageError` (exit 2). |
| 79 | `slog` text handler on stderr, so journald captures it. |
| 81–96 | Flags map one-to-one onto `Config`. |
| 101–102 | Metrics path plus a landing page. The page is only registered when it wouldn't shadow the metrics path. |
| 104–113 | **Server limits set explicitly**: header, read, write and idle timeouts, 16 KiB headers, Go's internal errors to slog at debug, TLS ≥ 1.2. |
| 115–116 | SIGINT and SIGTERM become context cancellation, which is what systemd sends on stop. |
| 118–127 | The server runs in a goroutine, plain or TLS, and its error comes back on a buffered channel so the goroutine never leaks. |
| 129–142 | Either the server dies (exit 1 so `Restart=on-failure` kicks in), or a signal triggers a 5 s graceful shutdown. |
| 146–149 | `usageError` prints and exits 2. |
| 154–165 | `validatePath` rejects metrics paths that `ServeMux` would panic on or treat as patterns. |
| 169–177 | `securityHeaders`: `nosniff`, `X-Frame-Options: DENY`, `Content-Security-Policy: default-src 'none'`. |
| 180–190 | Minimal `Accept-Encoding` parse that honours `gzip;q=0`. |
| 193–204 | Landing page, with the path HTML-escaped. Anything other than `/` gets a 404. |

### `cmd/amd-collector/handler.go`

| Lines | What and why |
|---|---|
| 19 | `resultTTL`: a finished collection answers requests for one more second. |
| 23–28 | `collection`: one run, with its output rendered once, plain and gzipped, and then shared. |
| 32–42 | `metricsServer`. The mutex guards only bookkeeping and is never held during a collection. |
| 46–48 | The constructor takes the collect function, so tests can inject slow or panicking ones. |
| 51–93 | `ServeHTTP`: method check, join a collection, run it or wait for it, then write. `Vary` is set for any proxy in between. A write error almost always means the client hung up, so it is logged at debug only. |
| 98–120 | `join` picks the running collection, a recent one, or a new one that this request runs itself. |
| 132–157 | `run` collects and renders. The deferred cleanup also runs on a panic, so it can't wedge later scrapes. |

## 10a. `internal/amdgpu/drm.go` — the `AMDGPU_INFO` ioctl (v0.2)

This is the interface libdrm_amdgpu, Mesa and amdgpu_top use. `amd-smi` gets most of its
consumer-card "extra" information here too. It is issued as a raw `ioctl(2)` from Go, with
no cgo and no libdrm.

| Lines | What and why |
|---|---|
| 17–42 | The ioctl number, query IDs and result sizes, all from the uapi header (gcc-checked). L19: `0x40206445` = `_IOW('d', 0x40+0x05, 32 bytes)`. L38–41: the kernel copies `min(return_size, sizeof its struct)`, so asking for the current size works on older kernels, which leave newer fields at 0 because the buffers start zeroed. |
| 46–49 | `InfoQuerier` interface: the collector is tested with recorded answers rather than a GPU. |
| 52–67 | `OpenRenderNode`: `O_RDWR`, which DRM requires for ioctls, plus `O_CLOEXEC`. The doc comment notes that open wakes a suspended GPU, which is why the collector only calls it after the suspend guard. |
| 72–80 | `encodeInfoRequest` lays out `struct drm_amdgpu_info`: `u64 return_pointer`, `u32 return_size`, `u32 query`, then a 16-byte union of up to four `u32` arguments. The test compares it byte for byte with the same struct filled in C. |
| 84–92 | Argument checks, then a 32-byte request buffer. |
| 94–97 | **`runtime.Pinner`.** The request carries `out`'s address as a plain integer, which the GC and escape analysis can't see. If `out` were stack-allocated, a stack growth (the call into `Syscall` can trigger one) would move it and the kernel would write into freed stack. Pinning forces both buffers to the heap at a fixed address until `Unpin`. This is the Go 1.21+ way to do what cgo code does with `C.malloc`. |
| 99 | Fill in the request with the pinned address. |
| 101–117 | `SyscallConn().Control` runs the ioctl on the raw fd without racing `Close`, then the errno is returned as a `syscall.Errno` so callers can use `errors.Is`. |
| 119–133 | Helpers for the single-integer queries. |
| 136–150 | `DeviceInfo`: the fields worth exporting, with units in the names (`KHz`, `KiB`, `Bytes`). |
| 152–178 | `DEV_INFO` query and decode at gcc-verified offsets. The 440-byte struct has many fields of no monitoring value (VA ranges, buffer addresses), and those are skipped. |
| 181–191 | The ten `AMDGPU_HW_IP_*` types in uapi order. |
| 193–209 | `HWIPInfo.Version()` prefers IP discovery (`major<<16 | minor<<8 | rev`, e.g. GC 12.0.1) and falls back to the driver's IP-block major.minor on pre-Vega parts, where discovery is 0. |
| 212–236 | `HW_IP_COUNT` first, then `HW_IP_INFO` for instance 0 only if count > 0, avoiding `EINVAL` on absent blocks. Rings are a bitmask, so popcount gives the number. |
| 239–265 | VBIOS info: four fixed C `char` arrays, decoded by `cString` (cut at NUL, trim the space padding atombios leaves). |
| 268–295 | `MEMORY`: three `drm_amdgpu_heap_info` (total, usable, used, max allocation) at 0, 32 and 64. |
| 298–346 | Name tables for `AMDGPU_VRAM_TYPE_*` and `AMDGPU_FAMILY_*`. Unknown values become `type15`/`family160` rather than an empty label, so a newer GPU still shows up sensibly. |
| 349 | RAS feature bit names, in uapi bit order. |

## 10b. `internal/amdgpu/extra.go` — firmware, power profile, RAS (v0.2)

| Lines | What and why |
|---|---|
| 13–40 | `fw_version/*_fw_version`: the name comes from the file name, and the value is kept as printed (`0x00685000`), because firmware versions aren't numbers you do arithmetic on. Sorted for stable output. |
| 43–47 | Profile names as the kernel prints them, lower-cased later for labels. |
| 52 | One regexp covers both formats: SMU 11/13/14 (`" 1 3D_FULL_SCREEN*:"`) and old powerplay (`"  1 3D_FULL_SCREEN*:   70 60 …"`). The per-clock coefficient lines start with `0(`, so they can't match `\d+\s+[A-Z]`. Both formats are tested. |
| 55–69 | Parse, and treat "non-empty text, zero profiles" as an error so a future format change is noticed rather than silently exporting nothing. |
| 72–110 | `ras/<block>_err_count` holds `ue: N` / `ce: N`, plus `de: N` (deferred) on newer kernels. Each line becomes one counter sample. `ras/features` and other files are ignored by the glob. |

## 10c. `internal/amdgpu/kfd.go` — ROCm compute processes (v0.2)

KFD is the kernel half of ROCm, and its per-process files are mode 0444
(`KFD_SYSFS_FILE_MODE`), so this needs neither ROCm nor privileges.

| Lines | What and why |
|---|---|
| 16–35 | `KFDUsage`, with a `Has*` flag per optional file, because the stats and counters directories depend on kernel version and GPU. |
| 40–76 | Topology: each GPU node's `gpu_id` and `properties`. `location_id` is `PCI_DEVID(bus, devfn)`, so the PCI address is rebuilt as `domain:bus:dev.fn` (L73). That's the join key to `Card.PCIAddr`. CPU nodes (`gpu_id 0`) are skipped. |
| 81–86 | `proc/` is missing when amdkfd isn't loaded, which the collector treats as absent. |
| 88–98 | Each numeric directory is a process (PID), and only those with `vram_*` files count. `comm` comes from `/proc/<pid>/comm`. |
| 100–108 | One entry per (process, gpu_id). A read failure on `vram_` means the process just exited, so it is skipped. |
| 111–118 | `sdma_<id>` (which schedules work that reads SDMA queue state) and `cu_occupancy` (which reads wave counts from hardware) are only read when `readHW` says the GPU is awake. |
| 119–121 | `evicted_ms` is a software counter, safe to read always. |
| 122–129 | SVM counters (`faults`, `page_in`, `page_out`) are taken only if all three read cleanly, so a partial set isn't exported. |

## 10d. `internal/amdcpu/amdcpu.go` and `internal/collector/cpu.go` — AMD CPU

- The CPU is recognised from `modalias` in `/sys/devices/system/cpu`, because the unit's
  `ProcSubset=pid` hides `/proc/cpuinfo`. On any other vendor's CPU the collector adds nothing.
- The RAPL `core` zone is skipped: AMD counts core energy per core and powercap reads one
  core's counter. Only `package-N` is exported.
- The package counter wraps at about 65.5 kJ. Prometheus treats that as a counter reset, so
  `rate()` loses at most one scrape interval of energy per wrap.
- An unreadable counter gives `amdcpu_rapl_success 0` and one log line, not a scrape error.

## 11. Tests

- `amdgpu_test.go`: decodes the C-generated v1.3 blob (every field), the v1.1 truncation
  and gating, rejection of v1.0, v1.4 and v2.1 and short reads, DPM including `S:` and the
  pcie format, size units, and fdinfo against a fake `/proc` with a dup'd client, a
  non-GPU fd and a `capacity` key.
- `collector_test.go`: a fake sysfs with an RX 9070 XT-like card, a **suspended** second
  amdgpu card (which must not be read), an Intel card, a connector and a render node. It
  asserts about 35 exact output lines, checks what must be absent, and lints the
  exposition: names, `_total` rules, base units, family grouping.
  `FAKE_SYSFS_DIR=/tmp/x go test -run '^TestCollect$' ./internal/collector` writes the
  tree out so you can run `bin/amd-collector --path.sysfs=/tmp/x` by hand.
- `expo_test.go`: exact-output golden test covering escaping, `+Inf`, `NaN`, dedup and sort.
- `extra_test.go` (v0.2): request encoding and all four ioctl result structs against
  C-generated fixtures, the real syscall against `/dev/null` (expects `ENOTTY`), both
  power-profile formats, firmware and RAS parsing, KFD topology and process scan, and the
  `readHW=false` path that must skip hardware-backed files.
- `collector_test.go` (v0.2 additions): a fake render node answering from the same
  fixtures. Asserts the suspended card's render node is **never opened**, about 30 new
  exact lines (device, IP, VBIOS, memory, counters, firmware, replays, profile, RAS,
  KFD), absent series (zero-count IP blocks, a zero RAS mask), and an open failure
  producing `ioctl_success 0` with exactly one warning over four scrapes.

- `main_test.go` (v0.3): method check, the concurrency limit (third concurrent scrape gets
  503 while two complete), lock release after a panic in collection, gzip, security
  headers, the 404 page and `Accept-Encoding` parsing.
- `fuzz_test.go` (v0.3, amdgpu and expo): fuzzers for every parser of kernel or
  process-supplied data and for label encoding. Run with `make fuzz`.

## 12. Packaging

**`Makefile`** (v0.3: `MANDIR`, man page install and uninstall, `check-man` (groff
`-ww`, run by `make vet`), `fuzz`, `SECURITY.md` and `man/` in the source tarball, which is
now named `amd-collector-X.Y.Z` to match GitHub's archive of the repository)
- L18–23: the variables are named `GO_LDFLAGS` and `GO_BUILDFLAGS` on purpose. dpkg,
  makepkg and rpmbuild all export `LDFLAGS=-Wl,…` for C, and Go's linker rejects those.
  The first `.deb` build failed exactly this way.
- `CGO_ENABLED=0` with `-buildmode=pie -trimpath` gives a PIE with no `NEEDED`
  libraries (no libc dependency), reproducible paths and version stamping via `-X`.
- `install` regenerates the unit from `.in` every time (not as a file target), so
  `BINDIR` and `ENVFILE` always match the install. A stale `bin/*.service` from an earlier
  build can't leak in.
- `dist` uses fixed owner and mtime and sorted entries for a reproducible tarball. Its top
  directory is laid out like GitHub's `/archive/` tarball, so the spec and PKGBUILD accept
  either.
- `arch` drops the dist tarball next to the PKGBUILD. makepkg uses an existing source
  file instead of downloading, so you can build locally before tagging.

**`packaging/systemd/amd-collector.service.in`**
- `DynamicUser=yes` with an empty `CapabilityBoundingSet=`: sysfs, hwmon and KFD are
  world-readable. To use fdinfo, swap in `CAP_SYS_PTRACE` (commented in place).
- **v0.2:** `SupplementaryGroups=render`, `DevicePolicy=closed` and `DeviceAllow=char-drm rw`
  replace `PrivateDevices=yes`. The exporter can open DRM devices for the ioctl and
  nothing else in `/dev`. Debian and Ubuntu ship render nodes as 0660 `root:render`,
  hence the group. The `systemd-analyze security` score went from 1.4 to 1.6, still "OK".
- `ProtectSystem=strict` and `ProtectKernelTunables=yes` make `/sys` read-only, which is
  all the exporter needs.
- **v0.3:** `ProcSubset=pid`, `AF_UNIX` dropped, `SystemCallErrorNumber=EPERM`, and commented
  `IPAddressAllow=` and `LoadCredential=` examples. Every directive is reviewed line by line
  in SECURITY.md §4.5.
- `ProtectProc` is intentionally *not* set to `invisible`, because that would hide other
  processes from fdinfo even with the capability.
- `$AMD_COLLECTOR_ARGS` is unquoted in `ExecStart`, so systemd word-splits it into
  separate arguments.

**Man page (`man/amd-collector.1`, v0.3)**: man(7) macros, linted by `make check-man`
with `groff -ww`. Installed uncompressed to `$(MANDIR)/man1`, and each package build
compresses it (`dh_compress`, makepkg's `zipman`, rpm's `brp-compress`). That is why the
RPM `%files` entry uses the `.1*` glob.

**Debian (`packaging/debian`)**: source `amd-collector`,
debhelper 13, `golang-go >= 1.22` (Ubuntu 24.04+, or bookworm-backports). `rules` sets
`GOPROXY=off`, so a build can never reach the network, which sbuild/pbuilder require.
It honours `nocheck` and skips `dh_dwz`. `dh_installsystemd` picks the unit up from the
install tree and generates the postinst/prerm hooks, and `/etc/default/amd-collector`
becomes a conffile automatically.

**RPM (`packaging/rpm`)**: `%autosetup` against the GitHub-style tarball,
`%make_build`/`%make_install` with Fedora's `%_unitdir`, `%systemd_*` scriptlets,
`%config(noreplace)` for `/etc/sysconfig/amd-collector`, and `debug_package %{nil}`
because the binary is linked without DWARF.

**Arch (`packaging/arch`)**: package `amd-collector`, because the AUR's `amdgpu-exporter` is
an unrelated ROCm-based project. It has no runtime `depends`,
because the binary links nothing. `backup=` keeps your edits to `/etc/conf.d/amd-collector`
across upgrades. Its `check()` runs the test suite. `sha256sums=SKIP` is a placeholder
until the tag exists (`updpkgsums`), and the `.SRCINFO` is committed alongside it as the
AUR requires.

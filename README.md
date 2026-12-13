# amd-collector

Source: <https://github.com/o1crimsor1o/amd-collector>

Prometheus exporter for AMD GPUs and CPUs, written in pure Go with no dependencies outside the
standard library. It reads the kernel's own interfaces directly and never runs
`amd-smi`, `rocm-smi` or any other program. It needs no ROCm and no cgo. The
binary links no shared libraries: it is built as PIE, so it uses only the ELF loader.
Build with `make GO_BUILDFLAGS=-trimpath` for a fully static non-PIE binary,
for example for a `FROM scratch` container.

## Why this exists

I needed these metrics for my own machine, so this got built. It's vibecoded: an AI wrote
most of it. It has tests, CI and a written [security review](SECURITY.md), and I run it
myself, but there are no promises. Read the code if that bothers you. Run it or don't.

## What it collects

| Source | What you get |
|---|---|
| `/sys/class/drm/cardN/device/*` | busy %, VRAM/GTT, PCIe link, performance level, card identity |
| `device/hwmon/hwmonN/*` | edge/junction/mem temps, power, power caps, fan RPM/PWM, sclk/mclk, vddgfx |
| `device/pp_dpm_{sclk,mclk,fclk,socclk}` | active DPM level and clock, level count, max clock |
| `device/gpu_metrics` (binary, v1.1–v1.3) | SMU temps incl. VR, gfx/umc/media activity, socket power, all clocks, real slot PCIe link, voltages, **per-reason throttling** |
| `device/fw_version/*`, `pcie_replay_count`, `pp_power_profile_mode`, `ras/*_err_count` | every firmware version, PCIe link replays, active workload profile, RAS error counters |
| `AMDGPU_INFO` ioctl on `/dev/dri/renderD*` | CU/SE/ROP counts, VRAM type and bus width, L0/L1/L2/Infinity Cache sizes, IP block versions (GC 12.0.1, VCN…), VBIOS name/part/date, usable VRAM and max allocation, **VRAM-lost (GPU reset) counter**, evictions, bytes moved, CPU page faults |
| `/sys/class/kfd/kfd/proc/*` | ROCm/HIP/OpenCL compute processes: VRAM, SDMA time, eviction time, CU occupancy, SVM faults and migrations |
| `/proc/*/fdinfo/*` (opt-in) | per-process engine time and VRAM/GTT use for graphics clients |
| `k10temp`, `amd_pstate`, `amd_x3d_vcache` | AMD CPU: Tctl and per-CCD temperature, P-state mode, energy preference, preferred-core ranking, 3D V-Cache mode |
| `/sys/class/powercap` (opt-in) | AMD CPU package energy (RAPL); see [CPU power](#cpu-power) |

The `AMDGPU_INFO` queries are the ones libdrm_amdgpu and Mesa make, issued with a plain
`ioctl(2)` from Go: the same data `amd-smi` shows for a consumer card, without ROCm.

It has been tested against a `gpu_metrics` v1.3 table generated from the kernel's own
C struct, which is the layout RDNA2/3/4 dGPUs (RX 6000/7000/9000) emit. The real hardware
it has run on is an RX 9070 XT and a Ryzen 7 9800X3D with its integrated GPU. Anything else
should work but hasn't been tried.

GPU metrics start with `amdgpu_`, CPU metrics with `amdcpu_`, and metrics about the exporter
itself with `amd_collector_`. The endpoint serves the full list with help text. The CPU
metrics are:

| Metric | Labels | |
|---|---|---|
| `amdcpu_info` | `family`, `model` | CPUID family and model, always 1 |
| `amdcpu_temperature_celsius` | `pci`, `sensor` | `tctl` is the fan-control value and can include an offset; `tccdN` is a core die |
| `amdcpu_pstate_info` | `mode`, `preferred_core` | `amd_pstate` driver state, always 1 |
| `amdcpu_energy_performance_preference` | `cpu`, `preference` | one per logical CPU, always 1 |
| `amdcpu_preferred_core_ranking` | `cpu` | the scheduler favours higher values |
| `amdcpu_vcache_mode` | `mode` | `frequency` or `cache`, on CPUs with the switch |
| `amdcpu_package_energy_joules_total` | `package` | opt-in; `rate()` gives watts |
| `amdcpu_rapl_success` | | 1 if package energy could be read; only with `--collector.cpu-power` |
| `amdcpu_scrape_errors` | | unexpected read errors in this scrape |

## Install

Download a package from the [latest release](https://github.com/o1crimsor1o/amd-collector/releases/latest)
and install it:

```sh
sudo pacman -U amd-collector-*-x86_64.pkg.tar.zst    # Arch / CachyOS
sudo apt install ./amd-collector_*_amd64.deb         # Debian / Ubuntu
sudo dnf install ./amd-collector-*.x86_64.rpm        # Fedora
sudo systemctl enable --now amd-collector
curl -s localhost:9852/metrics | grep -v '^#' | head
```

The release also has static binaries for amd64 and arm64. To check that a file was built by
this repository's workflow, run
`gh attestation verify <file> --repo o1crimsor1o/amd-collector`.

### Upgrading from 0.4.0 or older

Before 0.5.0 everything was called `amdgpu_exporter`. Settings aren't carried over:

1. Stop the old service: `sudo systemctl disable --now amdgpu_exporter`.
2. Install `amd-collector`. The `.deb` and `.rpm` replace the old `amdgpu-exporter` package.
3. Copy your options from the old arguments file to the new one (see [Packages](#packages)),
   and rename the variable from `AMDGPU_EXPORTER_ARGS` to `AMD_COLLECTOR_ARGS`.
4. Recreate any drop-in made with `systemctl edit amdgpu_exporter` using
   `sudo systemctl edit amd-collector`. Change `/run/credentials/amdgpu_exporter.service/`
   in TLS options too.
5. Run `sudo systemctl daemon-reload && sudo systemctl enable --now amd-collector`, and
   restart it if you changed options after installing.

Two metrics were renamed: `amdgpu_exporter_build_info` is now `amd_collector_build_info`, and
`amdgpu_scrape_duration_seconds` is now `amd_collector_scrape_duration_seconds`. The GPU and
CPU metrics didn't change. Use the dashboard from the same release as the exporter.

## Build and run

```sh
make build test
./bin/amd-collector --help
./bin/amd-collector                        # listens on :9852, /metrics
sudo make install PREFIX=/usr              # binary, man page, unit, arguments file
man amd-collector
```

`make vet` also lints the man page, and `make fuzz FUZZTIME=1m` runs the fuzzers.

`make install` keeps an arguments file that already exists.

## Configuration

All configuration is command-line flags. The systemd service takes them from
`AMD_COLLECTOR_ARGS` in the arguments file, whose path depends on the distro (see
[Packages](#packages)). For example, to listen only on localhost, hide compute process
names and report per-process GPU use:

```sh
AMD_COLLECTOR_ARGS="--web.listen-address=127.0.0.1:9852 --collector.kfd=false --collector.fdinfo"
```

Then run `sudo systemctl restart amd-collector`. Options that need extra access
also need a `systemctl edit` drop-in: see [Per-process GPU use](#per-process-gpu-use) and
[CPU power](#cpu-power).

Flags (write booleans as `--option=false`; `--option false` is refused):

| Flag | Default | |
|---|---|---|
| `--web.listen-address` | `:9852` | no authentication: see Security |
| `--web.telemetry-path` | `/metrics` | |
| `--web.tls-cert-file` / `--web.tls-key-file` | | HTTPS, TLS 1.2+ |
| `--web.max-requests` | `64` | requests waiting for a collection; more get 503 |
| `--collector.gpu-metrics` | `true` | decode the SMU table |
| `--collector.dpm` | `true` | parse `pp_dpm_*` |
| `--collector.fdinfo` | `false` | per-process; see [Per-process GPU use](#per-process-gpu-use) |
| `--collector.ioctl` | `true` | `AMDGPU_INFO` queries; needs rw on `/dev/dri/renderD*` (group `render`) |
| `--collector.kfd` | `true` | ROCm compute processes; no privileges needed |
| `--collector.power-profile` | `true` | the costliest read here (SMU table transfers on RDNA3/4) |
| `--collector.process-limit` | `100` | max processes per fdinfo/kfd collector, largest memory first |
| `--collector.serial-number` | `false` | add the board serial number to `amdgpu_card_info` |
| `--collector.cpu` | `true` | AMD CPU temperatures and settings; no privileges needed |
| `--collector.cpu-power` | `false` | CPU package energy; needs read access to a root-only file, see [CPU power](#cpu-power) |
| `--collector.wake-suspended` | `false` | read a runtime-suspended GPU (this wakes it) |
| `--path.sysfs` / `--path.procfs` / `--path.dev` | `/sys` / `/proc` / `/dev` | for containers |
| `--log.level` | `info` | `debug`, `info`, `warn` or `error` |
| `--version` | | print the version and exit |

## Per-process GPU use

`--collector.fdinfo` reports GPU time and VRAM for each program. The service runs as its own
user, so it also needs a capability to see yours. Run `sudo systemctl edit amd-collector`
and add:

```ini
[Service]
CapabilityBoundingSet=CAP_SYS_PTRACE
AmbientCapabilities=CAP_SYS_PTRACE
```

Add `--collector.fdinfo` to the arguments file and restart the service. `CAP_SYS_PTRACE` lets
the exporter inspect every process, and the endpoint will show program names to anyone who
can connect, so [restrict access](#security) first. This needs 0.5.1 or newer: 0.5.0 and
older report no processes with this setup.

## CPU power

Package energy comes from the kernel's RAPL counter. Only root can read it, because precise
energy readings can leak secrets from other processes
([PLATYPUS](https://platypusattack.com/), CVE-2020-12912), so it is off by default. The
exporter reuses results for one second, which limits how finely anyone can sample it, but
restrict who can reach the endpoint before turning it on.

To enable it without giving the exporter any capability, let one dedicated group read the
counter. Create the group with `sudo groupadd --system rapl`, then run
`sudo systemctl edit amd-collector` and add:

```ini
[Service]
SupplementaryGroups=rapl
ExecStartPre=+/bin/sh -c 'chgrp rapl /sys/class/powercap/intel-rapl:?/energy_uj && chmod g+r /sys/class/powercap/intel-rapl:?/energy_uj'
```

(The driver is called `intel-rapl` on AMD too.) Add `--collector.cpu-power` to the arguments
file and restart the service. `amdcpu_rapl_success` is 1 when it works, and
`rate(amdcpu_package_energy_joules_total[1m])` is the package power in watts.

Per-core energy isn't reported: on AMD the kernel's `core` zone reads a single core's
counter, not the total of all cores.

## Packages

```sh
make arch     # Arch / CachyOS: makepkg from the local tree
make deb      # Debian / Ubuntu: dpkg-buildpackage -b
make rpm      # Fedora / RHEL: rpmbuild -ba
make dist     # source tarball, laid out like GitHub's /archive/ tarball
```

All three install `/usr/bin/amd-collector`, `amd-collector(1)`,
`amd-collector.service`, and an arguments file read by the unit:

| Distro | Package | Arguments file |
|---|---|---|
| Arch | `amd-collector` | `/etc/conf.d/amd-collector` |
| Debian | `amd-collector` | `/etc/default/amd-collector` |
| Fedora | `amd-collector` | `/etc/sysconfig/amd-collector` |

The `amdgpu-exporter` package in the AUR is an unrelated ROCm-based project.

Version bumps, releases and AUR publishing are described in [CONTRIBUTING.md](CONTRIBUTING.md).

## Prometheus

On the Prometheus server, add this to `prometheus.yml`, with this machine's name or address:

```yaml
scrape_configs:
  - job_name: amd-collector
    static_configs:
      - targets: ['gaming-rig:9852']
```

If this machine has a firewall, let only the Prometheus server in. With ufw:

```sh
sudo ufw allow from 192.0.2.10 to any port 9852 proto tcp
```

Useful queries:

```promql
amdgpu_gpu_busy_ratio                                   # graphics busy 0-1
amdgpu_memory_used_bytes{pool="vram"} / amdgpu_memory_total_bytes{pool="vram"}
amdgpu_temperature_celsius{sensor="junction"}
amdgpu_power_watts / amdgpu_power_cap_watts             # how close to the power limit
amdgpu_smu_throttle_active == 1                         # what's throttling right now
increase(amdgpu_vram_lost_total[1h]) > 0                # the GPU reset and lost VRAM
rate(amdgpu_pcie_replays_total[5m]) > 0                 # PCIe link errors (riser/slot)
rate(amdgpu_buffer_evictions_total[5m])                 # VRAM pressure
amdcpu_temperature_celsius{sensor="tctl"}               # CPU temperature
rate(amdcpu_package_energy_joules_total[1m])            # CPU package watts (opt-in)
sum by (comm) (rate(amdgpu_process_engine_seconds_total{engine="gfx"}[1m]))
```

Example alerts:

```yaml
- alert: AMDGPUHot
  expr: amdgpu_temperature_celsius{sensor="junction"} > 100
  for: 2m
- alert: AMDGPUReset
  expr: increase(amdgpu_vram_lost_total[10m]) > 0
- alert: AMDGPUThermalThrottle
  expr: max by (card, reason) (amdgpu_smu_throttle_active{reason=~"temp_.*"}) == 1
  for: 1m
- alert: AMDCPUHot
  expr: amdcpu_temperature_celsius{sensor="tctl"} > 90   # adjust to your CPU's limit
  for: 5m
```

## Grafana dashboard

[`grafana/amd-collector.json`](grafana/amd-collector.json) is a dashboard for **Grafana 13**,
with tabs for an overview, clocks and memory, thermals and power, the CPU, processes, and
health and hardware. It uses the v2 dashboard format, which Grafana 12 and older may not load.
It was tested by file provisioning on 13.0.15 and 13.4.0.

Copy the file to `/var/lib/grafana/dashboards/`, then add this as
`/etc/grafana/provisioning/dashboards/amd-collector.yaml` and restart Grafana:

```yaml
apiVersion: 1
providers:
  - name: amd-collector
    type: file
    options:
      path: /var/lib/grafana/dashboards
```

Use a current patch release: the first 13.0 releases had bugs with v2 dashboard files.

Pick the Prometheus data source, host and GPU at the top; the GPU with the most VRAM is the
default. The Processes tab needs `--collector.fdinfo`, and CPU power needs
`--collector.cpu-power`. Some panels, such as CPU power and throttling reasons, stay hidden
until there is data for them.

## Development

`develop` is the default branch and where work happens, so it can be ahead of the latest
release. `main` is production: it changes only by a pull request from `develop` with every
required check green. Releases are `vX.Y.Z` tags on `main`, published after an approval gate
with signed build provenance. See [CONTRIBUTING.md](CONTRIBUTING.md).

## Security

The endpoint has **no authentication**, and with the default collectors it exposes
hardware identity plus the PIDs and names of ROCm compute processes. Bind it to an
address only Prometheus can reach (`127.0.0.1`, a tailnet IP), use a host firewall, or
restrict clients with
`sudo systemctl edit amd-collector` (edits to the packaged unit are lost on upgrade):

```ini
[Service]
IPAddressDeny=any
IPAddressAllow=localhost 192.0.2.10
```

Both lines are needed: `IPAddressAllow=` alone restricts nothing. Consider TLS too (the
unit has a `LoadCredential=` example).
The packaged unit runs with no capabilities as a dynamic user, with a read-only file
system and a syscall allowlist; `systemd-analyze security` rates it 1.6 "OK"
(2.0 with `CAP_SYS_PTRACE` added).
See `SECURITY.md` for the line-by-line review.

## Notes

- **PCIe:** Navi GPUs sit behind an on-package PCIe switch, so `amdgpu_pcie_link_*`
  (from sysfs) can show the GPU-to-switch link rather than the slot.
  `amdgpu_smu_pcie_link_*` is the real slot link.
- **Energy:** `amdgpu_smu_energy_accumulator_total` only appears where the firmware fills
  it in (on RDNA4, SMU 14.0.3 with newer PMFW). Its units are ASIC-specific.
- **SMU memory clock:** on RDNA4 (seen on an RX 9070 XT) the firmware's *average* uclk is
  twice the actual clock. `amdgpu_smu_clock_hz{clock="uclk",kind="average"}` reports it
  unchanged; use `kind="current"` or `amdgpu_clock_hz{clock="mclk"}`.
- **Maximum clock:** `amdgpu_dpm_max_clock_hz` is the top of the DPM table, and the GPU can
  boost past it, so `amdgpu_clock_hz` can be higher.
- **CPU energy wrap:** the RAPL counter restarts from 0 at about 65.5 kJ, roughly every 11
  minutes at 100 W. `rate()` handles this as a counter reset. Keep the scrape interval well
  below that.
- **Overlap with node_exporter:** it also reports CPU temperatures and clocks. Use
  `--collector.cpu=false` if you don't want both.
- **Scrapes:** results are shared between requests and reused for one second.
- **Runtime PM:** reading sensors on a GPU in runtime suspend wakes it up, so suspended
  cards report only `amdgpu_card_info` and `amdgpu_runtime_suspended 1`.

See `REVIEW.md` for a line-by-line walkthrough of the code.

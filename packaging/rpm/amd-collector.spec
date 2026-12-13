# The binary is linked with -s -w (no DWARF), so there is nothing for
# debuginfo extraction to find.
%global debug_package %{nil}

Name:           amd-collector
Version:        0.5.1
Release:        1%{?dist}
Summary:        Prometheus exporter for AMD GPUs and CPUs

License:        MIT
URL:            https://github.com/o1crimsor1o/amd-collector
Source0:        %{url}/archive/v%{version}/%{name}-%{version}.tar.gz

ExclusiveArch:  %{?golang_arches}%{!?golang_arches:x86_64 aarch64}
BuildRequires:  golang >= 1.22
BuildRequires:  make
BuildRequires:  systemd-rpm-macros
%{?systemd_requires}
# The package name before 0.5.0.
Obsoletes:      amdgpu-exporter < 0.5.0

%description
Reads the amdgpu kernel driver's sysfs, hwmon, gpu_metrics and DRM fdinfo
interfaces directly and exposes them as Prometheus metrics. Also reports AMD
CPU temperatures and power settings. Needs no ROCm, amd-smi, cgo or external
tools.

%prep
%autosetup -n %{name}-%{version}

%build
export GOTOOLCHAIN=local GOPROXY=off GOFLAGS=-mod=readonly
%make_build build VERSION=%{version}

%check
export GOTOOLCHAIN=local GOPROXY=off GOFLAGS=-mod=readonly
make test

%install
%make_install PREFIX=%{_prefix} BINDIR=%{_bindir} MANDIR=%{_mandir} \
    UNITDIR=%{_unitdir} ENVFILE=%{_sysconfdir}/sysconfig/%{name}

%post
%systemd_post %{name}.service

%preun
%systemd_preun %{name}.service

%postun
%systemd_postun_with_restart %{name}.service

%files
%license LICENSE
%doc README.md REVIEW.md SECURITY.md
%{_bindir}/%{name}
%{_mandir}/man1/%{name}.1*
%{_unitdir}/%{name}.service
%config(noreplace) %{_sysconfdir}/sysconfig/%{name}

%changelog
* Sun Dec 13 2026 Scott <166033026+o1crimsor1o@users.noreply.github.com> - 0.5.1-1
- Fix --collector.fdinfo finding no other users' processes with CAP_SYS_PTRACE alone.

* Sun Dec 13 2026 Scott <166033026+o1crimsor1o@users.noreply.github.com> - 0.5.0-1
- Rename the program, service, packages and arguments variable to amd-collector.
- Rename the build_info and scrape_duration_seconds metrics to amd_collector_*

* Sun Dec 13 2026 Scott <166033026+o1crimsor1o@users.noreply.github.com> - 0.4.0-1
- AMD CPU collector: temperatures, P-state settings, V-Cache mode, opt-in package power.
- Grafana 13 dashboard; maximum DPM clock no longer follows the boost clock

* Sun Dec 13 2026 Scott <166033026+o1crimsor1o@users.noreply.github.com> - 0.3.0-1
- Security hardening (label sanitising, scrape limits, TLS, process limit)
- Shared scrapes, stray arguments refused, monotonic engine counters
- Man page; source moved to github.com/o1crimsor1o/amd-collector

* Sun Dec 13 2026 Scott <166033026+o1crimsor1o@users.noreply.github.com> - 0.2.0-1
- AMDGPU_INFO ioctl, KFD compute processes, firmware, PCIe replays, power profile, RAS

* Sun Dec 13 2026 Scott <166033026+o1crimsor1o@users.noreply.github.com> - 0.1.0-1
- Initial package
